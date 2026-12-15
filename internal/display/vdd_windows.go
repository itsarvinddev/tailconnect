//go:build windows

package display

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"golang.org/x/sys/windows/registry"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tailscale/go-winio"
	"golang.org/x/sys/windows"
)

const vddPipe = `\\.\pipe\MTTVirtualDisplayPipe`

func trustedVDDPipe(ctx context.Context) (net.Conn, error) {
	call, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	c, e := winio.DialPipeContext(call, vddPipe)
	if e != nil {
		return nil, e
	}
	c.SetDeadline(time.Now().Add(time.Second))
	f, ok := c.(interface{ Fd() uintptr })
	if !ok {
		c.Close()
		return nil, errors.New("driver pipe handle unavailable")
	}
	var pid uint32
	if e = windows.GetNamedPipeServerProcessId(windows.Handle(f.Fd()), &pid); e != nil {
		c.Close()
		return nil, e
	}
	process, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if e != nil {
		c.Close()
		return nil, e
	}
	defer windows.CloseHandle(process)
	var name [32768]uint16
	n := uint32(len(name))
	e = windows.QueryFullProcessImageName(process, 0, &name[0], &n)
	system, _ := windows.GetSystemDirectory()
	if e != nil || !strings.EqualFold(windows.UTF16ToString(name[:n]), filepath.Join(system, "WUDFHost.exe")) {
		c.Close()
		return nil, errors.New("untrusted virtual driver pipe owner")
	}
	return c, nil
}

