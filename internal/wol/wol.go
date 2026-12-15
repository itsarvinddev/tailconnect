// Package wol implements Wake-on-LAN for TailConnect: strict MAC parsing,
// magic-packet construction, local LAN interface discovery, and an
// amplification-guarded UDP sender.
//
// The package is deliberately free of cgo, of tailscale.com, and of the
// signaling layer, so it compiles unchanged on linux/darwin/windows and can be
// unit-tested without a tailnet, a NIC, or a network.
//
// Two independent checks gate every packet this package puts on the wire:
//
//   - IsValidBroadcast answers a structural question — does this address even
//     look like a broadcast address?
//   - IsAllowedLocalBroadcast answers an authorization question — is this
//     broadcast address one of *our own* LAN segments?
//
// Keeping them separate is what stops a caller from turning the host into a
// UDP amplifier: an arbitrary unicast address fails the first check, and a
// well-formed but foreign broadcast (203.0.113.255) fails the second.
package wol

import "errors"

var (
	// ErrInvalidMAC is returned for any hardware address this package refuses
	// to wake. Handlers map it to a 400 without re-deriving the reason.
	ErrInvalidMAC = errors.New("invalid MAC address")

	// ErrBroadcastNotAllowed is returned when a caller names a destination that
	// is not a broadcast address on one of this host's own LAN segments.
	ErrBroadcastNotAllowed = errors.New("broadcast address not allowed")

	// ErrTargetNotFound is returned when a peer name cannot be resolved to a
	// cached MAC address.
	ErrTargetNotFound = errors.New("wake target not found")

	// ErrUnreachable is returned when no local interface covers the target's
	// subnet and no online peer can relay the wake onto that LAN.
	ErrUnreachable = errors.New("wake target unreachable")

	// ErrUnavailable is returned when no manager is wired into the process.
	ErrUnavailable = errors.New("wake-on-LAN is not configured")
)
