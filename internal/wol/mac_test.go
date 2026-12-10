package wol

import (
	"bytes"
	"errors"
	"net"
	"testing"
)

func TestParseMACAcceptsCanonicalForm(t *testing.T) {
	mac, err := ParseMAC("aa:bb:cc:dd:ee:ff")
	if err != nil {
		t.Fatalf("ParseMAC: %v", err)
	}
	want := net.HardwareAddr{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}
	if !bytes.Equal(mac, want) {
		t.Fatalf("ParseMAC = %v, want %v", mac, want)
	}

	// Hex case must not matter; the bytes are what the NIC sees.
	upper, err := ParseMAC("AA:BB:CC:DD:EE:FF")
	if err != nil {
		t.Fatalf("ParseMAC(upper): %v", err)
	}
	if !bytes.Equal(upper, want) {
		t.Fatalf("ParseMAC(upper) = %v, want %v", upper, want)
	}
}

func TestParseMACRejectsBadInput(t *testing.T) {
	cases := []struct {
		name  string
		input string
	}{
		{"empty", ""},
		{"too short", "aa:bb:cc:dd:ee"},
		{"too long", "aa:bb:cc:dd:ee:ff:00"},
		{"dash separators", "aa-bb-cc-dd-ee-ff"},
		{"no separators", "aabbccddeeff"},
		{"cisco dotted quad", "aabb.ccdd.eeff"},
		{"non hex", "zz:bb:cc:dd:ee:ff"},
		{"non hex in low nibble", "a!:bb:cc:dd:ee:ff"},
		{"all zero", "00:00:00:00:00:00"},
		{"all ones", "ff:ff:ff:ff:ff:ff"},
		{"padded with space", " aa:bb:cc:dd:ee:ff"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mac, err := ParseMAC(tc.input)
			if err == nil {
				t.Fatalf("ParseMAC(%q) = %v, want an error", tc.input, mac)
			}
			if !errors.Is(err, ErrInvalidMAC) {
				t.Fatalf("ParseMAC(%q) error %v does not wrap ErrInvalidMAC", tc.input, err)
			}
			if mac != nil {
				t.Fatalf("ParseMAC(%q) returned %v alongside an error", tc.input, mac)
			}
		})
	}
}

func TestMagicPacketLayout(t *testing.T) {
	mac, err := ParseMAC("01:23:45:67:89:ab")
	if err != nil {
		t.Fatalf("ParseMAC: %v", err)
	}

	packet := MagicPacket(mac)
	if len(packet) != 102 {
		t.Fatalf("MagicPacket length = %d, want 102", len(packet))
	}

	for i := 0; i < 6; i++ {
		if packet[i] != 0xFF {
			t.Fatalf("sync byte %d = %#x, want 0xff", i, packet[i])
		}
	}
	for rep := 0; rep < 16; rep++ {
		offset := 6 + rep*6
		if !bytes.Equal(packet[offset:offset+6], mac) {
			t.Fatalf("repetition %d = %v, want %v", rep, packet[offset:offset+6], mac)
		}
	}
}

func TestMagicPacketRejectsWrongWidthMAC(t *testing.T) {
	if packet := MagicPacket(net.HardwareAddr{0xaa, 0xbb}); packet != nil {
		t.Fatalf("MagicPacket(short) = %v, want nil", packet)
	}
	if packet := MagicPacket(nil); packet != nil {
		t.Fatalf("MagicPacket(nil) = %v, want nil", packet)
	}
}
