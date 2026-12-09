// Package rtc defines TailAssist's WebRTC PeerConnection, Host-embedded
// Mini-SFU (3-6 participant Meet forwarding), DERP relay quality stats, and
// DataChannel router interfaces.
//
// Milestone 2 integrates github.com/pion/webrtc/v4 to back PeerSession and MiniSFU.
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
)

// ErrChannelUnhandled is returned when no handler is registered for a channel label.
var ErrChannelUnhandled = errors.New("no handler registered for data channel")

// ICEConfig describes STUN/TURN and Tailscale ICE preferences.
type ICEConfig struct {
	STUNURLs     []string
	TURNURLs     []string
	ForceRelay   bool
	MaxMeetPeers int // Defaults to 6 for Host-embedded Mini-SFU
}

// QualityStats summarizes live RTCP metrics used for DERP/bandwidth adaptation.
type QualityStats struct {
	PeerID          string  `json:"peer_id"`
	RTTMillis       float64 `json:"rtt_ms"`
	PacketLossRatio float64 `json:"packet_loss_ratio"`
	BitrateKbps     int     `json:"bitrate_kbps"`
	RelayedViaDERP  bool    `json:"relayed_via_derp"`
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

// DataChannelHandler processes inbound messages for a specific DataChannel label.
type DataChannelHandler func(ctx context.Context, peerID string, payload []byte) error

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
func (r *DataChannelRouter) Route(ctx context.Context, peerID string, label DataChannelLabel, payload []byte) error {
	r.mu.RLock()
	fn, ok := r.handlers[label]
	r.mu.RUnlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrChannelUnhandled, label)
	}
	return fn(ctx, peerID, payload)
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
