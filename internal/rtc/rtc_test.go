package rtc

import (
	"context"
	"errors"
	"testing"
)

func TestDataChannelRouterDispatch(t *testing.T) {
	router := NewDataChannelRouter()

	var gotPeer string
	var gotPayload string
	if err := router.Register(ChannelChat, func(_ context.Context, peerID string, payload []byte) error {
		gotPeer = peerID
		gotPayload = string(payload)
		return nil
	}); err != nil {
		t.Fatalf("Register failed: %v", err)
	}

	if err := router.Route(context.Background(), "p_1", ChannelChat, []byte("hello")); err != nil {
		t.Fatalf("Route failed: %v", err)
	}
	if gotPeer != "p_1" || gotPayload != "hello" {
		t.Fatalf("unexpected dispatch: peer=%q payload=%q", gotPeer, gotPayload)
	}

	if err := router.Route(context.Background(), "p_1", ChannelFiles, []byte("{}")); !errors.Is(err, ErrChannelUnhandled) {
		t.Fatalf("expected ErrChannelUnhandled, got %v", err)
	}
}
