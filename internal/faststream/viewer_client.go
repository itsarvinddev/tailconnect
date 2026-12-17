package faststream

import (
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// NativeViewerStatus snapshots live state of a desktop ViewerClient pumping
// zero-jitter RS-FEC frames into an OS native GPU viewer sink (macOS Metal,
// Windows D3D11 DXVA, or Linux VA-API DMA-BUF).
type NativeViewerStatus struct {
	Active          bool   `json:"active"`
	Transport       string `json:"transport,omitempty"`
	Codec           string `json:"codec,omitempty"`
	HDR             bool   `json:"hdr,omitempty"`
	Chroma444       bool   `json:"chroma_444,omitempty"`
	Frames          uint64 `json:"frames"`
	FECRecovered    uint64 `json:"fec_recovered"`
	EncodeLatencyUs uint32 `json:"encode_latency_us,omitempty"`
}

// ViewerClientConfig configures a desktop ViewerClient.
type ViewerClientConfig struct {
	SessionToken uint64
	AEADKey      []byte
	Transport    string // "udp-fec" | "tailcat-udp" | "tsnet-udp"
	// Sink receives 16-byte TAWF framed access units immediately upon assembly.
	// If Sink also implements io.Closer, Close() closes it on teardown.
	Sink         io.Writer
	OnAudioFrame func(opus []byte)
	OnStatus     func(NativeViewerStatus)
}

// ViewerClient connects a FastStream UDP/Tailcat peer directly to a native OS
// TAWF video decoder sink with zero jitter buffering and automatic handshake.
type ViewerClient struct {
	peer      *Peer
	sink      io.Writer
	transport string
	onStatus  func(NativeViewerStatus)

	sinkMu    sync.Mutex
	statusMu  sync.RWMutex
	status    NativeViewerStatus
	gotFrame  atomic.Bool
	closed    atomic.Bool
	stopHello chan struct{}
	closeOnce sync.Once
}

// NewViewerClient starts a FastStream desktop viewer over conn and immediately
// sends authenticated KindHello datagrams until the first video frame arrives.
func NewViewerClient(conn net.Conn, cfg ViewerClientConfig) (*ViewerClient, error) {
	if conn == nil {
		return nil, errors.New("faststream: nil viewer conn")
	}
	if cfg.Sink == nil {
		return nil, errors.New("faststream: nil TAWF sink")
	}
	transport := cfg.Transport
	if transport == "" {
		transport = "udp-fec"
	}
	vc := &ViewerClient{
		sink:      cfg.Sink,
		transport: transport,
		onStatus:  cfg.OnStatus,
		stopHello: make(chan struct{}),
		status: NativeViewerStatus{
			Transport: transport,
		},
	}
	peer, err := NewPeer(conn, Config{
		SessionToken: cfg.SessionToken,
		AEADKey:      cfg.AEADKey,
		MinParity:    1,
		OnVideoFrame: vc.handleVideoFrame,
		OnAudioFrame: cfg.OnAudioFrame,
	})
	if err != nil {
		return nil, err
	}
	vc.peer = peer
	go vc.helloLoop()
	return vc, nil
}

func (vc *ViewerClient) helloLoop() {
	_ = vc.peer.SendHello()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for i := 0; i < 8; i++ {
		select {
		case <-vc.stopHello:
			return
		case <-vc.peer.Done():
			return
		case <-ticker.C:
			if vc.gotFrame.Load() {
				return
			}
			_ = vc.peer.SendHello()
		}
	}
}

func (vc *ViewerClient) handleVideoFrame(frame ReceivedVideoFrame) {
	if vc.closed.Load() {
		return
	}
	vc.gotFrame.Store(true)

	vc.sinkMu.Lock()
	err := WriteTAWFFrame(vc.sink, frame.Codec, frame.KeyFrame, frame.HDR, frame.Chroma444, frame.EncodeLatencyUs, 16667, frame.Data)
	vc.sinkMu.Unlock()
	if err != nil {
		go func() { _ = vc.Close() }()
		return
	}

	codecName := frame.Codec.String()
	vc.statusMu.Lock()
	changed := !vc.status.Active ||
		vc.status.Codec != codecName ||
		vc.status.HDR != frame.HDR ||
		vc.status.Chroma444 != frame.Chroma444
	vc.status.Active = true
	vc.status.Codec = codecName
	vc.status.HDR = frame.HDR
	vc.status.Chroma444 = frame.Chroma444
	vc.status.Frames++
	if frame.RecoveredByFEC {
		vc.status.FECRecovered++
	}
	vc.status.EncodeLatencyUs = frame.EncodeLatencyUs
	snap := vc.status
	vc.statusMu.Unlock()

	if changed && vc.onStatus != nil {
		vc.onStatus(snap)
	}
}

// SendInput sends a compact binary HID input packet directly to the host over UDP.
func (vc *ViewerClient) SendInput(rawHID []byte) error {
	if vc == nil || vc.peer == nil {
		return net.ErrClosed
	}
	return vc.peer.SendInput(rawHID)
}

// RequestKeyframe asks the host for an immediate IDR frame over UDP.
func (vc *ViewerClient) RequestKeyframe() error {
	if vc == nil || vc.peer == nil {
		return net.ErrClosed
	}
	return vc.peer.RequestKeyframe()
}

// Status returns the live native viewer pipeline status.
func (vc *ViewerClient) Status() NativeViewerStatus {
	vc.statusMu.RLock()
	defer vc.statusMu.RUnlock()
	return vc.status
}

// Done is closed when the underlying FastStream peer exits.
func (vc *ViewerClient) Done() <-chan struct{} {
	return vc.peer.Done()
}

// Close shuts down the FastStream UDP peer and closes the native TAWF sink.
func (vc *ViewerClient) Close() error {
	var err error
	vc.closeOnce.Do(func() {
		vc.closed.Store(true)
		close(vc.stopHello)
		err = vc.peer.Close()
		vc.sinkMu.Lock()
		if closer, ok := vc.sink.(io.Closer); ok {
			_ = closer.Close()
		}
		vc.sinkMu.Unlock()
		vc.statusMu.Lock()
		wasActive := vc.status.Active
		vc.status.Active = false
		snap := vc.status
		vc.statusMu.Unlock()
		if wasActive && vc.onStatus != nil {
			vc.onStatus(snap)
		}
	})
	return err
}
