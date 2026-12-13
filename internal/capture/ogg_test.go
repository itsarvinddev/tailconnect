package capture

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"
	"time"
)

// buildPage encodes one Ogg page carrying the given segments.
func buildPage(serial uint32, headerType byte, segments [][]byte) []byte {
	var segTable []byte
	var payload []byte
	for _, seg := range segments {
		remaining := seg
		for {
			chunk := len(remaining)
			if chunk > 255 {
				chunk = 255
			}
			segTable = append(segTable, byte(chunk))
			payload = append(payload, remaining[:chunk]...)
			remaining = remaining[chunk:]
			if chunk < 255 {
				break
			}
		}
	}

	var buf bytes.Buffer
	buf.WriteString(oggMagic)
	buf.WriteByte(0) // version
	buf.WriteByte(headerType)
	_ = binary.Write(&buf, binary.LittleEndian, uint64(0)) // granule position
	_ = binary.Write(&buf, binary.LittleEndian, serial)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0)) // page sequence
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0)) // checksum (not verified)
	buf.WriteByte(byte(len(segTable)))
	buf.Write(segTable)
	buf.Write(payload)
	return buf.Bytes()
}

func TestOggReaderReadsSimplePackets(t *testing.T) {
	stream := bytes.NewReader(buildPage(42, 0x02, [][]byte{
		[]byte("OpusHead-opus-setup"),
		[]byte("audio-one"),
		[]byte("audio-two"),
	}))

	reader, err := NewOggReader(stream)
	if err != nil {
		t.Fatalf("NewOggReader: %v", err)
	}
	if reader.Serial() != 42 {
		t.Fatalf("Serial() = %d, want 42", reader.Serial())
	}

	for _, want := range []string{"OpusHead-opus-setup", "audio-one", "audio-two"} {
		pkt, err := reader.NextPacket()
		if err != nil {
			t.Fatalf("NextPacket: %v", err)
		}
		if string(pkt) != want {
			t.Fatalf("packet = %q, want %q", pkt, want)
		}
	}

	if _, err := reader.NextPacket(); err == nil {
		t.Fatal("expected EOF after the last packet")
	}
}

// buildRawPage encodes a page with an explicit segment table, so a test can
// split one packet across two pages.
func buildRawPage(serial uint32, headerType byte, segTable []byte, payload []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString(oggMagic)
	buf.WriteByte(0)
	buf.WriteByte(headerType)
	_ = binary.Write(&buf, binary.LittleEndian, uint64(0))
	_ = binary.Write(&buf, binary.LittleEndian, serial)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
	buf.WriteByte(byte(len(segTable)))
	buf.Write(segTable)
	buf.Write(payload)
	return buf.Bytes()
}

func TestOggReaderJoinsPacketsAcrossPages(t *testing.T) {
	// A 300-byte packet spans two pages: 255 bytes here (a full 255 segment
	// means "continues"), the remaining 45 on the next page.
	big := bytes.Repeat([]byte{0xAB}, 300)

	first := append(
		buildPage(7, 0x02, [][]byte{[]byte("OpusHead")}),
		buildRawPage(7, 0x00, []byte{255}, big[:255])...,
	)
	second := buildRawPage(7, oggFlagContinued, []byte{45, 4}, append(append([]byte{}, big[255:]...), []byte("tail")...))

	reader, err := NewOggReader(bytes.NewReader(append(first, second...)))
	if err != nil {
		t.Fatalf("NewOggReader: %v", err)
	}

	head, err := reader.NextPacket()
	if err != nil || string(head) != "OpusHead" {
		t.Fatalf("head packet = %q (%v)", head, err)
	}

	joined, err := reader.NextPacket()
	if err != nil {
		t.Fatalf("NextPacket: %v", err)
	}
	if len(joined) != 300 || !bytes.Equal(joined, big) {
		t.Fatalf("joined packet = %d bytes, want the original 300", len(joined))
	}

	tail, err := reader.NextPacket()
	if err != nil || string(tail) != "tail" {
		t.Fatalf("tail packet = %q (%v)", tail, err)
	}
}

