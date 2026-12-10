package capture

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

func buildSyntheticH264Stream(idrBytes int, pFrames int, pBytes int) []byte {
	var buf bytes.Buffer
	// SPS + PPS
	buf.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0xe0, 0x1f, 0x8d})
	buf.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x68, 0xce, 0x3c, 0x80})
	// Large IDR keyframe (non-zero payload to avoid accidental start-code collisions)
	buf.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x88})
	payload := bytes.Repeat([]byte{0xAA, 0x55, 0x33, 0x77}, idrBytes/4)
	buf.Write(payload)

	// Subsequent P-frames
	pPayload := bytes.Repeat([]byte{0xCC, 0x11, 0x22, 0x44}, pBytes/4)
	for i := 0; i < pFrames; i++ {
		buf.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x41, 0x9A})
		buf.Write(pPayload)
	}
	return buf.Bytes()
}

func BenchmarkFindAnnexBStartCode_512KB(b *testing.B) {
	data := bytes.Repeat([]byte{0xAA, 0x55, 0x00, 0x77}, (512*1024)/4)
	copy(data[len(data)-4:], []byte{0x00, 0x00, 0x00, 0x01})
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		idx, sc := findAnnexBStartCode(data)
		if idx < 0 || sc != 4 {
			b.Fatalf("unexpected start code result: idx=%d sc=%d", idx, sc)
		}
	}
}

func BenchmarkH264Reader_4KKeyframeAndPFrames(b *testing.B) {
	stream := buildSyntheticH264Stream(512*1024, 5, 16*1024)
	b.SetBytes(int64(len(stream)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r := NewH264Reader(bytes.NewReader(stream))
		frames := 0
		for {
			_, err := r.NextFrame("display-0", time.Second/60)
			if err != nil {
				break
			}
			frames++
		}
		if frames != 6 {
			b.Fatalf("expected 6 frames, got %d", frames)
		}
	}
}

func buildSyntheticOggOpusPages(pages int, pktsPerPage int, pktLen int) []byte {
	var buf bytes.Buffer
	pktPayload := bytes.Repeat([]byte{0x78}, pktLen) // 20ms Opus TOC
	for p := 0; p < pages; p++ {
		var hdr [27]byte
		copy(hdr[0:4], "OggS")
		hdr[4] = 0
		hdr[5] = 0
		binary.LittleEndian.PutUint32(hdr[14:18], 42)
		binary.LittleEndian.PutUint32(hdr[18:22], uint32(p))
		hdr[26] = byte(pktsPerPage)
		buf.Write(hdr[:])
		for k := 0; k < pktsPerPage; k++ {
			buf.WriteByte(byte(pktLen))
		}
		for k := 0; k < pktsPerPage; k++ {
			buf.Write(pktPayload)
		}
	}
	return buf.Bytes()
}

func BenchmarkOggReader_OpusStream(b *testing.B) {
	stream := buildSyntheticOggOpusPages(25, 4, 80) // 100 Opus packets (2 seconds of 48kHz audio)
	b.SetBytes(int64(len(stream)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r, err := NewOggReader(bytes.NewReader(stream))
		if err != nil {
			b.Fatal(err)
		}
		count := 0
		for {
			_, err := r.NextPacket()
			if err != nil {
				break
			}
			count++
		}
		if count != 100 {
			b.Fatalf("expected 100 packets, got %d", count)
		}
	}
}
