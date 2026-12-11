//go:build darwin

package remoteunlock

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func nativeSetupTestSocket(t *testing.T, handle func(net.Conn)) (string, <-chan struct{}) {
	t.Helper()
	// Avoid macOS's short AF_UNIX path limit and keep temporary native tests in
	// the caller's build-slot TMPDIR.
	dir, err := os.MkdirTemp("", "ta-setup-")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ipc")
	listener, err := net.Listen("unix", path)
	if err != nil {
		os.RemoveAll(dir)
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0600); err != nil {
		listener.Close()
		os.RemoveAll(dir)
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(); os.RemoveAll(dir) })
	t.Setenv("TAILASSIST_DARWIN_OVERLAY_SOCK", path)
	t.Setenv("TAILASSIST_NATIVE_UPDATE_NONCE", strings.Repeat("a", 64))
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		handle(conn)
	}()
	return path, done
}

func TestNativeSetupUsesAuthenticatedApplicationAndExactActions(t *testing.T) {
	for _, operation := range []string{"register", "unregister", "open_settings"} {
		t.Run(operation, func(t *testing.T) {
			_, done := nativeSetupTestSocket(t, func(conn net.Conn) {
				var message map[string]string
				if err := json.NewDecoder(conn).Decode(&message); err != nil {
					t.Error(err)
					return
				}
				if len(message) != 3 || message["kind"] != "secure_desktop_setup" || message["action"] != operation || message["nonce"] != strings.Repeat("a", 64) {
					t.Errorf("invalid setup message: %v", message)
				}
				_, _ = io.WriteString(conn, "{\"ok\":true}\n")
			})
			b := &darwinBridge{process: &processBridge{path: "/must-not-execute-cli-for-setup"}}
			defer b.Close()
			result, err := b.Call(context.Background(), request{ID: 7, Operation: operation})
			if err != nil || !result.OK || result.ID != 7 {
				t.Fatalf("GUI setup failed: %+v %v", result, err)
			}
			<-done
			if b.process.cmd != nil {
				t.Fatal("setup incorrectly launched the auxiliary CLI")
			}
		})
	}
}

func TestNativeSetupRequiresNativeAppEnvironmentAndPrivateSocket(t *testing.T) {
	t.Setenv("TAILASSIST_DARWIN_OVERLAY_SOCK", "")
	t.Setenv("TAILASSIST_NATIVE_UPDATE_NONCE", "")
	if _, err := callNativeSetup(context.Background(), request{Operation: "register"}); !errors.Is(err, errNativeSetupRequired) {
		t.Fatalf("bare CLI did not guide owner to native app: %v", err)
	}
	var called atomic.Bool
	path, _ := nativeSetupTestSocket(t, func(net.Conn) { called.Store(true) })
	t.Setenv("TAILASSIST_NATIVE_UPDATE_NONCE", "short")
	if _, err := callNativeSetup(context.Background(), request{Operation: "register"}); !errors.Is(err, errNativeSetupRequired) {
		t.Fatal("unbound setup accepted")
	}
	t.Setenv("TAILASSIST_NATIVE_UPDATE_NONCE", strings.Repeat("a", 64))
	if err := os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	if _, err := callNativeSetup(context.Background(), request{Operation: "register"}); !errors.Is(err, errNativeSetupRequired) {
		t.Fatal("non-private setup socket accepted")
	}
	if called.Load() {
		t.Fatal("untrusted setup reached native application")
	}
	if _, err := callNativeSetup(context.Background(), request{Operation: "register; unexpected"}); err == nil {
		t.Fatal("arbitrary native action accepted")
	}
}

func TestNativeSetupPreservesOSFailureAndBoundsReply(t *testing.T) {
	t.Run("OS rejection", func(t *testing.T) {
		_, done := nativeSetupTestSocket(t, func(conn net.Conn) {
			var message any
			_ = json.NewDecoder(conn).Decode(&message)
			_, _ = io.WriteString(conn, "{\"ok\":false,\"error\":\"Operation not permitted\"}\n")
		})
		m := &Manager{rpc: &darwinBridge{process: &processBridge{}}}
		defer m.Close()
		if err := m.Register(context.Background()); err == nil || !strings.Contains(err.Error(), "Operation not permitted") {
			t.Fatalf("OS setup rejection hidden: %v", err)
		}
		<-done
	})
	for name, reply := range map[string]string{"wrong type": "{\"ok\":\"true\"}\n", "extra object": "{\"ok\":true}{}\n", "unknown field": "{\"ok\":true,\"command\":\"bad\"}\n", "oversized": "{\"ok\":true,\"error\":\"" + strings.Repeat("x", 8192) + "\"}\n"} {
		t.Run(name, func(t *testing.T) {
			_, done := nativeSetupTestSocket(t, func(conn net.Conn) {
				var message any
				_ = json.NewDecoder(conn).Decode(&message)
				_, _ = io.WriteString(conn, reply)
			})
			if _, err := callNativeSetup(context.Background(), request{Operation: "register"}); err == nil {
				t.Fatal("malformed native reply accepted")
			}
			<-done
		})
	}
}

func TestNativeSetupCancellationClosesPendingRequest(t *testing.T) {
	entered := make(chan struct{})
	_, done := nativeSetupTestSocket(t, func(conn net.Conn) {
		var message any
		_ = json.NewDecoder(conn).Decode(&message)
		close(entered)
		_, _ = io.Copy(io.Discard, conn)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := callNativeSetup(ctx, request{Operation: "register"}); result <- err }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("request did not reach native socket")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation lost: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled setup remained blocked")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancelled setup retained connection")
	}
}

func TestNativeSetupAllowsOSAuthorizationAndHonorsEarlierDeadline(t *testing.T) {
	t.Run("authorization may take more than four seconds", func(t *testing.T) {
		_, done := nativeSetupTestSocket(t, func(conn net.Conn) {
			_ = conn.SetDeadline(time.Now().Add(6 * time.Second))
			var message any
			_ = json.NewDecoder(conn).Decode(&message)
			time.Sleep(4100 * time.Millisecond)
			_, _ = io.WriteString(conn, "{\"ok\":true}\n")
		})
		m := &Manager{rpc: &darwinBridge{process: &processBridge{}}}
		defer m.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		if err := m.Register(ctx); err != nil {
			t.Fatalf("OS authorization wait was cut short: %v", err)
		}
		<-done
	})
	t.Run("caller deadline remains bounded", func(t *testing.T) {
		_, done := nativeSetupTestSocket(t, func(conn net.Conn) {
			var message any
			_ = json.NewDecoder(conn).Decode(&message)
			_, _ = io.Copy(io.Discard, conn)
		})
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		before := time.Now()
		if _, err := callNativeSetup(ctx, request{Operation: "register"}); err == nil {
			t.Fatal("stalled setup ignored caller deadline")
		}
		if time.Since(before) > time.Second {
			t.Fatal("short caller deadline was replaced by OS authorization timeout")
		}
		<-done
	})
}
