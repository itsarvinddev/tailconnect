//go:build windows

package clipboard

import (
	"context"
	"errors"
	"runtime"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

var (
	clipUser32              = syscall.NewLazyDLL("user32.dll")
	clipKernel32            = syscall.NewLazyDLL("kernel32.dll")
	procOpenClipboard       = clipUser32.NewProc("OpenClipboard")
	procCloseClipboard      = clipUser32.NewProc("CloseClipboard")
	procEmptyClipboard      = clipUser32.NewProc("EmptyClipboard")
	procGetClipboardData    = clipUser32.NewProc("GetClipboardData")
	procSetClipboardData    = clipUser32.NewProc("SetClipboardData")
	procGetClipboardSeqNum  = clipUser32.NewProc("GetClipboardSequenceNumber")
	procIsClipboardFmtAvail = clipUser32.NewProc("IsClipboardFormatAvailable")
	procGlobalAlloc         = clipKernel32.NewProc("GlobalAlloc")
	procGlobalFree          = clipKernel32.NewProc("GlobalFree")
	procGlobalLock          = clipKernel32.NewProc("GlobalLock")
	procGlobalUnlock        = clipKernel32.NewProc("GlobalUnlock")
	procGlobalSize          = clipKernel32.NewProc("GlobalSize")
	procRtlMoveMemory       = clipKernel32.NewProc("RtlMoveMemory")
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
	maxClipUTF16  = 2 * 1024 * 1024 // 2M UTF-16 code units safety bound
)

// SystemSyncer integrates directly with the Win32 clipboard via user32.dll /
// kernel32.dll (pure Go, zero CGo, zero PowerShell subprocess spawns or console flashes).
type SystemSyncer struct {
	PollInterval time.Duration
}

// NewPlatformSyncer returns the Windows Win32 OS clipboard syncer.
func NewPlatformSyncer() Syncer {
	return &SystemSyncer{PollInterval: 500 * time.Millisecond}
}

func openWinClipboard() bool {
	for attempt := 0; attempt < 5; attempt++ {
		r, _, _ := procOpenClipboard.Call(0)
		if r != 0 {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func (s *SystemSyncer) Read(_ context.Context) (Item, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	avail, _, _ := procIsClipboardFmtAvail.Call(cfUnicodeText)
	if avail == 0 {
		return Item{MIMEType: "text/plain", Data: nil}, nil
	}
	if !openWinClipboard() {
		return Item{}, errors.New("win32 OpenClipboard busy")
	}
	defer procCloseClipboard.Call()

	hData, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if hData == 0 {
		return Item{MIMEType: "text/plain", Data: nil}, nil
	}
	byteLen, _, _ := procGlobalSize.Call(hData)
	if byteLen < 2 {
		return Item{MIMEType: "text/plain", Data: nil}, nil
	}
	ptr, _, _ := procGlobalLock.Call(hData)
	if ptr == 0 {
		return Item{}, errors.New("win32 GlobalLock failed")
	}
	defer procGlobalUnlock.Call(hData)

	maxUnits := int(byteLen / 2)
	if maxUnits > maxClipUTF16 {
		maxUnits = maxClipUTF16
	}
	src := make([]uint16, maxUnits)
	if maxUnits > 0 {
		procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&src[0])), ptr, uintptr(maxUnits*2))
	}
	n := 0
	for n < len(src) && src[n] != 0 {
		n++
	}
	text := string(utf16.Decode(src[:n]))
	return Item{MIMEType: "text/plain", Data: []byte(text)}, nil
}

func (s *SystemSyncer) Write(_ context.Context, item Item) error {
	if item.Sensitive {
		return ErrSensitiveContent
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	encoded := utf16.Encode([]rune(string(item.Data)))
	encoded = append(encoded, 0)
	byteSize := uintptr(len(encoded) * 2)

	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, byteSize)
	if hMem == 0 {
		return errors.New("win32 GlobalAlloc failed")
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return errors.New("win32 GlobalLock failed")
	}
	procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&encoded[0])), byteSize)
	procGlobalUnlock.Call(hMem)

	if !openWinClipboard() {
		procGlobalFree.Call(hMem)
		return errors.New("win32 OpenClipboard busy")
	}
	defer procCloseClipboard.Call()

	procEmptyClipboard.Call()
	r, _, _ := procSetClipboardData.Call(cfUnicodeText, hMem)
	if r == 0 {
		procGlobalFree.Call(hMem)
		return errors.New("win32 SetClipboardData failed")
	}
	// Ownership of hMem transfers to Windows once SetClipboardData succeeds.
	return nil
}

func (s *SystemSyncer) Watch(ctx context.Context) (<-chan Item, error) {
	interval := s.PollInterval
	if interval <= 0 {
		interval = 500 * time.Millisecond
	}
	ch := make(chan Item, 4)
	go func() {
		defer close(ch)
		lastSeq, _, _ := procGetClipboardSeqNum.Call()
		var lastHash string
		if initItem, err := s.Read(ctx); err == nil && len(initItem.Data) > 0 {
			lastHash = ComputeSHA256(initItem.Data)
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				seq, _, _ := procGetClipboardSeqNum.Call()
				if seq == lastSeq {
					continue
				}
				lastSeq = seq
				item, err := s.Read(ctx)
				if err != nil || len(item.Data) == 0 {
					continue
				}
				h := ComputeSHA256(item.Data)
				if h != lastHash {
					lastHash = h
					select {
					case ch <- item:
					default:
					}
				}
			}
		}
	}()
	return ch, nil
}
