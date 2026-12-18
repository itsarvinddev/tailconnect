package telemetry

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
)

const maxCrashLogRead = 256 << 10

func CrashLogPath(statePath string, component CrashComponent) string {
	if statePath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(statePath), "crash-"+string(component)+".log")
}

func (c *Client) CaptureCrashes(path string, component CrashComponent) {
	c.captureCrashes(path, component, func(f *os.File) error {
		return debug.SetCrashOutput(f, debug.CrashOptions{})
	})
}

func (c *Client) captureCrashes(path string, component CrashComponent, setOutput func(*os.File) error) {
	if path == "" {
		return
	}
	prev := path + ".prev"
	if _, err := os.Stat(prev); errors.Is(err, os.ErrNotExist) {
		if info, statErr := os.Stat(path); statErr == nil && info.Size() > 0 {
			if renameErr := os.Rename(path, prev); renameErr != nil {
				c.debugLog("crash log not rotated", renameErr)
			}
		}
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		c.debugLog("crash log dir unavailable", err)
	} else if f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err != nil {
		c.debugLog("crash log not opened", err)
	} else {
		if err := setOutput(f); err != nil {
			c.debugLog("crash output not set", err)
		}
		_ = f.Close()
	}

	raw, err := readCrashLog(prev)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			c.debugLog("previous crash log unreadable", err)
		}
		return
	}
	if err := os.Remove(prev); err != nil {
		c.debugLog("previous crash log not removed", err)
	}
	parsed, ok := ParseGoCrash(string(raw))
	if !ok {
		return
	}
	c.RecordCrash(CrashReport{
		Component:  component,
		Kind:       parsed.Kind,
		ErrorClass: parsed.ErrorClass,
		Frames:     parsed.Frames,
	})
}

func readCrashLog(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, maxCrashLogRead))
}

func (c *Client) debugLog(msg string, err error) {
	if c.logger != nil {
		c.logger.Debug("telemetry: "+msg, "error", err)
	}
}
