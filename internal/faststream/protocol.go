package faststream

import (
	"encoding/binary"
	"errors"
	"io"
)

const (
	Magic0 = 'T'
	Magic1 = 'F'

	ProtocolVersion = 1

	HeaderSize = 28

	AEADPrefixSize = 12
	aeadKindFlag   = 0x80

	// Fits inside the 1280-byte RFC 8200 IPv6/WireGuard MTU after IPv6 (40B), UDP (8B), header (28B), and AEAD overhead to avoid fragmentation.
	DefaultMaxShardPayload = 1152

	MaxDataShards   = 200
	MaxParityShards = 55
	MaxTotalShards  = MaxDataShards + MaxParityShards

	MaxFrameSize = 8 * 1024 * 1024

	codecMask              = 0x07
	encodeLatencyUnitUs    = 100
	maxEncodeLatencyUnits  = 0xFFFF
	defaultFrameDurationUs = 16667

	tawfHeaderSize    = 16
	tawfCodecH264     = 1
	tawfCodecH265     = 2
	tawfCodecAV1      = 3
	tawfFlagKeyframe  = 1 << 0
	tawfFlagHDR       = 1 << 1
	tawfFlagChroma444 = 1 << 2
)

type PacketKind uint8

const (
	KindVideoData   PacketKind = 1
	KindVideoParity PacketKind = 2
	KindAudioOpus   PacketKind = 3
	KindInputHID    PacketKind = 4
	KindFeedback    PacketKind = 5
	KindKeyframeReq PacketKind = 6
	KindHello       PacketKind = 7
)

type CodecID uint8

const (
	CodecH264    CodecID = 1
	CodecH265    CodecID = 2
	CodecH265HDR CodecID = 3
	CodecAV1     CodecID = 4
)

const (
	FlagKeyframe  uint8 = 1 << 3
	FlagHDR       uint8 = 1 << 4
	FlagChroma444 uint8 = 1 << 5
)

func CodecIDFromString(codec string) CodecID {
	switch codec {
	case "h265_hdr", "hevc_hdr":
		return CodecH265HDR
	case "h265", "hevc":
		return CodecH265
	case "av1":
		return CodecAV1
	default:
		return CodecH264
	}
}

func (c CodecID) String() string {
	switch c {
	case CodecH265HDR:
		return "h265_hdr"
	case CodecH265:
		return "h265"
	case CodecAV1:
		return "av1"
	default:
		return "h264"
	}
}

func (c CodecID) TAWFCodecByte() byte {
	switch c {
	case CodecH265, CodecH265HDR:
		return tawfCodecH265
	case CodecAV1:
		return tawfCodecAV1
	default:
		return tawfCodecH264
	}
}

type PacketHeader struct {
	Kind            PacketKind
	SessionToken    uint64
	FrameID         uint32
	ShardIndex      uint8
	DataShards      uint8
	ParityShards    uint8
	Codec           CodecID
	KeyFrame        bool
	HDR             bool
	Chroma444       bool
	PayloadLen      uint16
	EncodeLatencyUs uint32
	FrameLen        uint32
}

func MarshalHeader(dst []byte, h PacketHeader) {
	dst[0] = Magic0
	dst[1] = Magic1
	dst[2] = ProtocolVersion
	dst[3] = byte(h.Kind)
	binary.BigEndian.PutUint64(dst[4:12], h.SessionToken)
	binary.BigEndian.PutUint32(dst[12:16], h.FrameID)
	dst[16] = h.ShardIndex
	dst[17] = h.DataShards
	dst[18] = h.ParityShards
	flags := uint8(h.Codec) & codecMask
	if h.KeyFrame {
		flags |= FlagKeyframe
	}
	if h.HDR || h.Codec == CodecH265HDR {
		flags |= FlagHDR
	}
	if h.Chroma444 {
		flags |= FlagChroma444
	}
	dst[19] = flags
	binary.BigEndian.PutUint16(dst[20:22], h.PayloadLen)
	units := h.EncodeLatencyUs / encodeLatencyUnitUs
	if h.EncodeLatencyUs > 0 && units == 0 {
		units = 1
	}
	if units > maxEncodeLatencyUnits {
		units = maxEncodeLatencyUnits
	}
	binary.BigEndian.PutUint16(dst[22:24], uint16(units))
	binary.BigEndian.PutUint32(dst[24:28], h.FrameLen)
}

