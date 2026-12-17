// Package rtc implements TailConnect's WebRTC PeerConnection manager (backed by
// github.com/pion/webrtc/v4), 5 labeled SCTP DataChannels, DERP/RTT adaptive
// video bitrate ladder, Host-embedded Mini-SFU interfaces, and DataChannel router.
package rtc

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// DataChannelLabel names the standard SCTP DataChannels negotiated per session.
type DataChannelLabel string

const (
	ChannelControl   DataChannelLabel = "control"
	ChannelInput     DataChannelLabel = "input"
	ChannelClipboard DataChannelLabel = "clipboard"
	ChannelChat      DataChannelLabel = "chat"
	ChannelFiles     DataChannelLabel = "files"
	ChannelFileData  DataChannelLabel = "filedata"
)

// AllDataChannels lists the canonical SCTP channels negotiated per session.
var AllDataChannels = []DataChannelLabel{
	ChannelControl,
	ChannelInput,
	ChannelClipboard,
	ChannelChat,
	ChannelFiles,
	ChannelFileData,
}

var (
	// ErrChannelUnhandled is returned when no handler is registered for a channel label.
	ErrChannelUnhandled = errors.New("no handler registered for data channel")
	// ErrChannelNotOpen is returned when attempting to send before a DataChannel opens.
	ErrChannelNotOpen = errors.New("data channel is not open")
	// ErrPeerNotFound is returned when addressing an unknown room peer session.
	ErrPeerNotFound = errors.New("webrtc peer session not found")
)

// ICEConfig describes STUN/TURN and Tailscale ICE preferences.
type ICEConfig struct {
	STUNURLs     []string
	TURNURLs     []string
	TURNUsername string
	TURNCred     string
	ForceRelay   bool
	MaxMeetPeers int // Defaults to 6 for Host-embedded Mini-SFU
}

// QualityStats summarizes live ICE/RTCP metrics used for DERP/bandwidth adaptation.
type QualityStats struct {
	// Set only for a display fallback. An idle desktop can still have a
	// real REMB measurement that exactly matches a preset bitrate.
	bitrateIsTarget     bool
	PeerID              string  `json:"peer_id"`
	ICEState            string  `json:"ice_state,omitempty"`
	CandidateType       string  `json:"candidate_type,omitempty"`
	RTTMillis           float64 `json:"rtt_ms"`
	PacketLossRatio     float64 `json:"packet_loss_ratio"`
	BitrateKbps         int     `json:"bitrate_kbps"`
	SendBitrateKbps     int     `json:"send_bitrate_kbps,omitempty"`
	RelayedViaDERP      bool    `json:"relayed_via_derp"`
	QualityProfile      string  `json:"quality_profile,omitempty"`
	TargetFPS           int     `json:"target_fps,omitempty"`
	ActiveCodec         string  `json:"active_codec,omitempty"`
	ActiveHDR           bool    `json:"active_hdr,omitempty"`
	OpenChannels        int     `json:"open_channels,omitempty"`
	VideoQueueOverflows uint64  `json:"video_queue_overflows,omitempty"`
	VideoBackpressured  bool    `json:"video_backpressured,omitempty"`
}

// PeerCodecCaps records which video codecs a remote peer's SDP offer supports.
type PeerCodecCaps struct {
	VP8        bool
	AV1        bool
	H265Main10 bool
	H265       bool
	H264High   bool
	H264       bool
}

// PeerSession represents one remote WebRTC peer connection.
type PeerSession interface {
	PeerID() string
	SetRemoteOffer(ctx context.Context, sdp string) (answerSDP string, err error)
	AddICECandidate(ctx context.Context, candidate string) error
	SendData(ctx context.Context, label DataChannelLabel, payload []byte) error
	Stats() QualityStats
	Close() error
}

// MiniSFU forwards incoming audio/video RTP tracks among up to 6 Meet peers
// directly on the host without transcoding.
type MiniSFU interface {
	AddPeer(ctx context.Context, peer PeerSession) error
	RemovePeer(peerID string) error
	PeerCount() int
	Close() error
}

// DataChannelHandler processes inbound messages with the room and peer identity
// bound to the connection. Neither identifier comes from the payload.
type DataChannelHandler func(ctx context.Context, roomID, peerID string, payload []byte) error

// DataChannelRouter dispatches inbound SCTP messages to subsystem handlers.
type DataChannelRouter struct {
	mu       sync.RWMutex
	handlers map[DataChannelLabel]DataChannelHandler
}

// NewDataChannelRouter returns an empty thread-safe DataChannelRouter.
func NewDataChannelRouter() *DataChannelRouter {
	return &DataChannelRouter{
		handlers: make(map[DataChannelLabel]DataChannelHandler),
	}
}

// Register binds a handler to a DataChannel label.
func (r *DataChannelRouter) Register(label DataChannelLabel, fn DataChannelHandler) error {
	if label == "" {
		return errors.New("data channel label must not be empty")
	}
	if fn == nil {
		return errors.New("data channel handler must not be nil")
	}
	r.mu.Lock()
	r.handlers[label] = fn
	r.mu.Unlock()
	return nil
}

// Route delivers a payload to the registered handler for label.
func (r *DataChannelRouter) Route(ctx context.Context, roomID, peerID string, label DataChannelLabel, payload []byte) error {
	r.mu.RLock()
	fn, ok := r.handlers[label]
	r.mu.RUnlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrChannelUnhandled, label)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(ctx, roomID, peerID, payload)
}

// RegisteredChannels lists currently registered DataChannel labels.
func (r *DataChannelRouter) RegisteredChannels() []DataChannelLabel {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]DataChannelLabel, 0, len(r.handlers))
	for k := range r.handlers {
		out = append(out, k)
	}
	return out
}
