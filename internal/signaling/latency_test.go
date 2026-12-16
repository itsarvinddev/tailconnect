package signaling

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

func TestLatencyProbeReply(t *testing.T) {
	now := time.UnixMicro(1_797_400_000_123_456)
	req := protocol.LatencyProbe{ClientSentMs: 4242.5, After: 7}

	// No outbound screen track: the clock exchange still completes.
	reply := latencyProbeReply(req, rtc.FrameLatencyReport{}, false, now)
	if reply.ClientSentMs != 4242.5 || reply.HostMs != 1_797_400_000_123.456 || reply.Native || len(reply.RTP) != 0 {
		t.Fatalf("clock-only reply: %+v", reply)
	}

	read := now.Add(-40 * time.Millisecond)
	report := rtc.FrameLatencyReport{Native: true, Next: 9, Frames: []rtc.FrameLatency{
		{Seq: 8, RTPTimestamp: 90_000, ReadAt: read, SentAt: read.Add(350 * time.Microsecond), EncodeLatency: 9300 * time.Microsecond, Bytes: 18_000, Key: true},
		{Seq: 9, RTPTimestamp: 91_500, ReadAt: read.Add(16 * time.Millisecond), SentAt: read.Add(16*time.Millisecond + 90*time.Microsecond), Bytes: 2_100},
	}}
	reply = latencyProbeReply(req, report, true, now)
	if !reply.Native || reply.Next != 9 {
		t.Fatalf("reply: %+v", reply)
	}
	want := protocol.LatencyProbe{
		RTP:      []uint32{90_000, 91_500},
		AgeUs:    []int64{40_000, 24_000},
		SendUs:   []int64{350, 90},
		EncodeUs: []int64{9300, 0},
		Bytes:    []int{18_000, 2_100},
		Key:      []bool{true, false},
	}
	for i := range want.RTP {
		if reply.RTP[i] != want.RTP[i] || reply.AgeUs[i] != want.AgeUs[i] || reply.SendUs[i] != want.SendUs[i] ||
			reply.EncodeUs[i] != want.EncodeUs[i] || reply.Bytes[i] != want.Bytes[i] || reply.Key[i] != want.Key[i] {
			t.Fatalf("frame %d: %+v", i, reply)
		}
	}

	// A full reply must stay far below the 64 KiB a data channel message may carry.
	full := rtc.FrameLatencyReport{Native: true}
	for i := range 180 {
		full.Frames = append(full.Frames, rtc.FrameLatency{
			RTPTimestamp: 4_000_000_000 + uint32(i), ReadAt: read, SentAt: now,
			EncodeLatency: 40 * time.Millisecond, Bytes: 4 << 20, Key: true,
		})
	}
	raw, err := json.Marshal(protocol.ControlMessage{Kind: "latency_stats", Latency: latencyProbeReply(req, full, true, now), SentAt: now})
	if err != nil || len(raw) > 16<<10 {
		t.Fatalf("full reply is %d bytes (err %v)", len(raw), err)
	}
}

// The control channel decoder rejects unknown fields. This is the exact
// message the web client sends, so a renamed field fails here and not in a
// live call where the request would vanish without an error.
func TestLatencyRequestFromWebClientIsAccepted(t *testing.T) {
	raw := []byte(`{"kind":"latency_request","latency":{"client_sent_ms":81234.5,"after":3},"sent_at":"2026-12-16T10:00:00.000Z"}`)
	var msg protocol.ControlMessage
	if err := protocol.DecodeJSON(raw, &msg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if msg.Kind != "latency_request" || msg.Latency == nil || msg.Latency.ClientSentMs != 81234.5 || msg.Latency.After != 3 {
		t.Fatalf("decoded %+v", msg)
	}

	s, room, peer, _ := newBinaryInputTestServer(t)
	if err := s.rtc.Router().Route(t.Context(), room.ID, peer.ID, rtc.ChannelControl, raw); err != nil {
		t.Fatalf("route: %v", err)
	}
	// A request without the probe is ignored, not answered with zeroes.
	if err := s.rtc.Router().Route(t.Context(), room.ID, peer.ID, rtc.ChannelControl, []byte(`{"kind":"latency_request"}`)); err != nil {
		t.Fatalf("route without probe: %v", err)
	}
}
