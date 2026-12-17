//go:build windows

package display

import (
	"context"
	"fmt"
	"strconv"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	displayDLL     = windows.NewLazySystemDLL("user32.dll")
	enumDevices    = displayDLL.NewProc("EnumDisplayDevicesW")
	enumSettings   = displayDLL.NewProc("EnumDisplaySettingsW")
	changeSettings = displayDLL.NewProc("ChangeDisplaySettingsExW")
)

const (
	displayDeviceAttachedToDesktop = 0x00000001
	enumCurrentSettings            = 0xffffffff
	dmPelsWidth                    = 0x00080000
	dmPelsHeight                   = 0x00100000
	dmDisplayFrequency             = 0x00400000
	cdsDynamic                     = 0x00000000
	cdsTest                        = 0x00000002
	dispChangeSuccessful           = 0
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
type windowsBackend struct {
	ownedID       string
	ownedKey      string
	baseCount     int
	ownedTopology string
	pending       bool
}

func newBackend() backend { return &windowsBackend{} }
func modeFromWin(dm devMode) Mode {
	return Mode{int(dm.Width), int(dm.Height), 1, float64(dm.Frequency)}
}
func winMode(name *uint16, index uint32) (devMode, bool) {
	dm := devMode{Size: uint16(unsafe.Sizeof(devMode{}))}
	ok, _, _ := enumSettings.Call(uintptr(unsafe.Pointer(name)), uintptr(index), uintptr(unsafe.Pointer(&dm)))
	return dm, ok != 0
}
func (b *windowsBackend) status(ctx context.Context) (Status, error) {
	installed := vddCommand(ctx, "PING", true) == nil
	s := Status{Backend: "win32", CanSetMode: true, CanInstallDriver: !installed, DriverInstalled: installed, CanCreate: installed && b.ownedID == "", Hint: "Virtual output creation requires the optional signed Virtual Display Driver. Installation asks for Windows administrator consent.", Displays: []Display{}}
	if installed {
		s.Hint = "Signed virtual driver available. TailConnect manages one output and restores the original driver output count when it closes."
	}
	for i := uint32(0); i < 64; i++ {
		if err := ctx.Err(); err != nil {
			return Status{}, err
		}
		d := displayDevice{Size: uint32(unsafe.Sizeof(displayDevice{}))}
		ok, _, _ := enumDevices.Call(0, uintptr(i), uintptr(unsafe.Pointer(&d)), 0)
		if ok == 0 {
			break
		}
		if isMttVDD(windows.UTF16ToString(d.Description[:]), windows.UTF16ToString(d.ID[:])) {
			s.DriverInstalled = true
		}
		if d.Flags&displayDeviceAttachedToDesktop == 0 {
			continue
		}
		name := windows.UTF16ToString(d.Name[:])
		namePtr, err := windows.UTF16PtrFromString(name)
		if err != nil {
			continue
		}
		dm, modeOK := winMode(namePtr, enumCurrentSettings)
		if !modeOK {
			continue
		}
		entry := Display{
			ID:        name,
			Name:      windows.UTF16ToString(d.Description[:]),
			Virtual:   isMttVDD(windows.UTF16ToString(d.Description[:]), windows.UTF16ToString(d.ID[:])),
			Current:   modeFromWin(dm),
			Modes:     []Mode{},
			stableKey: windows.UTF16ToString(d.Key[:]),
		}
		if entry.Virtual && b.ownedKey != "" && displayStableID(entry) == b.ownedKey {
			b.ownedID = entry.ID
		}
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
	s.CanInstallDriver = !s.DriverInstalled
	configured, configErr := configuredVDDCount()
	s.CanCreate = installed && b.ownedID == "" && !b.pending && configErr == nil && safeVDDBase(configured, s)
	if installed && !s.CanCreate && b.ownedID == "" {
		s.Hint = "Driver output ownership cannot be verified. Use its official manager to inspect disabled outputs/configuration before creating another display."
	}
	if b.pending {
		s.Hint = "Driver output creation was not confirmed. Inspect the output count in its official manager; TailConnect preserved the unknown topology."
	}
	if s.DriverInstalled && !installed {
		s.Hint = "Virtual Display Driver is installed but its trusted control pipe is unavailable. Restart Windows or repair it through the official driver manager."
	}
	return s, nil
}
func (b *windowsBackend) create(ctx context.Context, m Mode) (Display, error) {
	return b.createVDD(ctx, m)
}
func (b *windowsBackend) remove(ctx context.Context, id string) error { return b.removeVDD(ctx, id) }
func (b *windowsBackend) setMode(ctx context.Context, id string, m Mode) error {
	if m.Scale != 1 {
		return ErrUnsupported
	}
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
		dm.Fields = dmPelsWidth | dmPelsHeight | dmDisplayFrequency
		result, _, _ := changeSettings.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&dm)), 0, cdsTest, 0)
		if int32(result) != dispChangeSuccessful {
			return fmt.Errorf("Windows rejected display mode (%s)", strconv.FormatInt(int64(int32(result)), 10))
		}
		result, _, _ = changeSettings.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&dm)), 0, cdsDynamic, 0)
		if int32(result) != dispChangeSuccessful {
			return fmt.Errorf("Windows could not apply display mode (%d)", int32(result))
		}
		return nil
	}
	return ErrNotFound
}
func (b *windowsBackend) close() error {
	if b.ownedID == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	return b.removeVDD(ctx, b.ownedID)
}
