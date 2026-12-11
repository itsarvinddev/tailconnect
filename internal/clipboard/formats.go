package clipboard

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image/png"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxPlatformBytes bounds clipboard allocations before payloads reach LoopGuard.
const MaxPlatformBytes = 2 * 1024 * 1024

func ValidateItem(item Item) error {
	if item.Sensitive {
		return ErrSensitiveContent
	}
	if len(item.Data) > MaxPlatformBytes {
		return ErrPayloadTooLarge
	}
	m, err := NormalizeMIME(item.MIMEType)
	if err != nil {
		return err
	}
	if m == "image/png" {
		cfg, err := png.DecodeConfig(bytes.NewReader(item.Data))
		if err != nil {
			return errors.New("invalid clipboard PNG")
		}
		if cfg.Width > 16384 || cfg.Height > 16384 || int64(cfg.Width)*int64(cfg.Height) > 16*1024*1024 {
			return ErrPayloadTooLarge
		}
		if _, err := png.Decode(bytes.NewReader(item.Data)); err != nil {
			return errors.New("invalid clipboard PNG")
		}
	} else if !utf8.Valid(item.Data) {
		return errors.New("clipboard text is not valid UTF-8")
	}
	return nil
}

// limitedOutput bounds helper process output instead of allocating arbitrary
// image or text data returned by another desktop application.
func limitedOutput(ctx context.Context, name string, args ...string) ([]byte, error) {
	return limitedOutputLimit(ctx, MaxPlatformBytes, name, args...)
}

func limitedOutputLimit(ctx context.Context, limit int64, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	p, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	out, readErr := io.ReadAll(io.LimitReader(p, limit+1))
	if int64(len(out)) > limit {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, ErrPayloadTooLarge
	}
	if readErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, readErr
	}
	if err = cmd.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

func preferredMIME(types string) (string, bool) {
	offered := strings.Fields(types)
	for _, wanted := range []string{"image/png", "text/html", "text/plain;charset=utf-8", "text/plain", "UTF8_STRING", "STRING"} {
		for _, actual := range offered {
			if strings.EqualFold(actual, wanted) {
				return actual, true
			}
		}
	}
	return "", false
}

func sensitiveTypes(types string) bool {
	t := strings.ToLower(types)
	return strings.Contains(t, "passwordmanagerhint") || strings.Contains(t, "concealed") || strings.Contains(t, "keepass2-password")
}

// Windows stores HTML as a header with byte offsets into a UTF-8 document.
func encodeCFHTML(fragment []byte) []byte {
	const header = "Version:0.9\r\nStartHTML:%010d\r\nEndHTML:%010d\r\nStartFragment:%010d\r\nEndFragment:%010d\r\n"
	prefix := []byte("<html><body><!--StartFragment-->")
	suffix := []byte("<!--EndFragment--></body></html>")
	start := len(fmt.Sprintf(header, 0, 0, 0, 0))
	end := start + len(prefix) + len(fragment) + len(suffix)
	out := []byte(fmt.Sprintf(header, start, end, start+len(prefix), start+len(prefix)+len(fragment)))
	out = append(out, prefix...)
	out = append(out, fragment...)
	out = append(out, suffix...)
	return append(out, 0)
}

func decodeCFHTML(data []byte) ([]byte, error) {
	readOffset := func(key string) (int, error) {
		// Header is ASCII and usually under 200 bytes. Never search the HTML body.
		header := string(data[:min(len(data), 1024)])
		i := strings.Index(header, key+":")
		if i < 0 {
			return 0, errors.New("missing CF_HTML offset")
		}
		v := header[i+len(key)+1:]
		if n := strings.IndexAny(v, "\r\n"); n >= 0 {
			v = v[:n]
		}
		return strconv.Atoi(strings.TrimSpace(v))
	}
	start, err := readOffset("StartFragment")
	if err != nil {
		return nil, err
	}
	end, err := readOffset("EndFragment")
	if err != nil {
		return nil, err
	}
	if start < 0 || end < start || end > len(data) {
		return nil, errors.New("invalid CF_HTML offsets")
	}
	return append([]byte(nil), data[start:end]...), nil
}

func uint32LE(b []byte, at int) uint32 { return binary.LittleEndian.Uint32(b[at : at+4]) }