func PeekSessionToken(raw []byte) (token uint64, encrypted bool, ok bool) {
	if len(raw) < AEADPrefixSize || raw[0] != Magic0 || raw[1] != Magic1 || raw[2] != ProtocolVersion {
		return 0, false, false
	}
	encrypted = (raw[3] & aeadKindFlag) != 0
	if !encrypted && len(raw) < HeaderSize {
		return 0, false, false
	}
	return binary.BigEndian.Uint64(raw[4:12]), encrypted, true
}

func UnmarshalHeader(src []byte) (PacketHeader, error) {
	if len(src) < HeaderSize {
		return PacketHeader{}, errors.New("faststream: truncated header")
	}
	if src[0] != Magic0 || src[1] != Magic1 {
		return PacketHeader{}, errors.New("faststream: bad magic")
	}
	if src[2] != ProtocolVersion {
		return PacketHeader{}, errors.New("faststream: unsupported version")
	}
	flags := src[19]
	return PacketHeader{
		Kind:            PacketKind(src[3]),
		SessionToken:    binary.BigEndian.Uint64(src[4:12]),
		FrameID:         binary.BigEndian.Uint32(src[12:16]),
		ShardIndex:      src[16],
		DataShards:      src[17],
		ParityShards:    src[18],
		Codec:           CodecID(flags & codecMask),
		KeyFrame:        (flags & FlagKeyframe) != 0,
		HDR:             (flags & FlagHDR) != 0,
		Chroma444:       (flags & FlagChroma444) != 0,
		PayloadLen:      binary.BigEndian.Uint16(src[20:22]),
		EncodeLatencyUs: uint32(binary.BigEndian.Uint16(src[22:24])) * encodeLatencyUnitUs,
		FrameLen:        binary.BigEndian.Uint32(src[24:28]),
	}, nil
}

type FeedbackPayload struct {
	LastFrameID   uint32
	LossPermille  uint16
	FECRecovered  uint16
	EchoTsUs      uint32
	BandwidthKbps uint32
}

const FeedbackSize = 16

func MarshalFeedback(dst []byte, f FeedbackPayload) {
	binary.BigEndian.PutUint32(dst[0:4], f.LastFrameID)
	binary.BigEndian.PutUint16(dst[4:6], f.LossPermille)
	binary.BigEndian.PutUint16(dst[6:8], f.FECRecovered)
	binary.BigEndian.PutUint32(dst[8:12], f.EchoTsUs)
	binary.BigEndian.PutUint32(dst[12:16], f.BandwidthKbps)
}

func UnmarshalFeedback(src []byte) (FeedbackPayload, error) {
	if len(src) < FeedbackSize {
		return FeedbackPayload{}, errors.New("faststream: truncated feedback")
	}
	return FeedbackPayload{
		LastFrameID:   binary.BigEndian.Uint32(src[0:4]),
		LossPermille:  binary.BigEndian.Uint16(src[4:6]),
		FECRecovered:  binary.BigEndian.Uint16(src[6:8]),
		EchoTsUs:      binary.BigEndian.Uint32(src[8:12]),
		BandwidthKbps: binary.BigEndian.Uint32(src[12:16]),
	}, nil
}

func WriteTAWFFrame(w io.Writer, codec CodecID, keyFrame, hdr, chroma444 bool, durUs, encodeLatUs uint32, data []byte) error {
	if len(data) == 0 || len(data) > MaxFrameSize {
		return errors.New("faststream: invalid TAWF frame length")
	}
	var h [tawfHeaderSize]byte
	h[0], h[1], h[2], h[3] = 'T', 'A', 'W', 'F'
	h[4] = codec.TAWFCodecByte()
	var flags byte
	if keyFrame {
		flags |= tawfFlagKeyframe
	}
	if hdr || codec == CodecH265HDR {
		flags |= tawfFlagHDR
	}
	if chroma444 {
		flags |= tawfFlagChroma444
	}
	h[5] = flags
	units := encodeLatUs / encodeLatencyUnitUs
	if encodeLatUs > 0 && units == 0 {
		units = 1
	}
	if units > maxEncodeLatencyUnits {
		units = maxEncodeLatencyUnits
	}
	binary.BigEndian.PutUint16(h[6:8], uint16(units))
	if durUs == 0 {
		durUs = defaultFrameDurationUs
	}
	binary.BigEndian.PutUint32(h[8:12], durUs)
	binary.BigEndian.PutUint32(h[12:16], uint32(len(data)))
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	_, err := w.Write(data)
	return err
}
