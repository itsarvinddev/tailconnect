package capture

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"
)

func TestWindowsNativeOpusArgs(t *testing.T) {
	for _, test := range []struct {
		name string
		cfg  AudioCaptureConfig
		pid  int
	}{
		{"full", AudioCaptureConfig{}, 0},
		{"self", AudioCaptureConfig{ExcludeSelfAudio: true, ExcludeProcessIDs: []int{os.Getpid()}}, os.Getpid()},
		{"other", AudioCaptureConfig{ExcludeProcessIDs: []int{1234, 1234, -1}}, 1234},
	} {
		t.Run(test.name, func(t *testing.T) {
			args, ok := windowsNativeOpusArgs(test.cfg)
			want := []string{"--audio-opus", strconv.Itoa(test.pid), strconv.Itoa(audioBitrateKbps)}
			if !ok || !slices.Equal(args, want) {
				t.Fatalf("args %v, want %v", args, want)
			}
		})
	}
	for _, cfg := range []AudioCaptureConfig{
		{ExcludeProcessIDs: []int{11, 22}},
		{ExcludeSelfAudio: true, ExcludeProcessIDs: []int{11}},
		{ExcludeProcessIDs: []int{1 << 33}},
	} {
		if args, ok := windowsNativeOpusArgs(cfg); ok {
			t.Fatalf("must not drop or truncate exclusions %v: %v", cfg.ExcludeProcessIDs, args)
		}
	}
	for backend, want := range map[string]bool{
		winNativeOpusBackend: true, winLoopbackBackend: true, "dshow-ffmpeg-opus": false,
	} {
		if isWindowsProcessLoopback(backend) != want {
			t.Fatalf("%s process loopback = %v", backend, !want)
		}
	}
}

// oggCRC is the Ogg page checksum: CRC-32 polynomial 0x04c11db7, unreflected.
func oggCRC(data []byte) uint32 {
	var crc uint32
	for _, b := range data {
		crc ^= uint32(b) << 24
		for range 8 {
			if crc&0x80000000 != 0 {
				crc = crc<<1 ^ 0x04c11db7
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

// checkNativeOpusStream validates what the helper's --self-test-opus and
// --audio-opus write: OpusHead and OpusTags pages, then one 20 ms packet per
// page with valid checksums and granules advancing by 960 samples.
// It returns the number of audio packets.
func checkNativeOpusStream(data []byte) (int, error) {
	audio := 0
	for page, rest := 0, data; len(rest) > 0; page++ {
		if len(rest) < 27 || string(rest[:4]) != "OggS" {
			return 0, fmt.Errorf("page %d: no Ogg header", page)
		}
		segments := int(rest[26])
		if len(rest) < 27+segments {
			return 0, fmt.Errorf("page %d: truncated lacing", page)
		}
		size := 27 + segments
		for _, n := range rest[27 : 27+segments] {
			size += int(n)
		}
		if len(rest) < size {
			return 0, fmt.Errorf("page %d: truncated body", page)
		}
		raw := slices.Clone(rest[:size])
		want := binary.LittleEndian.Uint32(raw[22:26])
		clear(raw[22:26])
		if got := oggCRC(raw); got != want {
			return 0, fmt.Errorf("page %d: CRC %08x, want %08x", page, got, want)
		}
		if seq := binary.LittleEndian.Uint32(raw[18:22]); seq != uint32(page) {
			return 0, fmt.Errorf("page %d: sequence %d", page, seq)
		}
		wantFlags := byte(0)
		if page == 0 {
			wantFlags = 0x02 // beginning of stream
		}
		if raw[5] != wantFlags {
			return 0, fmt.Errorf("page %d: flags %#x", page, raw[5])
		}
		granule := binary.LittleEndian.Uint64(raw[6:14])
		if page >= 2 {
			audio++
			if granule != uint64(audio)*960 {
				return 0, fmt.Errorf("page %d: granule %d, want %d", page, granule, audio*960)
			}
		} else if granule != 0 {
			return 0, fmt.Errorf("header page %d: granule %d", page, granule)
		}
		rest = rest[size:]
	}

	reader, err := NewOggReader(bytes.NewReader(data))
	if err != nil {
		return 0, err
	}
	head, err := reader.NextPacket()
	if err != nil || len(head) != 19 || !bytes.HasPrefix(head, []byte("OpusHead")) || head[8] != 1 || head[9] != 2 ||
		binary.LittleEndian.Uint32(head[12:16]) != 48000 {
		return 0, fmt.Errorf("invalid OpusHead %x (%v)", head, err)
	}
	if tags, err := reader.NextPacket(); err != nil || !bytes.HasPrefix(tags, []byte("OpusTags")) {
		return 0, fmt.Errorf("invalid OpusTags (%v)", err)
	}
	for i := range audio {
		pkt, err := reader.NextPacket()
		if err != nil {
			return 0, fmt.Errorf("packet %d: %w", i, err)
		}
		if IsOpusHeaderPacket(pkt) || OpusPacketDuration(pkt) != 20*time.Millisecond {
			return 0, fmt.Errorf("packet %d lasts %s", i, OpusPacketDuration(pkt))
		}
	}
	return audio, nil
}

// oggTestPage writes one page the way the helper does.
func oggTestPage(seq uint32, flags byte, granule uint64, packet []byte) []byte {
	page := []byte("OggS\x00")
	page = append(page, flags)
	page = binary.LittleEndian.AppendUint64(page, granule)
	page = binary.LittleEndian.AppendUint32(page, 0x5eed)
	page = binary.LittleEndian.AppendUint32(page, seq)
	page = append(page, 0, 0, 0, 0)
	lacing := len(packet)/255 + 1
	page = append(page, byte(lacing))
	for i := range lacing {
		if i+1 < lacing {
			page = append(page, 255)
		} else {
			page = append(page, byte(len(packet)%255))
		}
	}
	page = append(page, packet...)
	binary.LittleEndian.PutUint32(page[22:], oggCRC(page))
	return page
}

func TestCheckNativeOpusStream(t *testing.T) {
	head := []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")
	stream := slices.Concat(oggTestPage(0, 0x02, 0, head), oggTestPage(1, 0, 0, []byte("OpusTags\x00\x00\x00\x00\x00\x00\x00\x00")))
	for i := range 50 {
		// TOC 0xfc: CELT fullband 20 ms, one frame. 255 bytes needs a zero lace.
		packet := append([]byte{0xfc}, bytes.Repeat([]byte{byte(i)}, 254)...)
		stream = append(stream, oggTestPage(uint32(i+2), 0, uint64(i+1)*960, packet)...)
	}
	if n, err := checkNativeOpusStream(stream); err != nil || n != 50 {
		t.Fatalf("valid stream: %d packets, %v", n, err)
	}
	corrupt := slices.Clone(stream)
	corrupt[len(corrupt)-1] ^= 1
	if _, err := checkNativeOpusStream(corrupt); err == nil {
		t.Fatal("accepted a page with a bad checksum")
	}
}
