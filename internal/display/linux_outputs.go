//go:build linux

package display

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"
)

const (
	outputScaleTolerance     = 0.01
	outputRefreshToleranceHz = 0.5
)

type outputInfo struct {
	name           string
	description    string
	physicalWidth  int
	physicalHeight int
	scale          float64
	refreshHz      float64
}

func (o outputInfo) mode() Mode {
	scale := o.scale
	if scale <= 0 {
		scale = 1
	}
	return Mode{
		Width:     int(math.Round(float64(o.physicalWidth) / scale)),
		Height:    int(math.Round(float64(o.physicalHeight) / scale)),
		Scale:     scale,
		RefreshHz: o.refreshHz,
	}
}

func (o outputInfo) matches(m Mode) bool {
	return o.physicalWidth == int(float64(m.Width)*m.Scale) && o.physicalHeight == int(float64(m.Height)*m.Scale) &&
		math.Abs(o.scale-m.Scale) < outputScaleTolerance && math.Abs(o.refreshHz-m.RefreshHz) < outputRefreshToleranceHz
}

func findOutput(outputs []outputInfo, name string) (outputInfo, bool) {
	for _, o := range outputs {
		if o.name == name {
			return o, true
		}
	}
	return outputInfo{}, false
}

type partialCreateError struct {
	name string
	err  error
}

func (e *partialCreateError) Error() string { return e.err.Error() }
func (e *partialCreateError) Unwrap() error { return e.err }

type outputTool interface {
	desktopName() string
	list(context.Context) ([]outputInfo, error)
	create(ctx context.Context, before []outputInfo) (string, error)
	setMode(ctx context.Context, name string, m Mode) error
	remove(ctx context.Context, name string) error
}

type outputBackend struct {
	tool    outputTool
	backend string
	owned   map[string]Mode
}

func newOutputBackend(name string, tool outputTool) *outputBackend {
	return &outputBackend{tool: tool, backend: name, owned: map[string]Mode{}}
}

func (b *outputBackend) status(ctx context.Context) (Status, error) {
	outputs, err := b.tool.list(ctx)
	if err != nil {
		return Status{}, err
	}
	displays := make([]Display, 0, len(outputs))
	for _, o := range outputs {
		current := o.mode()
		d := Display{ID: o.name, Name: o.name, Current: current, Modes: []Mode{current}}
		if o.description != "" {
			d.Name = o.description
		}
		if _, ok := b.owned[o.name]; ok {
			d.Virtual = true
			d.Name = "TailConnect virtual display " + o.name
		}
		displays = append(displays, d)
	}
	for name := range b.owned {
		if _, ok := findOutput(outputs, name); !ok {
			delete(b.owned, name)
		}
	}
	return Status{
		Backend:    b.backend,
		CanCreate:  true,
		CanSetMode: true,
		Hint:       fmt.Sprintf("TailConnect adds headless %s outputs. Only outputs TailConnect created can be changed or removed here.", b.tool.desktopName()),
		Displays:   displays,
	}, nil
}

func (b *outputBackend) create(ctx context.Context, m Mode) (Display, error) {
	if err := m.Validate(); err != nil {
		return Display{}, err
	}
	before, err := b.tool.list(ctx)
	if err != nil {
		return Display{}, err
	}
	name, err := b.tool.create(ctx, before)
	if err != nil {
		var partial *partialCreateError
		if errors.As(err, &partial) && validOutputName(partial.name) == nil {
			b.rollbackNewOutput(ctx, partial.name, before)
		}
		return Display{}, err
	}
	if err := validOutputName(name); err != nil {
		return Display{}, err
	}
	if err := b.applyAndVerifyMode(ctx, name, m); err != nil {
		b.rollbackNewOutput(ctx, name, before)
		return Display{}, err
	}
	b.owned[name] = m
	return Display{ID: name, Name: "TailConnect virtual display " + name, Virtual: true, Current: m, Modes: []Mode{m}}, nil
}

