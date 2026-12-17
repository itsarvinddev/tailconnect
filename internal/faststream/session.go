package faststream

import (
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

// ReceivedVideoFrame is emitted with 0 ms jitter buffer as soon as K shards of
// a video frame arrive (with optional RS FEC reconstruction already applied).
type ReceivedVideoFrame struct {
	FrameID         uint32
	Codec           CodecID
	KeyFrame        bool
	HDR             bool
	Chroma444       bool
	Data            []byte
	EncodeLatencyUs uint32
	RecoveredByFEC  bool
	ReceivedAt      time.Time
}

// Stats summarizes live FastStream transport and FEC recovery metrics.
type Stats struct {
	FramesSent       uint64
	FramesReceived   uint64
	FramesRecovered  uint64 // Frames saved from packet loss in 0 ms via RS FEC!
	FramesDropped    uint64
	DataPacketsSent  uint64
	FECPacketsSent   uint64
	PacketsReceived  uint64
	AudioPacketsSent uint64
	AudioReceived    uint64
	InputPacketsSent uint64
	InputReceived    uint64
	BytesSent        uint64
	BytesReceived    uint64
}

// Config configures a FastStream Peer (either host sender or desktop viewer).
type Config struct {
	SessionToken uint64
	// Optional 32-byte key for ChaCha20-Poly1305 AEAD encryption.
	// Leave nil on WireGuard-encrypted transports (tsnet / tailcat) to avoid
	// double encryption; set a 32-byte key on plain LAN/WAN UDP.
	AEADKey []byte
	// MaxShardPayload defaults to DefaultMaxShardPayload (1280 bytes).
	MaxShardPayload int
	// MinParity sets the baseline RS parity shards per frame (default 1).
	MinParity int
	// OnVideoFrame is called immediately when a complete video frame arrives.
	OnVideoFrame func(ReceivedVideoFrame)
	// OnAudioFrame is called when an Opus audio packet arrives.
	OnAudioFrame func(data []byte)
	// OnInputFrame is called when a raw binary HID input frame arrives.
	OnInputFrame func(data []byte)
	// OnKeyframeRequest is called when the viewer could not recover a frame.
	OnKeyframeRequest func()
}

// Peer is a bidirectional low-latency UDP + Adaptive RS FEC media transport.
type Peer struct {
	conn     net.Conn
	token    uint64
	aead     cipher.AEAD
	maxShard int
	fec      *AdaptiveFEC
	onVideo  func(ReceivedVideoFrame)
	onAudio  func([]byte)
	onInput  func([]byte)
	onKeyReq func()

	sendMu       sync.Mutex
	nextFrameID  atomic.Uint32
	sendNonceSeq atomic.Uint64
	txBuf        []byte
	plainBuf     []byte
	parityPool   [][]byte

	asmMu           sync.Mutex
	slots           [assemblerWindow]*frameSlot
	lastCompleted   uint32
	hasCompleted    bool
	lastKeyReqAt    time.Time
	recvSinceFb     uint32
	expectedSinceFb uint32
	fecRecSinceFb   uint16

	closed atomic.Bool
	doneCh chan struct{}

	// Atomic counters
	framesSent      atomic.Uint64
	framesReceived  atomic.Uint64
	framesRecovered atomic.Uint64
	framesDropped   atomic.Uint64
	dataPktsSent    atomic.Uint64
	fecPktsSent     atomic.Uint64
	pktsReceived    atomic.Uint64
	audioSent       atomic.Uint64
	audioReceived   atomic.Uint64
	inputSent       atomic.Uint64
	inputReceived   atomic.Uint64
	bytesSent       atomic.Uint64
	bytesReceived   atomic.Uint64
}

const assemblerWindow = 16

type frameSlot struct {
	inUse           bool
	completed       bool
	frameID         uint32
	codec           CodecID
	keyFrame        bool
	hdr             bool
	chroma444       bool
	encodeLatencyUs uint32
	k               int
	p               int
	stride          int
	frameLen        int
	received        int
	dataReceived    int
	shards          [][]byte
	present         []bool
}

// NewPeer wraps a connected datagram net.Conn (e.g. *net.UDPConn, tsnet UDP,
// or tailcat ConnPacketConn) as a FastStream Peer and starts its receive loop.
func NewPeer(conn net.Conn, cfg Config) (*Peer, error) {
	if conn == nil {
		return nil, errors.New("faststream: nil conn")
	}
	var aead cipher.AEAD
	if len(cfg.AEADKey) > 0 {
		var err error
		aead, err = chacha20poly1305.New(cfg.AEADKey)
		if err != nil {
			return nil, err
		}
	}
	maxShard := cfg.MaxShardPayload
	if maxShard <= 0 {
		maxShard = DefaultMaxShardPayload
	}
	p := &Peer{
		conn:     conn,
		token:    cfg.SessionToken,
		aead:     aead,
		maxShard: maxShard,
		fec:      NewAdaptiveFEC(cfg.MinParity),
		onVideo:  cfg.OnVideoFrame,
		onAudio:  cfg.OnAudioFrame,
		onInput:  cfg.OnInputFrame,
		onKeyReq: cfg.OnKeyframeRequest,
		txBuf:    make([]byte, HeaderSize+maxShard+64),
		doneCh:   make(chan struct{}),
	}
	for i := range p.slots {
		p.slots[i] = &frameSlot{}
	}
	go p.readLoop()
	return p, nil
}

// Done is closed when the peer's receive loop exits (either on Close or when
// the underlying datagram connection closes).
func (p *Peer) Done() <-chan struct{} { return p.doneCh }

// Close shuts down the FastStream peer and its underlying datagram connection.
func (p *Peer) Close() error {
	if !p.closed.CompareAndSwap(false, true) {
		return nil
	}
	err := p.conn.Close()
	<-p.doneCh
	return err
}

// Stats returns a point-in-time snapshot of transport & FEC counters.
func (p *Peer) Stats() Stats {
	return Stats{
		FramesSent:       p.framesSent.Load(),
		FramesReceived:   p.framesReceived.Load(),
		FramesRecovered:  p.framesRecovered.Load(),
		FramesDropped:    p.framesDropped.Load(),
		DataPacketsSent:  p.dataPktsSent.Load(),
		FECPacketsSent:   p.fecPktsSent.Load(),
		PacketsReceived:  p.pktsReceived.Load(),
		AudioPacketsSent: p.audioSent.Load(),
		AudioReceived:    p.audioReceived.Load(),
		InputPacketsSent: p.inputSent.Load(),
		InputReceived:    p.inputReceived.Load(),
		BytesSent:        p.bytesSent.Load(),
		BytesReceived:    p.bytesReceived.Load(),
	}
}

// FEC returns the peer's adaptive FEC controller (useful for tests & BWE hooks).
func (p *Peer) FEC() *AdaptiveFEC { return p.fec }

// SendVideoFrame shards data into equal-stride datagrams, attaches adaptive
// GF(2^8) Reed-Solomon parity shards, and transmits them immediately.
func (p *Peer) SendVideoFrame(codec CodecID, data []byte, keyFrame, hdr, chroma444 bool, encodeLatency time.Duration) error {
	if p.closed.Load() {
		return net.ErrClosed
	}
	if len(data) == 0 || len(data) > MaxFrameSize {
		return errors.New("faststream: invalid frame size")
	}

	stride := p.maxShard
	k := (len(data) + stride - 1) / stride
	if k > MaxDataShards {
		// Automatically widen shard stride for very large 4K IDRs so the whole
		// frame still fits inside one RS block (capped by 60 KiB UDP datagram).
		stride = (len(data) + MaxDataShards - 1) / MaxDataShards
		k = (len(data) + stride - 1) / stride
	}
	parityCount := p.fec.ParityForFrame(k, keyFrame)
	frameID := p.nextFrameID.Add(1)
	latUs := uint32(max(encodeLatency.Microseconds(), 0))

	p.sendMu.Lock()
	defer p.sendMu.Unlock()

	if cap(p.txBuf) < HeaderSize+stride+64 {
		p.txBuf = make([]byte, HeaderSize+stride+64)
	}

	dataSlices := make([][]byte, k)
	for i := 0; i < k; i++ {
		start := i * stride
		end := min(start+stride, len(data))
		dataSlices[i] = data[start:end]
		h := PacketHeader{
			Kind:            KindVideoData,
			SessionToken:    p.token,
			FrameID:         frameID,
			ShardIndex:      uint8(i),
			DataShards:      uint8(k),
			ParityShards:    uint8(parityCount),
			Codec:           codec,
			KeyFrame:        keyFrame,
			HDR:             hdr,
			Chroma444:       chroma444,
			PayloadLen:      uint16(len(dataSlices[i])),
			EncodeLatencyUs: latUs,
			FrameLen:        uint32(len(data)),
		}
		if err := p.writePacketLocked(h, dataSlices[i]); err != nil {
			return err
		}
		p.dataPktsSent.Add(1)
	}

	if parityCount > 0 {
		if len(p.parityPool) < parityCount {
			p.parityPool = make([][]byte, parityCount)
		}
		for r := 0; r < parityCount; r++ {
			if cap(p.parityPool[r]) < stride {
				p.parityPool[r] = make([]byte, stride)
			}
			p.parityPool[r] = p.parityPool[r][:stride]
		}
		if err := EncodeParity(dataSlices, p.parityPool[:parityCount], stride); err != nil {
			return err
		}
		for r := 0; r < parityCount; r++ {
			h := PacketHeader{
				Kind:            KindVideoParity,
				SessionToken:    p.token,
				FrameID:         frameID,
				ShardIndex:      uint8(k + r),
				DataShards:      uint8(k),
				ParityShards:    uint8(parityCount),
				Codec:           codec,
				KeyFrame:        keyFrame,
				HDR:             hdr,
				Chroma444:       chroma444,
				PayloadLen:      uint16(stride),
				EncodeLatencyUs: latUs,
				FrameLen:        uint32(len(data)),
			}
			if err := p.writePacketLocked(h, p.parityPool[r]); err != nil {
				return err
			}
			p.fecPktsSent.Add(1)
		}
	}

	p.framesSent.Add(1)
	return nil
}

// SendAudio sends one encoded Opus audio packet over the fast-path UDP socket.
func (p *Peer) SendAudio(opus []byte) error {
	if p.closed.Load() || len(opus) == 0 || len(opus) > 4096 {
		return nil
	}
	p.sendMu.Lock()
	defer p.sendMu.Unlock()
	if cap(p.txBuf) < HeaderSize+len(opus)+64 {
		p.txBuf = make([]byte, HeaderSize+len(opus)+64)
	}
	h := PacketHeader{
		Kind:         KindAudioOpus,
		SessionToken: p.token,
		PayloadLen:   uint16(len(opus)),
	}
	if err := p.writePacketLocked(h, opus); err != nil {
		return err
	}
	p.audioSent.Add(1)
	return nil
}

// SendInput sends a compact binary HID input frame directly over UDP.
func (p *Peer) SendInput(rawHID []byte) error {
	if p.closed.Load() || len(rawHID) == 0 || len(rawHID) > 2048 {
		return nil
	}
	p.sendMu.Lock()
	defer p.sendMu.Unlock()
	h := PacketHeader{
		Kind:         KindInputHID,
		SessionToken: p.token,
		PayloadLen:   uint16(len(rawHID)),
	}
	if err := p.writePacketLocked(h, rawHID); err != nil {
		return err
	}
	p.inputSent.Add(1)
	return nil
}

// SendFeedback transmits receiver loss & FEC recovery telemetry to steer AdaptiveFEC.
func (p *Peer) SendFeedback(fb FeedbackPayload) error {
	if p.closed.Load() {
		return nil
	}
	var body [FeedbackSize]byte
	MarshalFeedback(body[:], fb)
	p.sendMu.Lock()
	defer p.sendMu.Unlock()
	h := PacketHeader{
		Kind:         KindFeedback,
		SessionToken: p.token,
		PayloadLen:   FeedbackSize,
	}
	return p.writePacketLocked(h, body[:])
}

// SendHello sends an authenticated handshake datagram carrying this peer's
// SessionToken so a host UDP listener or Tailcat OnUDP handler binds the flow.
func (p *Peer) SendHello() error {
	if p.closed.Load() {
		return net.ErrClosed
	}
	p.sendMu.Lock()
	defer p.sendMu.Unlock()
	h := PacketHeader{
		Kind:         KindHello,
		SessionToken: p.token,
	}
	return p.writePacketLocked(h, nil)
}

// RequestKeyframe notifies the host to emit an immediate IDR frame.
func (p *Peer) RequestKeyframe() error {
	if p.closed.Load() {
		return nil
	}
	p.sendMu.Lock()
	defer p.sendMu.Unlock()
	h := PacketHeader{
		Kind:         KindKeyframeReq,
		SessionToken: p.token,
	}
	return p.writePacketLocked(h, nil)
}

func (p *Peer) writePacketLocked(h PacketHeader, payload []byte) error {
	if p.aead == nil {
		n := HeaderSize + len(payload)
		buf := p.txBuf[:n]
		MarshalHeader(buf[:HeaderSize], h)
		copy(buf[HeaderSize:], payload)
		written, err := p.conn.Write(buf)
		if err == nil {
			p.bytesSent.Add(uint64(written))
		}
		return err
	}
	// AEAD envelope: 12-byte AAD prefix || 12-byte nonce || Seal(header || payload, aad=prefix)
	nonceLen := p.aead.NonceSize()
	plainLen := HeaderSize + len(payload)
	need := AEADPrefixSize + nonceLen + plainLen + p.aead.Overhead()
	if cap(p.txBuf) < need {
		p.txBuf = make([]byte, need)
	}
	if cap(p.plainBuf) < plainLen {
		p.plainBuf = make([]byte, plainLen)
	}
	plain := p.plainBuf[:plainLen]
	MarshalHeader(plain[:HeaderSize], h)
	copy(plain[HeaderSize:], payload)

	prefix := p.txBuf[:AEADPrefixSize]
	prefix[0] = Magic0
	prefix[1] = Magic1
	prefix[2] = ProtocolVersion
	prefix[3] = aeadKindFlag
	binary.BigEndian.PutUint64(prefix[4:12], h.SessionToken)

	nonce := p.txBuf[AEADPrefixSize : AEADPrefixSize+nonceLen]
	clear(nonce)
	seq := p.sendNonceSeq.Add(1)
	binary.BigEndian.PutUint64(nonce[nonceLen-8:], seq)
	sealed := p.aead.Seal(p.txBuf[:AEADPrefixSize+nonceLen], nonce, plain, prefix)
	written, err := p.conn.Write(sealed)
	if err == nil {
		p.bytesSent.Add(uint64(written))
	}
	return err
}

func (p *Peer) readLoop() {
	defer close(p.doneCh)
	rxBuf := make([]byte, 65536)
	var plainBuf []byte
	for {
		n, err := p.conn.Read(rxBuf)
		if err != nil {
			return
		}
		p.bytesReceived.Add(uint64(n))
		raw := rxBuf[:n]
		if p.aead != nil {
			nonceLen := p.aead.NonceSize()
			if len(raw) <= AEADPrefixSize+nonceLen+p.aead.Overhead() {
				continue
			}
			prefix := raw[:AEADPrefixSize]
			if prefix[0] != Magic0 || prefix[1] != Magic1 || prefix[2] != ProtocolVersion || (prefix[3]&aeadKindFlag) == 0 {
				continue
			}
			nonce := raw[AEADPrefixSize : AEADPrefixSize+nonceLen]
			ct := raw[AEADPrefixSize+nonceLen:]
			plainBuf, err = p.aead.Open(plainBuf[:0], nonce, ct, prefix)
			if err != nil {
				continue
			}
			raw = plainBuf
		}
		h, err := UnmarshalHeader(raw)
		if err != nil {
			continue
		}
		if p.token != 0 && h.SessionToken != p.token {
			continue
		}
		body := raw[HeaderSize:]
		if int(h.PayloadLen) > len(body) {
			continue
		}
		body = body[:h.PayloadLen]
		p.pktsReceived.Add(1)

		switch h.Kind {
		case KindVideoData, KindVideoParity:
			p.handleVideoShard(h, body)
		case KindAudioOpus:
			p.audioReceived.Add(1)
			if p.onAudio != nil {
				cp := make([]byte, len(body))
				copy(cp, body)
				p.onAudio(cp)
			}
		case KindInputHID:
			p.inputReceived.Add(1)
			if p.onInput != nil {
				cp := make([]byte, len(body))
				copy(cp, body)
				p.onInput(cp)
			}
		case KindFeedback:
			if fb, fbErr := UnmarshalFeedback(body); fbErr == nil {
				p.fec.ObserveLoss(float64(fb.LossPermille) / 1000.0)
			}
		case KindKeyframeReq:
			if p.onKeyReq != nil {
				p.onKeyReq()
			}
		}
	}
}

func (p *Peer) handleVideoShard(h PacketHeader, payload []byte) {
	k := int(h.DataShards)
	par := int(h.ParityShards)
	total := k + par
	idx := int(h.ShardIndex)
	if k == 0 || total > MaxTotalShards || idx >= total {
		return
	}

	var completed *ReceivedVideoFrame
	var needKeyReq bool
	var sendFb *FeedbackPayload

	p.asmMu.Lock()
	if p.hasCompleted && int32(h.FrameID-p.lastCompleted) <= 0 {
		// Stale shard from an already completed or superseded frame.
		p.asmMu.Unlock()
		return
	}
	slotIdx := int(h.FrameID % assemblerWindow)
	slot := p.slots[slotIdx]
	if !slot.inUse || slot.frameID != h.FrameID {
		if slot.inUse && !slot.completed && int32(h.FrameID-slot.frameID) > 0 {
			// Previous frame in this ring slot never reached K shards.
			p.framesDropped.Add(1)
			if time.Since(p.lastKeyReqAt) >= 250*time.Millisecond {
				p.lastKeyReqAt = time.Now()
				needKeyReq = true
			}
		}
		slot.inUse = true
		slot.completed = false
		slot.frameID = h.FrameID
		slot.codec = h.Codec
		slot.keyFrame = h.KeyFrame
		slot.hdr = h.HDR
		slot.chroma444 = h.Chroma444
		slot.encodeLatencyUs = h.EncodeLatencyUs
		slot.k = k
		slot.p = par
		slot.stride = 0
		slot.frameLen = int(h.FrameLen)
		slot.received = 0
		slot.dataReceived = 0
		if len(slot.shards) < total {
			slot.shards = make([][]byte, total)
			slot.present = make([]bool, total)
		} else {
			clear(slot.present[:total])
		}
	}
	if slot.completed || slot.present[idx] {
		p.asmMu.Unlock()
		return
	}
	if slot.frameLen == 0 && h.FrameLen > 0 {
		slot.frameLen = int(h.FrameLen)
	}
	if idx < k-1 || idx >= k || k == 1 {
		if len(payload) > slot.stride {
			slot.stride = len(payload)
		}
	} else if slot.stride == 0 && slot.frameLen > 0 && k > 1 {
		// Derive stride if only the terminal shard arrived first.
		slot.stride = (slot.frameLen + k - 1) / k
	}
	if cap(slot.shards[idx]) < len(payload) {
		slot.shards[idx] = make([]byte, len(payload))
	}
	slot.shards[idx] = slot.shards[idx][:len(payload)]
	copy(slot.shards[idx], payload)
	slot.present[idx] = true
	slot.received++
	if idx < k {
		slot.dataReceived++
	}

	if slot.received >= k && slot.stride > 0 {
		stride := slot.stride
		recovered := false
		if slot.dataReceived < k {
			// Zero-pad any shorter terminal shard to stride before RS recovery.
			for i := 0; i < total; i++ {
				if slot.present[i] && len(slot.shards[i]) < stride {
					grown := make([]byte, stride)
					copy(grown, slot.shards[i])
					slot.shards[i] = grown
				}
			}
			if err := ReconstructData(slot.shards[:total], slot.present[:total], k, par, stride); err != nil {
				p.asmMu.Unlock()
				return
			}
			recovered = true
			p.framesRecovered.Add(1)
			p.fecRecSinceFb++
		}
		outLen := slot.frameLen
		maxLen := k * stride
		if outLen <= 0 || outLen > maxLen {
			outLen = maxLen
		}
		out := make([]byte, outLen)
		pos := 0
		for i := 0; i < k && pos < outLen; i++ {
			n := min(stride, outLen-pos)
			if n > len(slot.shards[i]) {
				n = len(slot.shards[i])
			}
			copy(out[pos:pos+n], slot.shards[i][:n])
			pos += n
		}

		slot.completed = true
		p.lastCompleted = h.FrameID
		p.hasCompleted = true
		p.framesReceived.Add(1)

		// Track loss ratio for periodic adaptive FEC feedback to the host.
		p.recvSinceFb += uint32(slot.dataReceived)
		p.expectedSinceFb += uint32(k)
		if p.expectedSinceFb >= 64 {
			lost := uint32(0)
			if p.expectedSinceFb > p.recvSinceFb {
				lost = p.expectedSinceFb - p.recvSinceFb
			}
			permille := uint16(min((lost*1000)/p.expectedSinceFb, 1000))
			fb := FeedbackPayload{
				LastFrameID:  h.FrameID,
				LossPermille: permille,
				FECRecovered: p.fecRecSinceFb,
			}
			sendFb = &fb
			p.recvSinceFb = 0
			p.expectedSinceFb = 0
			p.fecRecSinceFb = 0
		}

		completed = &ReceivedVideoFrame{
			FrameID:         h.FrameID,
			Codec:           slot.codec,
			KeyFrame:        slot.keyFrame,
			HDR:             slot.hdr,
			Chroma444:       slot.chroma444,
			Data:            out,
			EncodeLatencyUs: slot.encodeLatencyUs,
			RecoveredByFEC:  recovered,
			ReceivedAt:      time.Now(),
		}
	}
	p.asmMu.Unlock()

	if needKeyReq {
		_ = p.RequestKeyframe()
	}
	if sendFb != nil {
		_ = p.SendFeedback(*sendFb)
	}
	if completed != nil && p.onVideo != nil {
		p.onVideo(*completed)
	}
}
