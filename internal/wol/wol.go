package wol

import "errors"

var (
	ErrInvalidMAC          = errors.New("invalid MAC address")
	ErrBroadcastNotAllowed = errors.New("broadcast address not allowed")
	ErrTargetNotFound      = errors.New("wake target not found")
	ErrUnreachable         = errors.New("wake target unreachable")
	ErrUnavailable         = errors.New("wake-on-LAN is not configured")
)
