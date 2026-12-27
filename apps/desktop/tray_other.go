//go:build !linux

package main

import "log/slog"

func startTray(*slog.Logger, func(), func()) func() { return func() {} }

func closeAppWindows(*slog.Logger) {}
