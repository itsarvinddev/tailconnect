package wol

import (
	"fmt"
	"net"
	"strings"
)

// macLen is the fixed width of an IEEE 802 hardware address.
const macLen = 6

// macTextLen is the length of the only accepted textual form: six hex pairs
// joined by colons ("aa:bb:cc:dd:ee:ff").
const macTextLen = 17

// magicPacketLen is 6 sync bytes of 0xFF followed by the target MAC repeated 16
// times. The repetition is what lets a powered-down NIC recognise the frame
// despite having no idea which byte offset a switch will deliver it at.
const magicPacketLen = 6 + 16*macLen

// ParseMAC accepts only the canonical colon-separated form and returns the
// decoded hardware address.
//
// It is intentionally strict: no dash separators, no Cisco dotted quads, no
// bare hex, and no surrounding whitespace (callers that read user input should
// trim it first). A permissive parser would silently accept a typo'd address
// and wake nothing, which is far harder to debug than a 400.
//
// The all-zero and all-ones addresses are rejected as well. Neither can ever
// be a wake target — 00:00:00:00:00:00 is the unset placeholder most UIs
// persist before a device has been discovered, and ff:ff:ff:ff:ff:ff is the
// link-layer broadcast — so waking them only ever produces a packet that every
// NIC ignores.
func ParseMAC(s string) (net.HardwareAddr, error) {
	if len(s) != macTextLen {
		return nil, fmt.Errorf("%w: %q must be %d characters in XX:XX:XX:XX:XX:XX form",
			ErrInvalidMAC, s, macTextLen)
	}

	out := make(net.HardwareAddr, macLen)
	for i := 0; i < macLen; i++ {
		offset := i * 3
		if i > 0 && s[offset-1] != ':' {
			return nil, fmt.Errorf("%w: %q must separate each octet with ':'", ErrInvalidMAC, s)
		}
		hi, ok := hexNibble(s[offset])
		if !ok {
			return nil, fmt.Errorf("%w: %q contains a non-hexadecimal octet", ErrInvalidMAC, s)
		}
		lo, ok := hexNibble(s[offset+1])
		if !ok {
			return nil, fmt.Errorf("%w: %q contains a non-hexadecimal octet", ErrInvalidMAC, s)
		}
		out[i] = hi<<4 | lo
	}

	allZero, allOnes := true, true
	for _, b := range out {
		if b != 0x00 {
			allZero = false
		}
		if b != 0xFF {
			allOnes = false
		}
	}
	if allZero {
		return nil, fmt.Errorf("%w: 00:00:00:00:00:00 is the unset placeholder, not a wake target", ErrInvalidMAC)
	}
	if allOnes {
		return nil, fmt.Errorf("%w: ff:ff:ff:ff:ff:ff is the link-layer broadcast, not a wake target", ErrInvalidMAC)
	}
	return out, nil
}

// MagicPacket builds the 102-byte WoL payload for mac: six 0xFF sync bytes
// followed by the hardware address repeated sixteen times.
//
// It returns nil for an address that is not exactly six bytes, because a
// short or long MAC would otherwise produce a payload that is not a magic
// packet at all and would be silently dropped by every NIC.
func MagicPacket(mac net.HardwareAddr) []byte {
	if len(mac) != macLen {
		return nil
	}
	packet := make([]byte, 0, magicPacketLen)
	for i := 0; i < 6; i++ {
		packet = append(packet, 0xFF)
	}
	for i := 0; i < 16; i++ {
		packet = append(packet, mac...)
	}
	return packet
}

// normalizeMAC reduces a hardware address to bare lowercase hex so two
// spellings of the same device compare equal ("AA:BB:.." vs "aa:bb:..", and
// the dash form some UIs persist). It returns "" for input that is not a
// six-octet address, which callers treat as "no MAC".
func normalizeMAC(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f':
			b.WriteRune(r)
		case r >= 'A' && r <= 'F':
			b.WriteRune(r + ('a' - 'A'))
		}
	}
	if b.Len() != macLen*2 {
		return ""
	}
	return b.String()
}

func hexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}