func TestOggReaderRejectsNonOggStream(t *testing.T) {
	if _, err := NewOggReader(bytes.NewReader([]byte("not an ogg stream at all"))); err == nil {
		t.Fatal("expected an error for a non-Ogg stream")
	}
}

func TestOggReaderReportsTruncatedPage(t *testing.T) {
	page := buildPage(1, 0x02, [][]byte{[]byte("audio")})
	for _, length := range []int{1, oggHeaderLen, oggHeaderLen + 1, len(page) - 1} {
		if _, err := NewOggReader(bytes.NewReader(page[:length])); err != io.ErrUnexpectedEOF {
			t.Errorf("truncated after %d bytes: got %v, want unexpected EOF", length, err)
		}
	}
}

func TestIsOpusHeaderPacket(t *testing.T) {
	if !IsOpusHeaderPacket([]byte("OpusHead\x01\x02")) || !IsOpusHeaderPacket([]byte("OpusTagsxyz")) {
		t.Fatal("header packets must be detected")
	}
	if IsOpusHeaderPacket([]byte{0xFC, 0xFF, 0xFE}) {
		t.Fatal("audio packets must not be treated as headers")
	}
}

func TestOpusPacketDuration(t *testing.T) {
	cases := []struct {
		name string
		pkt  []byte
		want time.Duration
	}{
		// config 31 (CELT FB 20 ms), 1 frame
		{"celt 20ms", []byte{byte(31<<3) | 0x00, 0x00}, 20 * time.Millisecond},
		// config 15 (hybrid 20 ms), 2 frames
		{"hybrid 20ms x2", []byte{byte(15<<3) | 0x01, 0x00}, 40 * time.Millisecond},
		// config 0 (SILK NB 10 ms), 1 frame
		{"silk 10ms", []byte{byte(0<<3) | 0x00, 0x00}, 10 * time.Millisecond},
		// config 3 (SILK NB 60 ms), 1 frame
		{"silk 60ms", []byte{byte(3<<3) | 0x00, 0x00}, 60 * time.Millisecond},
		// config 16 (CELT NB 2.5 ms), 1 frame
		{"celt 2.5ms", []byte{byte(16<<3) | 0x00, 0x00}, 2500 * time.Microsecond},
		// code 3 with an explicit frame count of 4
		{"explicit frame count", []byte{byte(31<<3) | 0x03, 0x04}, 80 * time.Millisecond},
		{"empty", nil, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := OpusPacketDuration(tc.pkt); got != tc.want {
				t.Fatalf("OpusPacketDuration = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOggPacketOwnershipAndBounds(t *testing.T) {
	first := buildPage(0, 2, [][]byte{[]byte("one"), []byte("two")})
	next := buildPage(0, 0, [][]byte{[]byte("three")})
	r, err := NewOggReader(bytes.NewReader(append(first, next...)))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := r.NextPacket()
	b, _ := r.NextPacket()
	c, _ := r.NextPacket()
	if string(a) != "one" || string(b) != "two" || string(c) != "three" || cap(a) != len(a) {
		t.Fatalf("page reuse or aliasing: %q %q %q (cap %d)", a, b, c, cap(a))
	}
	partial := buildRawPage(0, 0, []byte{255}, make([]byte, 255))
	for _, tc := range []struct {
		name string
		tail []byte
	}{
		{"truncated", nil},
		{"missing continuation flag", next},
		{"serial change", buildRawPage(1, oggFlagContinued, []byte{1}, []byte{42})},
		{"unbounded", bytes.Repeat(buildRawPage(0, oggFlagContinued, bytes.Repeat([]byte{255}, 255), make([]byte, 255*255)), maxOggPacketBytes/(255*255)+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := NewOggReader(io.MultiReader(bytes.NewReader(partial), bytes.NewReader(tc.tail)))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.NextPacket(); err == nil || err == io.EOF {
				t.Fatalf("expected malformed packet error, got %v", err)
			}
		})
	}
}
