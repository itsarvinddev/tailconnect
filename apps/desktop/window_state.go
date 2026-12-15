package main

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// Screen coordinates are signed physical pixels, including on monitors
// above or to the left of the primary monitor.
type windowRect struct{ Left, Top, Right, Bottom int32 }

type windowState struct {
	X, Y, Width, Height int32
	DPI                 int32
	Maximized           bool
}

func validDPI(dpi int32) int32 {
	if dpi < 48 || dpi > 960 {
		return 96
	}
	return dpi
}

func scaled(px, from, to int32) int32 {
	return int32((int64(px)*int64(to) + int64(from)/2) / int64(from))
}

func minimumSize(kind windowKind, dpi int32) (int32, int32) {
	if kind == viewerWindow {
		return scaled(380, 96, dpi), scaled(260, 96, dpi)
	}
	return scaled(480, 96, dpi), scaled(360, 96, dpi)
}

func (s windowState) valid() bool {
	return s.Width > 0 && s.Height > 0 && s.Width <= 100000 && s.Height <= 100000
}

func placeWindow(kind windowKind, saved windowState, work windowRect, dpi int32) windowState {
	dpi = validDPI(dpi)
	width, height := work.Right-work.Left, work.Bottom-work.Top
	s := saved
	if !saved.valid() {
		s = windowState{Width: 1280, Height: 820, DPI: 96}
		if kind == viewerWindow {
			s.Width, s.Height = 1440, 900
		}
	}
	minW, minH := minimumSize(kind, dpi)
	s.Width = min(width, max(minW, scaled(s.Width, validDPI(s.DPI), dpi)))
	s.Height = min(height, max(minH, scaled(s.Height, validDPI(s.DPI), dpi)))
	s.DPI = dpi
	if !saved.valid() {
		s.X, s.Y = work.Left+(width-s.Width)/2, work.Top+(height-s.Height)/2
	} else {
		s.X = max(work.Left, min(s.X, work.Right-s.Width))
		s.Y = max(work.Top, min(s.Y, work.Bottom-s.Height))
	}
	return s
}

func loadWindowStates(path string) map[windowKind]windowState {
	var states map[windowKind]windowState
	if data, err := os.ReadFile(path); err != nil || json.Unmarshal(data, &states) != nil || states == nil {
		return make(map[windowKind]windowState)
	}
	return states
}

// The Windows caller holds a cross-process mutex through read/modify/rename.
func saveWindowState(path string, kind windowKind, state windowState) error {
	states := loadWindowStates(path)
	states[kind] = state
	data, err := json.Marshal(states)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "window-state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(data)
	if err := tmp.Close(); err != nil {
		return err
	}
	if writeErr != nil {
		return writeErr
	}
	return os.Rename(tmp.Name(), path)
}
