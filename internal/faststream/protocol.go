// Package faststream implements TailConnect's desktop-to-desktop direct UDP
// media fast-path with GF(2^8) Reed-Solomon adaptive FEC, zero-jitter frame
// assembly, and optional ChaCha20-Poly1305 encryption.
//
// Over Tailnet (tsnet) and Tailcat (tailcat.Server.OnUDP / Client.DialUDPPort),
// packets travel directly as WireGuard UDP datagrams with zero double encryption
// and zero TCP head-of-line blocking. Over plain LAN/WAN UDP, AEAD encryption
// is enabled transparently using a per-session 256-bit key negotiated over the
// authenticated signaling channel.
package faststream

import (
	"encoding/binary"
	"errors"
	"io"
)

const (
	// Magic0 and Magic1 identify a TailConnect FastStream UDP datagram ("TF").
	Magic0 = 0x54
	Magic1 = 0x46

	// ProtocolVersion is the current FastStream wire version.
	ProtocolVersion = 1

	// HeaderSize is the compact 28-byte binary header for each datagram.
	// Layout:
	//   [0..1]   Magic "TF"
	//   [2]      Version (1)
	//   [3]      PacketKind (bit 7 = 1 indicates an AEAD routing prefix)
	//   [4..11]  SessionToken (uint64 BE)
	//   [12..15] FrameID (uint32 BE)
	//   [16]     ShardIndex (uint8)
	//   [17]     DataShards (uint8)
	//   [18]     ParityShards (uint8)
	//   [19]     CodecFlags (bits 0..2: codec, bit 3: keyframe, bit 4: hdr, bit 5: chroma444)
	//   [20..21] PayloadLen (uint16 BE) — byte length of this datagram's shard payload
	//   [22..23] EncodeLatency100us (uint16 BE) — host capture->encode time in 100us units
	//   [24..27] FrameLen (uint32 BE) — exact original frame byte length for bit-exact RS recovery
	HeaderSize = 28

	// AEADPrefixSize is the 12-byte cleartext authenticated routing prefix
	// prepended to AEAD-encrypted datagrams (`"TF"`, version, 0x80, SessionToken)
	// and bound as ChaCha20-Poly1305 AAD so a shared UDP listener can demux
	// sessions in O(1) without decrypting unauthenticated packets.
	AEADPrefixSize = 12
	aeadKindFlag   = 0x80

	// DefaultMaxShardPayload fits cleanly inside Tailscale/WireGuard's 1280-byte
	// virtual MTU on both IPv4 and IPv6 (IPv6 40 + UDP 8 + FastStream 28 +
	// optional AEAD tag 16 + 1152 payload = 1244 <= 1280 bytes, zero IP
	// fragmentation across WireGuard, Tailcat netstack, and internet paths).
	DefaultMaxShardPayload = 1152

	// MaxDataShards bounds shards per FEC block so uint8 indices stay compact.
	// Frames larger than 200 * 1280 (~256 KiB) are split across sequential
	// sub-blocks or use larger shard sizes on LAN jumbo frames.
	MaxDataShards   = 200
	MaxParityShards = 55
	MaxTotalShards  = MaxDataShards + MaxParityShards

	// MaxFrameSize caps reassembled frame payload to guard memory.
	MaxFrameSize = 8 * 1024 * 1024
)

// PacketKind identifies the datagram payload type.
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

// CodecID encodes the active video codec in bits 0..2 of CodecFlags.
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

// CodecIDFromString normalizes a TailConnect codec string to CodecID.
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

// String converts a CodecID back to TailConnect's canonical codec string.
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

// TAWFCodecByte maps CodecID to the 16-byte TAWF viewer protocol codec byte.
func (c CodecID) TAWFCodecByte() byte {
	switch c {
	case CodecH265, CodecH265HDR:
		return 2
	case CodecAV1:
		return 3
	default:
		return 1
	}
}

// PacketHeader is the decoded 24-byte FastStream datagram header.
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

// MarshalHeader writes h into dst (must be at least HeaderSize bytes).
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
	flags := uint8(h.Codec) & 0x07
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
	units := h.EncodeLatencyUs / 100
	if h.EncodeLatencyUs > 0 && units == 0 {
		units = 1
	}
	if units > 0xFFFF {
		units = 0xFFFF
	}
	binary.BigEndian.PutUint16(dst[22:24], uint16(units))
	binary.BigEndian.PutUint32(dst[24:28], h.FrameLen)
}

// PeekSessionToken extracts the 64-bit SessionToken from either a plaintext
// WireGuard FastStream datagram or an AEAD-encrypted datagram's AAD prefix.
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

// UnmarshalHeader decodes a 28-byte FastStream header from src.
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
		Codec:           CodecID(flags & 0x07),
		KeyFrame:        (flags & FlagKeyframe) != 0,
		HDR:             (flags & FlagHDR) != 0,
		Chroma444:       (flags & FlagChroma444) != 0,
		PayloadLen:      binary.BigEndian.Uint16(src[20:22]),
		EncodeLatencyUs: uint32(binary.BigEndian.Uint16(src[22:24])) * 100,
		FrameLen:        binary.BigEndian.Uint32(src[24:28]),
	}, nil
}

// FeedbackPayload is carried in KindFeedback datagrams from viewer to host.
// Layout (16 bytes):
//
//	[0..3]   LastCompletedFrameID (uint32 BE)
//	[4..5]   LossPermille (uint16 BE, 0..1000)
//	[6..7]   FECRecoveredCount (uint16 BE, since last feedback)
//	[8..11]  EchoTimestampUs (uint32 BE, for RTT estimation)
//	[12..15] EstimatedBandwidthKbps (uint32 BE)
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

// WriteTAWFFrame emits a completed FastStream video frame directly in the
// 16-byte TAWF format consumed by TailConnect's native macOS/Windows/Linux
// zero-copy GPU viewers.
func WriteTAWFFrame(w io.Writer, codec CodecID, keyFrame, hdr, chroma444 bool, durUs, encodeLatUs uint32, data []byte) error {
	if len(data) == 0 || len(data) > MaxFrameSize {
		return errors.New("faststream: invalid TAWF frame length")
	}
	var h [16]byte
	h[0], h[1], h[2], h[3] = 'T', 'A', 'W', 'F'
	h[4] = codec.TAWFCodecByte()
	var flags byte
	if keyFrame {
		flags |= 1 << 0
	}
	if hdr || codec == CodecH265HDR {
		flags |= 1 << 1
	}
	if chroma444 {
		flags |= 1 << 2
	}
	h[5] = flags
	units := encodeLatUs / 100
	if encodeLatUs > 0 && units == 0 {
		units = 1
	}
	if units > 0xFFFF {
		units = 0xFFFF
	}
	binary.BigEndian.PutUint16(h[6:8], uint16(units))
	if durUs == 0 {
		durUs = 16667
	}
	binary.BigEndian.PutUint32(h[8:12], durUs)
	binary.BigEndian.PutUint32(h[12:16], uint32(len(data)))
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	_, err := w.Write(data)
	return err
}
