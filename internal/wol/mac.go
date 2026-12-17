package wol

import (
	"fmt"
	"net"
	"strings"
)

const (
	macLen          = 6
	macTextLen      = 17
	magicSyncBytes  = 6
	magicSyncByte   = 0xFF
	magicMACRepeats = 16
	magicPacketLen  = magicSyncBytes + magicMACRepeats*macLen
)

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

func MagicPacket(mac net.HardwareAddr) []byte {
	if len(mac) != macLen {
		return nil
	}
	packet := make([]byte, 0, magicPacketLen)
	for i := 0; i < magicSyncBytes; i++ {
		packet = append(packet, magicSyncByte)
	}
	for i := 0; i < magicMACRepeats; i++ {
		packet = append(packet, mac...)
	}
	return packet
}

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
