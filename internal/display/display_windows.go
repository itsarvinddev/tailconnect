//go:build windows

package display

import (
	"context"
	"fmt"
	"strconv"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	displayDLL     = windows.NewLazySystemDLL("user32.dll")
	enumDevices    = displayDLL.NewProc("EnumDisplayDevicesW")
	enumSettings   = displayDLL.NewProc("EnumDisplaySettingsW")
	changeSettings = displayDLL.NewProc("ChangeDisplaySettingsExW")
)

type displayDevice struct {
	Size        uint32
	Name        [32]uint16
	Description [128]uint16
	Flags       uint32
	ID          [128]uint16
	Key         [128]uint16
}
type devMode struct {
	Name                                                                                                                                        [32]uint16
	SpecVersion, DriverVersion, Size, DriverExtra                                                                                               uint16
	Fields                                                                                                                                      uint32
	Position                                                                                                                                    [16]byte
	Color, Duplex, YResolution, TTOption, Collate                                                                                               int16
	FormName                                                                                                                                    [32]uint16
	LogPixels                                                                                                                                   uint16
	BitsPerPel, Width, Height, Flags, Frequency, ICMMethod, ICMIntent, MediaType, DitherType, Reserved1, Reserved2, PanningWidth, PanningHeight uint32
}
type windowsBackend struct{}

func newBackend() backend { return &windowsBackend{} }
func modeFromWin(dm devMode) Mode {
	return Mode{int(dm.Width), int(dm.Height), 1, float64(dm.Frequency)}
}
func winMode(name *uint16, index uint32) (devMode, bool) {
	dm := devMode{Size: uint16(unsafe.Sizeof(devMode{}))}
	ok, _, _ := enumSettings.Call(uintptr(unsafe.Pointer(name)), uintptr(index), uintptr(unsafe.Pointer(&dm)))
	return dm, ok != 0
}
func (*windowsBackend) status(ctx context.Context) (Status, error) {
	s := Status{Backend: "win32", CanSetMode: true, Hint: "Select an existing Windows display mode. Virtual output creation requires a separately installed signed virtual display driver.", Displays: []Display{}}
	for i := uint32(0); i < 64; i++ {
		if err := ctx.Err(); err != nil {
			return Status{}, err
		}
		d := displayDevice{Size: uint32(unsafe.Sizeof(displayDevice{}))}
		ok, _, _ := enumDevices.Call(0, uintptr(i), uintptr(unsafe.Pointer(&d)), 0)
		if ok == 0 {
			break
		}
		if d.Flags&1 == 0 {
			continue
		}
		name := windows.UTF16ToString(d.Name[:])
		namePtr, err := windows.UTF16PtrFromString(name)
		if err != nil {
			continue
		}
		dm, modeOK := winMode(namePtr, 0xffffffff)
		if !modeOK {
			continue
		}
		entry := Display{ID: name, Name: windows.UTF16ToString(d.Description[:]), Current: modeFromWin(dm), Modes: []Mode{}}
		for j := uint32(0); j < 2048; j++ {
			dm, ok := winMode(namePtr, j)
			if !ok {
				break
			}
			m := modeFromWin(dm)
			if m.Validate() != nil {
				continue
			}
			duplicate := false
			for _, existing := range entry.Modes {
				if modeMatches(existing, m) {
					duplicate = true
					break
				}
			}
			if !duplicate {
				entry.Modes = append(entry.Modes, m)
			}
		}
		s.Displays = append(s.Displays, entry)
	}
	return s, nil
}
func (*windowsBackend) create(context.Context, Mode) (Display, error) {
	return Display{}, ErrUnsupported
}
func (*windowsBackend) remove(context.Context, string) error { return ErrUnsupported }
func (b *windowsBackend) setMode(ctx context.Context, id string, m Mode) error {
	s, err := b.status(ctx)
	if err != nil {
		return err
	}
	found := false
	for _, d := range s.Displays {
		if d.ID != id {
			continue
		}
		for _, mode := range d.Modes {
			if modeMatches(mode, m) {
				found = true
			}
		}
	}
	if !found {
		return ErrNotFound
	}
	name, err := windows.UTF16PtrFromString(id)
	if err != nil {
		return ErrInvalid
	}
	for i := uint32(0); i < 2048; i++ {
		dm, ok := winMode(name, i)
		if !ok {
			break
		}
		if !modeMatches(modeFromWin(dm), m) {
			continue
		}
		dm.Fields = 0x80000 | 0x100000 | 0x400000 // width, height, refresh rate only
		// Test first. Do not write persistent registry settings or request a reboot.
		result, _, _ := changeSettings.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&dm)), 0, 2, 0)
		if int32(result) != 0 {
			return fmt.Errorf("Windows rejected display mode (%s)", strconv.FormatInt(int64(int32(result)), 10))
		}
		result, _, _ = changeSettings.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&dm)), 0, 0, 0)
		if int32(result) != 0 {
			return fmt.Errorf("Windows could not apply display mode (%d)", int32(result))
		}
		return nil
	}
	return ErrNotFound
}
func (*windowsBackend) close() error { return nil }