func (b *outputBackend) rollbackNewOutput(ctx context.Context, name string, before []outputInfo) {
	if _, existed := findOutput(before, name); existed {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if after, err := b.tool.list(ctx); err == nil {
		if _, ok := findOutput(after, name); !ok {
			return
		}
	}
	_ = b.tool.remove(ctx, name)
}

func (b *outputBackend) applyAndVerifyMode(ctx context.Context, name string, m Mode) error {
	if err := b.tool.setMode(ctx, name, m); err != nil {
		return err
	}
	outputs, err := b.tool.list(ctx)
	if err != nil {
		return err
	}
	o, ok := findOutput(outputs, name)
	if !ok {
		return fmt.Errorf("%s output %s disappeared after its mode was set", b.tool.desktopName(), name)
	}
	if !o.matches(m) {
		return fmt.Errorf("%s did not apply %dx%d @ %s Hz scale %s to %s (it reports %dx%d @ %s Hz scale %s)",
			b.tool.desktopName(), int(float64(m.Width)*m.Scale), int(float64(m.Height)*m.Scale), formatHz(m.RefreshHz), formatScale(m.Scale), name,
			o.physicalWidth, o.physicalHeight, formatHz(o.refreshHz), formatScale(o.scale))
	}
	return nil
}

func (b *outputBackend) remove(ctx context.Context, id string) error {
	if _, ok := b.owned[id]; !ok {
		return fmt.Errorf("%w: only displays TailConnect created can be removed", ErrNotFound)
	}
	if err := b.tool.remove(ctx, id); err != nil {
		return err
	}
	delete(b.owned, id)
	return nil
}

func (b *outputBackend) setMode(ctx context.Context, id string, m Mode) error {
	previous, ok := b.owned[id]
	if !ok {
		return fmt.Errorf("%w: only displays TailConnect created can be changed", ErrNotFound)
	}
	if err := m.Validate(); err != nil {
		return err
	}
	if err := b.applyAndVerifyMode(ctx, id, m); err != nil {
		_ = b.tool.setMode(context.WithoutCancel(ctx), id, previous)
		return err
	}
	b.owned[id] = m
	return nil
}

const outputCloseTimeout = 3 * time.Second

func (b *outputBackend) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), outputCloseTimeout)
	defer cancel()
	var errs []error
	for name := range b.owned {
		if err := b.tool.remove(ctx, name); err != nil {
			errs = append(errs, err)
		}
		delete(b.owned, name)
	}
	return errors.Join(errs...)
}

func (b *outputBackend) ownedVirtualIDs() []string {
	ids := make([]string, 0, len(b.owned))
	for name := range b.owned {
		ids = append(ids, name)
	}
	slices.Sort(ids)
	return ids
}

type hyprctlTool struct{ run commandRunner }

type hyprMonitor struct {
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Width       int     `json:"width"`
	Height      int     `json:"height"`
	RefreshRate float64 `json:"refreshRate"`
	Scale       float64 `json:"scale"`
}

func parseHyprMonitors(data []byte) ([]outputInfo, error) {
	var monitors []hyprMonitor
	if err := json.Unmarshal(data, &monitors); err != nil {
		return nil, fmt.Errorf("parse hyprctl monitors: %w", err)
	}
	out := make([]outputInfo, 0, len(monitors))
	for _, m := range monitors {
		out = append(out, outputInfo{name: m.Name, description: m.Description, physicalWidth: m.Width, physicalHeight: m.Height, scale: m.Scale, refreshHz: m.RefreshRate})
	}
	return out, nil
}

func (hyprctlTool) desktopName() string { return "Hyprland" }

func (t hyprctlTool) list(ctx context.Context) ([]outputInfo, error) {
	out, err := t.run.run(ctx, "hyprctl", "-j", "monitors", "all")
	if err != nil {
		return nil, fmt.Errorf("list Hyprland monitors: %w", err)
	}
	return parseHyprMonitors(out)
}

func (t hyprctlTool) create(ctx context.Context, before []outputInfo) (string, error) {
	for i := 1; i <= maxVirtualDisplays; i++ {
		name := fmt.Sprintf("TAILCONNECT-%d", i)
		if _, taken := findOutput(before, name); taken {
			continue
		}
		if _, err := t.run.run(ctx, "hyprctl", "output", "create", "headless", name); err != nil {
			return "", &partialCreateError{name: name, err: fmt.Errorf("create Hyprland output: %w", err)}
		}
		return name, nil
	}
	return "", fmt.Errorf("all %d TailConnect output names are in use", maxVirtualDisplays)
}

