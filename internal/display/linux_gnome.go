//go:build linux

package display

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
)

const gnomeVirtualPrefix = "gnome-virtual-"

// virtualRegistry holds GNOME virtual displays that exist only as requests
// until a capture of them starts. The capture package reads it, so it has its
// own lock.
type virtualRegistry struct {
	mu    sync.Mutex
	modes map[int]Mode
}

var gnomeVirtuals = &virtualRegistry{}

func gnomeVirtualID(n int) string { return gnomeVirtualPrefix + strconv.Itoa(n) }

func parseGNOMEVirtualID(id string) (int, bool) {
	rest, ok := strings.CutPrefix(id, gnomeVirtualPrefix)
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(rest)
	return n, err == nil && n >= 1 && n <= maxVirtualDisplays && strconv.Itoa(n) == rest
}

func (r *virtualRegistry) add(m Mode) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.modes == nil {
		r.modes = map[int]Mode{}
	}
	for n := 1; n <= maxVirtualDisplays; n++ {
		if _, taken := r.modes[n]; !taken {
			r.modes[n] = m
			return gnomeVirtualID(n), nil
		}
	}
	return "", fmt.Errorf("at most four TailConnect virtual displays may be active")
}

func (r *virtualRegistry) lookup(id string) (Mode, bool) {
	n, ok := parseGNOMEVirtualID(id)
	if !ok {
		return Mode{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.modes[n]
	return m, ok
}

func (r *virtualRegistry) update(id string, m Mode) bool {
	n, ok := parseGNOMEVirtualID(id)
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.modes[n]; !ok || !exists {
		return false
	}
	r.modes[n] = m
	return true
}

func (r *virtualRegistry) remove(id string) bool {
	n, ok := parseGNOMEVirtualID(id)
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.modes[n]; !ok || !exists {
		return false
	}
	delete(r.modes, n)
	return true
}

func (r *virtualRegistry) displays() []Display {
	r.mu.Lock()
	defer r.mu.Unlock()
	keys := make([]int, 0, len(r.modes))
	for n := range r.modes {
		keys = append(keys, n)
	}
	slices.Sort(keys)
	out := make([]Display, 0, len(keys))
	for _, n := range keys {
		m := r.modes[n]
		out = append(out, Display{
			ID:      gnomeVirtualID(n),
			Name:    "TailConnect virtual display " + strconv.Itoa(n),
			Virtual: true,
			State:   StateActiveWhenShared,
			Current: m,
			Modes:   []Mode{m},
		})
	}
	return out
}

func (r *virtualRegistry) clear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.modes)
}

// PendingVirtualDisplays lists the GNOME virtual displays that start when
// captured.
func PendingVirtualDisplays() []Display { return gnomeVirtuals.displays() }

// LookupPendingVirtualDisplay returns the requested mode of a GNOME virtual
// display, which the capturer must ask the screen-cast portal for.
func LookupPendingVirtualDisplay(id string) (Mode, bool) { return gnomeVirtuals.lookup(id) }

// gnomeBackend registers virtual displays without touching Mutter: Mutter
// creates a virtual monitor only for a running VIRTUAL screen-cast stream.
type gnomeBackend struct{ reg *virtualRegistry }

const gnomeHiDPIRefused = "GNOME cannot create HiDPI virtual displays because its screen-cast portal gives no control over scale; use 1x"

func (b *gnomeBackend) status(context.Context) (Status, error) {
	return Status{
		Backend:   "gnome",
		CanCreate: true,
		Hint:      "GNOME creates a virtual display only while it is being shared. Add one here, then choose it as the display to share; the first share asks for permission.",
		Displays:  b.reg.displays(),
	}, nil
}

func (b *gnomeBackend) create(_ context.Context, m Mode) (Display, error) {
	if err := m.Validate(); err != nil {
		return Display{}, err
	}
	if m.Scale != 1 {
		return Display{}, fmt.Errorf("%w: %s", ErrInvalid, gnomeHiDPIRefused)
	}
	id, err := b.reg.add(m)
	if err != nil {
		return Display{}, err
	}
	d, _ := b.find(id)
	return d, nil
}

func (b *gnomeBackend) find(id string) (Display, bool) {
	for _, d := range b.reg.displays() {
		if d.ID == id {
			return d, true
		}
	}
	return Display{}, false
}

func (b *gnomeBackend) remove(_ context.Context, id string) error {
	if !b.reg.remove(id) {
		return ErrNotFound
	}
	return nil
}

// setMode changes the size requested at the next share.
func (b *gnomeBackend) setMode(_ context.Context, id string, m Mode) error {
	if _, ok := b.reg.lookup(id); !ok {
		return ErrNotFound
	}
	if err := m.Validate(); err != nil {
		return err
	}
	if m.Scale != 1 {
		return fmt.Errorf("%w: %s", ErrInvalid, gnomeHiDPIRefused)
	}
	b.reg.update(id, m)
	return nil
}

func (b *gnomeBackend) close() error {
	b.reg.clear()
	return nil
}

func (b *gnomeBackend) ownedVirtualIDs() []string {
	ds := b.reg.displays()
	ids := make([]string, 0, len(ds))
	for _, d := range ds {
		ids = append(ids, d.ID)
	}
	return ids
}
