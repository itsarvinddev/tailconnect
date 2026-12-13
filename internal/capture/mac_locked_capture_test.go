package capture

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
)

func TestSendMacLockedCaptureShape(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "c.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("unix sockets unavailable:", err)
	}
	defer ln.Close()
	got := make(chan map[string]any, 4)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadBytes('\n')
			var req map[string]any
			_ = json.Unmarshal(line, &req)
			got <- req
			_, _ = conn.Write([]byte("{\"ok\":true}\n"))
			_ = conn.Close()
		}
	}()
	last := float64(0)
	for _, ttl := range []int{12000, 0, 12000} {
		if err := sendMacLockedCapture(context.Background(), sock, ttl); err != nil {
			t.Fatal(err)
		}
		req := <-got
		if len(req) != 3 || req["kind"] != "locked_capture" || req["ttl_ms"] != float64(ttl) {
			t.Fatalf("unexpected request %v", req)
		}
		// Commands are numbered in send order, exactly representable in JSON.
		seq, _ := req["seq"].(float64)
		if seq <= last || seq >= 1<<53 || seq != float64(int64(seq)) {
			t.Fatalf("sequence %v after %v", seq, last)
		}
		last = seq
	}
	for _, ttl := range []int{-1, 15001} {
		if err := sendMacLockedCapture(context.Background(), sock, ttl); err == nil {
			t.Fatal("accepted out-of-range ttl", ttl)
		}
	}
	if err := sendMacLockedCapture(context.Background(), "", 1); err == nil {
		t.Fatal("accepted missing socket")
	}
}
