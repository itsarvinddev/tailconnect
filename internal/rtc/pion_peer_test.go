package rtc

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/webrtc/v4"
)

type stalledDataChannel struct{}

func (stalledDataChannel) ReadyState() webrtc.DataChannelState { return webrtc.DataChannelStateOpen }
func (stalledDataChannel) BufferedAmount() uint64              { return fileDataBufferedHighWater }

func TestDataChannelDrainStopsOnRevocation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		expiry := time.Now().Add(10 * time.Millisecond)
		allowed := func() bool { return time.Now().Before(expiry) }
		err := waitForDataChannelDrain(ctx, stalledDataChannel{}, ChannelFileData, make(chan struct{}), allowed)
		if !errors.Is(err, errSendPermissionRevoked) {
			t.Fatalf("stalled send returned %v after revocation", err)
		}
	})
}
