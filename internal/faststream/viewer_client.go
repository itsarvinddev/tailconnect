package faststream

import (
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultViewerTransport  = "udp-fec"
	helloRetryInterval      = 150 * time.Millisecond
	helloMaxRetries         = 8
	defaultViewerFrameDurUs = 16667
)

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

type ViewerClientConfig struct {
	SessionToken uint64
	AEADKey      []byte
	Transport    string
	Sink         io.Writer
	OnAudioFrame func(opus []byte)
	OnStatus     func(NativeViewerStatus)
}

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

func NewViewerClient(conn net.Conn, cfg ViewerClientConfig) (*ViewerClient, error) {
	if conn == nil {
		return nil, errors.New("faststream: nil viewer conn")
	}
	if cfg.Sink == nil {
		return nil, errors.New("faststream: nil TAWF sink")
	}
	transport := cfg.Transport
	if transport == "" {
		transport = defaultViewerTransport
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
	ticker := time.NewTicker(helloRetryInterval)
	defer ticker.Stop()
	for i := 0; i < helloMaxRetries; i++ {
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
	err := WriteTAWFFrame(vc.sink, frame.Codec, frame.KeyFrame, frame.HDR, frame.Chroma444, frame.EncodeLatencyUs, defaultViewerFrameDurUs, frame.Data)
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

func (vc *ViewerClient) SendInput(rawHID []byte) error {
	if vc == nil || vc.peer == nil {
		return net.ErrClosed
	}
	return vc.peer.SendInput(rawHID)
}

func (vc *ViewerClient) RequestKeyframe() error {
	if vc == nil || vc.peer == nil {
		return net.ErrClosed
	}
	return vc.peer.RequestKeyframe()
}

func (vc *ViewerClient) Status() NativeViewerStatus {
	vc.statusMu.RLock()
	defer vc.statusMu.RUnlock()
	return vc.status
}

func (vc *ViewerClient) Done() <-chan struct{} {
	return vc.peer.Done()
}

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
