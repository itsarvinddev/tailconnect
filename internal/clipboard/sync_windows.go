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
	clipUser32                  = syscall.NewLazyDLL("user32.dll")
	clipKernel32                = syscall.NewLazyDLL("kernel32.dll")
	procOpenClipboard           = clipUser32.NewProc("OpenClipboard")
	procCloseClipboard          = clipUser32.NewProc("CloseClipboard")
	procEmptyClipboard          = clipUser32.NewProc("EmptyClipboard")
	procGetClipboardData        = clipUser32.NewProc("GetClipboardData")
	procSetClipboardData        = clipUser32.NewProc("SetClipboardData")
	procGetClipboardSeqNum      = clipUser32.NewProc("GetClipboardSequenceNumber")
	procIsClipboardFmtAvail     = clipUser32.NewProc("IsClipboardFormatAvailable")
	procRegisterClipboardFormat = clipUser32.NewProc("RegisterClipboardFormatW")
	procCreateClipboardWindow   = clipUser32.NewProc("CreateWindowExW")
	procDestroyClipboardWindow  = clipUser32.NewProc("DestroyWindow")
	procGlobalAlloc             = clipKernel32.NewProc("GlobalAlloc")
	procGlobalFree              = clipKernel32.NewProc("GlobalFree")
	procGlobalLock              = clipKernel32.NewProc("GlobalLock")
	procGlobalUnlock            = clipKernel32.NewProc("GlobalUnlock")
	procGlobalSize              = clipKernel32.NewProc("GlobalSize")
	procRtlMoveMemory           = clipKernel32.NewProc("RtlMoveMemory")
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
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
	return openWinClipboardFor(0)
}

func openWinClipboardFor(owner uintptr) bool {
	for attempt := 0; attempt < 5; attempt++ {
		r, _, _ := procOpenClipboard.Call(owner)
		if r != 0 {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// EmptyClipboard associates ownership with the HWND passed to OpenClipboard.
// A message-only system STATIC window avoids both a visible window and the
// null-owner SetClipboardData failure documented by Win32.
func clipboardOwnerWindow() (uintptr, error) {
	class, _ := syscall.UTF16PtrFromString("STATIC")
	h, _, _ := procCreateClipboardWindow.Call(0, uintptr(unsafe.Pointer(class)), 0, 0, 0, 0, 0, 0, ^uintptr(2), 0, 0, 0)
	if h == 0 {
		return 0, errors.New("win32 clipboard owner window creation failed")
	}
	return h, nil
}

func registerClipboardFormat(name string) uintptr {
	p, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0
	}
	id, _, _ := procRegisterClipboardFormat.Call(uintptr(unsafe.Pointer(p)))
	return id
}

func readWinData(format uintptr, limit int) ([]byte, error) {
	h, _, _ := procGetClipboardData.Call(format)
	if h == 0 {
		return nil, errors.New("clipboard format unavailable")
	}
	n, _, _ := procGlobalSize.Call(h)
	if n > uintptr(limit) {
		return nil, ErrPayloadTooLarge
	}
	if n == 0 {
		return nil, nil
	}
	ptr, _, _ := procGlobalLock.Call(h)
	if ptr == 0 {
		return nil, errors.New("win32 GlobalLock failed")
	}
	defer procGlobalUnlock.Call(h)
	out := make([]byte, int(n))
	procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&out[0])), ptr, n)
	return out, nil
}

