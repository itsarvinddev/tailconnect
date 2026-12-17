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

type Stats struct {
	FramesSent       uint64
	FramesReceived   uint64
	FramesRecovered  uint64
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

type Config struct {
	SessionToken      uint64
	AEADKey           []byte
	MaxShardPayload   int
	MinParity         int
	OnVideoFrame      func(ReceivedVideoFrame)
	OnAudioFrame      func(data []byte)
	OnInputFrame      func(data []byte)
	OnKeyframeRequest func()
}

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

const (
	assemblerWindow        = 16
	txBufHeadroom          = 64
	rxDatagramBufSize      = 65536
	maxAudioPacketSize     = 4096
	maxInputPacketSize     = 2048
	keyframeReqMinInterval = 250 * time.Millisecond
	feedbackShardThreshold = 64
	lossPermilleScale      = 1000
)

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
		txBuf:    make([]byte, HeaderSize+maxShard+txBufHeadroom),
		doneCh:   make(chan struct{}),
	}
	for i := range p.slots {
		p.slots[i] = &frameSlot{}
	}
	go p.readLoop()
	return p, nil
}

func (p *Peer) Done() <-chan struct{} { return p.doneCh }

func (p *Peer) Close() error {
	if !p.closed.CompareAndSwap(false, true) {
		return nil
	}
	err := p.conn.Close()
	<-p.doneCh
	return err
}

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

func (p *Peer) FEC() *AdaptiveFEC { return p.fec }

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
		stride = (len(data) + MaxDataShards - 1) / MaxDataShards
		k = (len(data) + stride - 1) / stride
	}
	parityCount := p.fec.ParityForFrame(k, keyFrame)
	frameID := p.nextFrameID.Add(1)
	latUs := uint32(max(encodeLatency.Microseconds(), 0))

	p.sendMu.Lock()
	defer p.sendMu.Unlock()

	if cap(p.txBuf) < HeaderSize+stride+txBufHeadroom {
		p.txBuf = make([]byte, HeaderSize+stride+txBufHeadroom)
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

func (p *Peer) SendAudio(opus []byte) error {
	if p.closed.Load() || len(opus) == 0 || len(opus) > maxAudioPacketSize {
		return nil
	}
	p.sendMu.Lock()
	defer p.sendMu.Unlock()
	if cap(p.txBuf) < HeaderSize+len(opus)+txBufHeadroom {
		p.txBuf = make([]byte, HeaderSize+len(opus)+txBufHeadroom)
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

func (p *Peer) SendInput(rawHID []byte) error {
	if p.closed.Load() || len(rawHID) == 0 || len(rawHID) > maxInputPacketSize {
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
	rxBuf := make([]byte, rxDatagramBufSize)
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
				p.fec.ObserveLoss(float64(fb.LossPermille) / lossPermilleScale)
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
		p.asmMu.Unlock()
		return
	}
	slotIdx := int(h.FrameID % assemblerWindow)
	slot := p.slots[slotIdx]
	if !slot.inUse || slot.frameID != h.FrameID {
		if slot.inUse && !slot.completed && int32(h.FrameID-slot.frameID) > 0 {
			p.framesDropped.Add(1)
			if time.Since(p.lastKeyReqAt) >= keyframeReqMinInterval {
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
			padPresentShardsToStride(slot, total, stride)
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

		p.recvSinceFb += uint32(slot.dataReceived)
		p.expectedSinceFb += uint32(k)
		if p.expectedSinceFb >= feedbackShardThreshold {
			lost := uint32(0)
			if p.expectedSinceFb > p.recvSinceFb {
				lost = p.expectedSinceFb - p.recvSinceFb
			}
			permille := uint16(min((lost*lossPermilleScale)/p.expectedSinceFb, lossPermilleScale))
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

func padPresentShardsToStride(slot *frameSlot, total, stride int) {
	for i := 0; i < total; i++ {
		if slot.present[i] && len(slot.shards[i]) < stride {
			grown := make([]byte, stride)
			copy(grown, slot.shards[i])
			slot.shards[i] = grown
		}
	}
}