func (t hyprctlTool) setMode(ctx context.Context, name string, m Mode) error {
	if err := validOutputName(name); err != nil {
		return err
	}
	if err := m.Validate(); err != nil {
		return err
	}
	rule := fmt.Sprintf("%s,%dx%d@%s,auto,%s", name, int(float64(m.Width)*m.Scale), int(float64(m.Height)*m.Scale), formatHz(m.RefreshHz), formatScale(m.Scale))
	if _, err := t.run.run(ctx, "hyprctl", "keyword", "monitor", rule); err != nil {
		return fmt.Errorf("set Hyprland mode: %w", err)
	}
	return nil
}

func (t hyprctlTool) remove(ctx context.Context, name string) error {
	if err := validOutputName(name); err != nil {
		return err
	}
	if _, err := t.run.run(ctx, "hyprctl", "output", "remove", name); err != nil {
		return fmt.Errorf("remove Hyprland output: %w", err)
	}
	return nil
}

type swaymsgTool struct{ run commandRunner }

type swayOutput struct {
	Name        string  `json:"name"`
	Make        string  `json:"make"`
	Model       string  `json:"model"`
	Scale       float64 `json:"scale"`
	CurrentMode struct {
		Width             int `json:"width"`
		Height            int `json:"height"`
		RefreshMillihertz int `json:"refresh"`
	} `json:"current_mode"`
}

func parseSwayOutputs(data []byte) ([]outputInfo, error) {
	var outputs []swayOutput
	if err := json.Unmarshal(data, &outputs); err != nil {
		return nil, fmt.Errorf("parse swaymsg outputs: %w", err)
	}
	out := make([]outputInfo, 0, len(outputs))
	for _, o := range outputs {
		desc := ""
		if o.Make != "" && o.Make != "Unknown" {
			desc = o.Make + " " + o.Model
		}
		out = append(out, outputInfo{
			name: o.Name, description: desc,
			physicalWidth: o.CurrentMode.Width, physicalHeight: o.CurrentMode.Height,
			scale: o.Scale, refreshHz: float64(o.CurrentMode.RefreshMillihertz) / 1000,
		})
	}
	return out, nil
}

func (swaymsgTool) desktopName() string { return "Sway" }

func (t swaymsgTool) list(ctx context.Context) ([]outputInfo, error) {
	out, err := t.run.run(ctx, "swaymsg", "-t", "get_outputs", "-r")
	if err != nil {
		return nil, fmt.Errorf("list Sway outputs: %w", err)
	}
	return parseSwayOutputs(out)
}

// swaymsg create_output accepts no name argument and does
// not return the created HEADLESS-<n> name, so it must be found by diffing
// get_outputs before and after creation.
func (t swaymsgTool) create(ctx context.Context, before []outputInfo) (string, error) {
	if _, err := t.run.run(ctx, "swaymsg", "create_output"); err != nil {
		return "", fmt.Errorf("create Sway output: %w", err)
	}
	after, err := t.list(ctx)
	if err != nil {
		return "", err
	}
	var added []string
	for _, o := range after {
		if _, existed := findOutput(before, o.name); !existed {
			added = append(added, o.name)
		}
	}
	if len(added) != 1 {
		return "", fmt.Errorf("Sway reported %d new outputs after create_output; expected one", len(added))
	}
	return added[0], nil
}

func (t swaymsgTool) setMode(ctx context.Context, name string, m Mode) error {
	if err := validOutputName(name); err != nil {
		return err
	}
	if err := m.Validate(); err != nil {
		return err
	}
	mode := fmt.Sprintf("%dx%d@%sHz", int(float64(m.Width)*m.Scale), int(float64(m.Height)*m.Scale), formatHz(m.RefreshHz))
	if _, err := t.run.run(ctx, "swaymsg", "output", name, "mode", mode, "scale", formatScale(m.Scale)); err != nil {
		return fmt.Errorf("set Sway mode: %w", err)
	}
	return nil
}

func (t swaymsgTool) remove(ctx context.Context, name string) error {
	if err := validOutputName(name); err != nil {
		return err
	}
	if _, err := t.run.run(ctx, "swaymsg", "output", name, "unplug"); err != nil {
		return fmt.Errorf("remove Sway output: %w", err)
	}
	return nil
}
