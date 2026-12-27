//go:build darwin

package remoteunlock

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

var errNativeSetupRequired = errors.New("open the signed native TailConnect app to configure remote unlock")

func callNativeSetup(ctx context.Context, r request) (response, error) {
	out := response{ID: r.ID}
	if r.Operation != "register" && r.Operation != "unregister" && r.Operation != "open_settings" {
		return out, errors.New("invalid native setup operation")
	}
	path, nonce := os.Getenv("TAILCONNECT_DARWIN_OVERLAY_SOCK"), os.Getenv("TAILCONNECT_NATIVE_UPDATE_NONCE")
	if !filepath.IsAbs(path) || len(nonce) < 32 || len(nonce) > 128 {
		return out, errNativeSetupRequired
	}
	info, err := os.Lstat(path)
	if err != nil {
		return out, fmt.Errorf("%w: private application bridge unavailable", errNativeSetupRequired)
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != uint32(os.Getuid()) || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm()&0077 != 0 {
		return out, fmt.Errorf("%w: native bridge must be a private socket owned by this user", errNativeSetupRequired)
	}
	bounded, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(bounded, "unix", path)
	if err != nil {
		return out, fmt.Errorf("connect native setup bridge: %w", err)
	}
	defer conn.Close()
	deadline, _ := bounded.Deadline()
	if err = conn.SetDeadline(deadline); err != nil {
		return out, err
	}
	stop := context.AfterFunc(bounded, func() { _ = conn.Close() })
	defer stop()
	if err = json.NewEncoder(conn).Encode(struct {
		Kind   string `json:"kind"`
		Action string `json:"action"`
		Nonce  string `json:"nonce"`
	}{"secure_desktop_setup", r.Operation, nonce}); err != nil {
		if bounded.Err() != nil {
			return out, bounded.Err()
		}
		return out, err
	}
	line, err := bufio.NewReaderSize(conn, 4096).ReadSlice('\n')
	if err != nil {
		if bounded.Err() != nil {
			return out, bounded.Err()
		}
		return out, fmt.Errorf("read bounded native setup reply: %w", err)
	}
	var result struct {
		OK    bool   `json:"ok"`
		Error string `json:"error,omitempty"`
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&result); err != nil {
		return out, errors.New("invalid native setup response")
	}
	if err = decoder.Decode(new(any)); err != io.EOF {
		return out, errors.New("trailing native setup response")
	}
	out.OK, out.Error = result.OK, result.Error
	if !out.OK && out.Error == "" {
		out.Error = "native application rejected remote unlock setup"
	}
	return out, nil
}