func (s *SystemSyncer) Read(_ context.Context) (Item, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !openWinClipboard() {
		return Item{}, errors.New("win32 OpenClipboard busy")
	}
	defer procCloseClipboard.Call()
	for _, name := range []string{"ExcludeClipboardContentFromMonitorProcessing", "application/x-keepass2-password"} {
		format := registerClipboardFormat(name)
		available, _, _ := procIsClipboardFmtAvail.Call(format)
		if format != 0 && available != 0 {
			return Item{Sensitive: true}, nil
		}
	}
	for _, name := range []string{"CanIncludeInClipboardHistory", "CanUploadToCloudClipboard"} {
		format := registerClipboardFormat(name)
		if format == 0 {
			continue
		}
		available, _, _ := procIsClipboardFmtAvail.Call(format)
		if available == 0 {
			continue
		}
		// GlobalSize may be larger than 4 due to heap allocation padding.
		value, err := readWinData(format, 64)
		if err != nil || (len(value) >= 4 && uint32LE(value, 0) == 0) {
			return Item{Sensitive: true}, nil
		}
	}
	if available, _, _ := procIsClipboardFmtAvail.Call(15); available != 0 {
		data, err := readWinData(15, MaxPlatformBytes)
		if err != nil {
			return Item{}, err
		}
		paths, err := decodeHDROP(data)
		if err != nil {
			return Item{}, err
		}
		return fileReferenceItem(paths)
	}
	for _, candidate := range []struct {
		format uintptr
		mime   string
	}{
		{registerClipboardFormat("PNG"), "image/png"},
		{registerClipboardFormat("HTML Format"), "text/html"},
	} {
		if candidate.format == 0 {
			continue
		}
		raw, err := readWinData(candidate.format, MaxPlatformBytes+1024)
		if err != nil {
			continue
		}
		if candidate.mime == "text/html" {
			raw, err = decodeCFHTML(raw)
			if err != nil {
				continue
			}
		}
		item := Item{MIMEType: candidate.mime, Data: raw}
		if err := ValidateItem(item); err != nil {
			return Item{}, err
		}
		return item, nil
	}
	// Most Windows screenshot tools provide CF_DIB(V5), rather than PNG.
	for _, format := range []uintptr{17, 8} {
		available, _, _ := procIsClipboardFmtAvail.Call(format)
		if available == 0 {
			continue
		}
		raw, err := readWinData(format, 64*1024*1024+124)
		if err != nil {
			continue
		}
		data, err := decodeDIB(raw)
		if err == nil {
			return Item{MIMEType: "image/png", Data: data}, nil
		}
	}
	raw, err := readWinData(cfUnicodeText, MaxPlatformBytes*2+2)
	if err != nil {
		return Item{MIMEType: "text/plain"}, nil
	}
	units := make([]uint16, len(raw)/2)
	for i := range units {
		units[i] = uint16(raw[i*2]) | uint16(raw[i*2+1])<<8
	}
	n := 0
	for n < len(units) && units[n] != 0 {
		n++
	}
	item := Item{MIMEType: "text/plain", Data: []byte(string(utf16.Decode(units[:n])))}
	return item, ValidateItem(item)
}

func setWinData(format uintptr, data []byte) error {
	if format == 0 {
		return errors.New("win32 clipboard format registration failed")
	}
	if len(data) == 0 {
		data = []byte{0}
	}
	h, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(len(data)))
	if h == 0 {
		return errors.New("win32 GlobalAlloc failed")
	}
	ptr, _, _ := procGlobalLock.Call(h)
	if ptr == 0 {
		procGlobalFree.Call(h)
		return errors.New("win32 GlobalLock failed")
	}
	procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)))
	procGlobalUnlock.Call(h)
	ok, _, _ := procSetClipboardData.Call(format, h)
	if ok == 0 {
		procGlobalFree.Call(h)
		return errors.New("win32 SetClipboardData failed")
	}
	return nil
}

func (s *SystemSyncer) Write(_ context.Context, item Item) error {
	if err := ValidateItem(item); err != nil {
		return err
	}
	m, _ := NormalizeMIME(item.MIMEType)
	var format uintptr
	var data, extra []byte
	switch m {
	case "text/html":
		format = registerClipboardFormat("HTML Format")
		data = encodeCFHTML(item.Data)
	case "image/png":
		format = registerClipboardFormat("PNG")
		data = item.Data
		var err error
		extra, err = encodeDIB(item.Data)
		if err != nil {
			return err
		}
	default:
		format = cfUnicodeText
		units := append(utf16.Encode([]rune(string(item.Data))), 0)
		data = make([]byte, len(units)*2)
		for i, v := range units {
			data[i*2] = byte(v)
			data[i*2+1] = byte(v >> 8)
		}
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	owner, err := clipboardOwnerWindow()
	if err != nil {
		return err
	}
	defer procDestroyClipboardWindow.Call(owner)
	if !openWinClipboardFor(owner) {
		return errors.New("win32 OpenClipboard busy")
	}
	defer procCloseClipboard.Call()
	ok, _, _ := procEmptyClipboard.Call()
	if ok == 0 {
		return errors.New("win32 EmptyClipboard failed")
	}
	if err := setWinData(format, data); err != nil {
		return err
	}
	if extra != nil {
		return setWinData(8, extra)
	}
	return nil
}

func (s *SystemSyncer) WriteFiles(_ context.Context, paths []string) error {
	if err := validateFilePaths(paths); err != nil {
		return err
	}
	data := encodeHDROP(paths)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	owner, err := clipboardOwnerWindow()
	if err != nil {
		return err
	}
	defer procDestroyClipboardWindow.Call(owner)
	if !openWinClipboardFor(owner) {
		return errors.New("win32 OpenClipboard busy")
	}
	defer procCloseClipboard.Call()
	ok, _, _ := procEmptyClipboard.Call()
	if ok == 0 {
		return errors.New("win32 EmptyClipboard failed")
	}
	return setWinData(15, data)
}

func (s *SystemSyncer) ReadFiles(ctx context.Context) ([]string, error) {
	item, err := s.Read(ctx)
	if err != nil {
		return nil, err
	}
	if item.MIMEType != FileReferenceMIME {
		return nil, nil
	}
	return DecodeFileReferences(item)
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
			lastHash = Fingerprint(initItem)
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
				h := Fingerprint(item)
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
