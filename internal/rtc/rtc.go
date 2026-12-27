package rtc

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

type DataChannelLabel string

const (
	ChannelControl   DataChannelLabel = "control"
	ChannelInput     DataChannelLabel = "input"
	ChannelClipboard DataChannelLabel = "clipboard"
	ChannelChat      DataChannelLabel = "chat"
	ChannelFiles     DataChannelLabel = "files"
	ChannelFileData  DataChannelLabel = "filedata"
)

var AllDataChannels = []DataChannelLabel{
	ChannelControl,
	ChannelInput,
	ChannelClipboard,
	ChannelChat,
	ChannelFiles,
	ChannelFileData,
}

var (
	ErrChannelUnhandled = errors.New("no handler registered for data channel")
	ErrChannelNotOpen   = errors.New("data channel is not open")
	ErrOfferCollision   = errors.New("local offer awaiting answer")
	ErrPeerNotFound     = errors.New("webrtc peer session not found")
)

type ICEConfig struct {
	STUNURLs     []string
	TURNURLs     []string
	TURNUsername string
	TURNCred     string
	ForceRelay   bool
	MaxMeetPeers int
}

type QualityStats struct {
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
	Candidates          string  `json:"-"`
}

type PeerCodecCaps struct {
	VP8        bool
	AV1        bool
	H265Main10 bool
	H265       bool
	H264High   bool
	H264       bool
}

type PeerSession interface {
	PeerID() string
	SetRemoteOffer(ctx context.Context, sdp string) (answerSDP string, err error)
	AddICECandidate(ctx context.Context, candidate string) error
	SendData(ctx context.Context, label DataChannelLabel, payload []byte) error
	Stats() QualityStats
	Close() error
}

type MiniSFU interface {
	AddPeer(ctx context.Context, peer PeerSession) error
	RemovePeer(peerID string) error
	PeerCount() int
	Close() error
}

type DataChannelHandler func(ctx context.Context, roomID, peerID string, payload []byte) error

type DataChannelRouter struct {
	mu       sync.RWMutex
	handlers map[DataChannelLabel]DataChannelHandler
}

func NewDataChannelRouter() *DataChannelRouter {
	return &DataChannelRouter{
		handlers: make(map[DataChannelLabel]DataChannelHandler),
	}
}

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

func (r *DataChannelRouter) RegisteredChannels() []DataChannelLabel {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]DataChannelLabel, 0, len(r.handlers))
	for k := range r.handlers {
		out = append(out, k)
	}
	return out
}
