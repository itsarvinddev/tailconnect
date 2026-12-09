package tailnet

import (
	"context"
	"errors"
	"testing"
)

func TestLocalDevNodeLifecycle(t *testing.T) {
	ctx := context.Background()
	node := NewLocalDevNode("test-host", "127.0.0.1:0")

	if err := node.Start(ctx); err != nil {
		t.Fatalf("Start() failed: %v", err)
	}

	ln, err := node.ListenTLS(TLSConfig{Addr: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("ListenTLS() failed: %v", err)
	}
	defer func() { _ = node.Close() }()

	if _, err := node.ListenFunnel(FunnelConfig{Addr: ":443"}); !errors.Is(err, ErrFunnelUnsupported) {
		t.Fatalf("expected ErrFunnelUnsupported, got %v", err)
	}

	status := node.Status()
	if !status.Ready || status.Hostname != "test-host" || status.ListenAddr != ln.Addr().String() {
		t.Fatalf("unexpected status: %+v", status)
	}

	who, err := node.WhoIs(ctx, ln.Addr().String())
	if err != nil {
		t.Fatalf("WhoIs() failed: %v", err)
	}
	if who.LoginName == "" || who.NodeName != "test-host" {
		t.Fatalf("unexpected WhoIs identity: %+v", who)
	}
}