// vddSendCommand opens the trusted driver pipe and sends command. It reports
// whether any bytes were written to the pipe so a transient dial failure before
// writing never taints b.pending.
func vddSendCommand(ctx context.Context, command string, reply bool) (sent bool, err error) {
	c, e := trustedVDDPipe(ctx)
	if e != nil {
		return false, e
	}
	defer c.Close()
	u := windows.StringToUTF16(command)
	b := make([]byte, len(u)*2)
	for i, v := range u {
		binary.LittleEndian.PutUint16(b[i*2:], v)
	}
	n, e := c.Write(b)
	if e != nil {
		return n > 0, e
	}
	if reply {
		// MttVDD may emit queued driver log messages over the pipe before
		// returning PONG (SendLogsThroughPipe=true). Scan boundedly until PONG.
		var r [512]byte
		for attempt := 0; attempt < 8; attempt++ {
			rn, e := c.Read(r[:])
			if rn > 0 && strings.Contains(string(r[:rn]), "PONG") {
				return true, nil
			}
			if e != nil {
				return true, e
			}
		}
		return true, errors.New("virtual display driver did not acknowledge")
	}
	return true, nil
}
func vddCommand(ctx context.Context, command string, reply bool) error {
	_, err := vddSendCommand(ctx, command, reply)
	return err
}
func countVDD(s Status) int { return countVirtual(s) }
func configuredVDDCount() (int, error) {
	key, e := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\MikeTheTech\VirtualDisplayDriver`, registry.QUERY_VALUE)
	if e != nil {
		return 0, e
	}
	defer key.Close()
	directory, _, e := key.GetStringValue("VDDPATH")
	if e != nil {
		return 0, e
	}
	if !filepath.IsAbs(directory) {
		return 0, errors.New("driver configuration path is not absolute")
	}
	file, e := os.Open(filepath.Join(directory, "vdd_settings.xml"))
	if e != nil {
		return 0, e
	}
	defer file.Close()
	data, e := io.ReadAll(io.LimitReader(file, (512<<10)+1))
	if e != nil {
		return 0, e
	}
	return parseVDDConfiguredCount(data)
}

func (b *windowsBackend) createVDD(ctx context.Context, m Mode) (Display, error) {
	if m.Scale != 1 {
		return Display{}, fmt.Errorf("%w: Windows virtual displays use scale 1", ErrUnsupported)
	}
	if b.ownedID != "" || b.pending {
		return Display{}, fmt.Errorf("%w: TailConnect already owns a virtual display", ErrInvalid)
	}
	before, e := b.status(ctx)
	if e != nil {
		return Display{}, e
	}
	if !before.DriverInstalled {
		return Display{}, fmt.Errorf("%w: install the signed virtual display driver first", ErrUnsupported)
	}
	base, e := configuredVDDCount()
	if e != nil {
		return Display{}, fmt.Errorf("cannot verify existing driver outputs: %w", e)
	}
	if !safeVDDBase(base, before) {
		return Display{}, errors.New("configured virtual outputs include disabled/unidentified displays, or maximum count reached; preserve them through the official driver manager")
	}
	sent, e := vddSendCommand(ctx, "SETDISPLAYCOUNT "+strconv.Itoa(base+1), false)
	if sent {
		b.pending = true
	}
	if e != nil {
		return Display{}, e
	}
	// The upstream count command has no per-output ownership token. Never roll
	// back an unconfirmed result: an external manager may have changed topology.
	var added Display
	deadline := time.NewTimer(12 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return Display{}, fmt.Errorf("output creation interrupted; driver output count may need review in its official manager: %w", ctx.Err())
		case <-deadline.C:
			return Display{}, errors.New("virtual driver did not create an output; inspect driver installation and restart Windows if required")
		case <-tick.C:
			after, e := b.status(ctx)
			if e != nil {
				continue
			}
			configured, e := configuredVDDCount()
			if e != nil || configured != base+1 {
				continue
			}
			candidate, owned := addedVDDOutput(before, after, base)
			if !owned {
				continue
			}
			added = candidate
			b.ownedID = added.ID
			b.ownedKey = displayStableID(added)
			b.baseCount = base
			b.ownedTopology = virtualTopology(after)
			b.pending = false
			if e = b.setMode(ctx, added.ID, m); e != nil {
				rollbackCtx, rollbackCancel := context.WithTimeout(context.Background(), 12*time.Second)
				rbErr := b.removeVDD(rollbackCtx, added.ID)
				rollbackCancel()
				if rbErr != nil {
					return Display{}, fmt.Errorf("virtual output %s was created but its mode failed (%w); rollback removal failed (%v)", added.ID, e, rbErr)
				}
				return Display{}, fmt.Errorf("virtual output %s mode failed (rolled back): %w", added.ID, e)
			}
			added.Current = m
			return added, nil
		}
	}
}
func (b *windowsBackend) removeVDD(ctx context.Context, id string) error {
	if id == "" || (b.ownedID == "" && b.ownedKey == "") {
		return ErrNotFound
	}
	s, e := b.status(ctx)
	if e != nil {
		return e
	}
	if !strings.EqualFold(id, b.ownedID) {
		return ErrNotFound
	}
	ownedPresent := hasDisplayStableID(s, b.ownedKey)
	if b.ownedKey == "" {
		ownedPresent = hasDisplayID(s, b.ownedID)
	}
	if !ownedPresent {
		b.ownedID = ""
		b.ownedKey = ""
		b.ownedTopology = ""
		b.pending = false
		return nil
	}
	configured, e := configuredVDDCount()
	if e != nil {
		return e
	}
	if configured != b.baseCount+1 || countVDD(s) != b.baseCount+1 || virtualTopology(s) != b.ownedTopology {
		return errors.New("virtual output topology changed outside TailConnect; refusing to remove another application's display")
	}
	if e = vddCommand(ctx, "SETDISPLAYCOUNT "+strconv.Itoa(b.baseCount), false); e != nil {
		return e
	}
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	timeout := time.NewTimer(12 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout.C:
			return errors.New("driver output removal was not confirmed")
		case <-tick.C:
			after, e := b.status(ctx)
			if e != nil {
				continue
			}
			configured, countErr := configuredVDDCount()
			if countErr != nil || configured != b.baseCount || countVDD(after) != b.baseCount {
				continue
			}
			stillPresent := hasDisplayStableID(after, b.ownedKey)
			if b.ownedKey == "" {
				stillPresent = hasDisplayID(after, b.ownedID)
			}
			if !stillPresent {
				b.ownedID = ""
				b.ownedKey = ""
				b.ownedTopology = ""
				b.pending = false
				return nil
			}
		}
	}

}

func virtualTopology(s Status) string {
	var ids []string
	for _, d := range s.Displays {
		if d.Virtual {
			ids = append(ids, displayStableID(d))
		}
	}
	sort.Strings(ids)
	return strings.Join(ids, "|")
}
