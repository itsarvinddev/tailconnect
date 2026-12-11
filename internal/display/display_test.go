package display

import (
	"context"
	"errors"
	"math"
	"testing"
)

func TestModeRejectsInvalidAndOversizedBackingResolution(t *testing.T) {
	valid := Mode{Width: 1920, Height: 1080, Scale: 2, RefreshHz: 59.94}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	cases := []Mode{
		{Width: 0, Height: 1080, Scale: 1, RefreshHz: 60},
		{Width: 1920, Height: -1, Scale: 1, RefreshHz: 60},
		{Width: 8193, Height: 1080, Scale: 1, RefreshHz: 60},
		{Width: 5000, Height: 500, Scale: 2, RefreshHz: 60},
		{Width: 500, Height: 5000, Scale: 2, RefreshHz: 60},
		{Width: 1920, Height: 1080, Scale: 1.5, RefreshHz: 60},
		{Width: 1920, Height: 1080, Scale: math.NaN(), RefreshHz: 60},
		{Width: 1920, Height: 1080, Scale: 1, RefreshHz: 0},
		{Width: 1920, Height: 1080, Scale: 1, RefreshHz: 241},
		{Width: 1920, Height: 1080, Scale: 1, RefreshHz: math.NaN()},
		{Width: 1920, Height: 1080, Scale: 1, RefreshHz: math.Inf(1)},
	}
	for _, mode := range cases {
		if err := mode.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("mode %+v: got %v", mode, err)
		}
	}
}

type countingBackend struct{ calls int }

func (b *countingBackend) status(context.Context) (Status, error) { b.calls++; return Status{}, nil }
func (b *countingBackend) create(context.Context, Mode) (Display, error) {
	b.calls++
	return Display{}, nil
}
func (b *countingBackend) remove(context.Context, string) error        { b.calls++; return nil }
func (b *countingBackend) setMode(context.Context, string, Mode) error { b.calls++; return nil }
func (b *countingBackend) close() error                                { return nil }
func TestInvalidRequestsNeverReachPlatformBackend(t *testing.T) {
	b := &countingBackend{}
	m := &Manager{backend: b}
	ctx := context.Background()
	if _, err := m.Create(ctx, Mode{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("create: %v", err)
	}
	if err := m.SetMode(ctx, "", Mode{1920, 1080, 1, 60}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("set mode: %v", err)
	}
	if err := m.Remove(ctx, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("remove: %v", err)
	}
	if b.calls != 0 {
		t.Fatalf("backend called %d times", b.calls)
	}
}
