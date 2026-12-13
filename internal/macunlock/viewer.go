// Package macunlock connects an owner-selected Mac to an isolated, in-app
// Screen Sharing client. The dashboard has no access to the sign-in fields.
package macunlock

import (
	"context"
	"errors"
)

var (
	ErrUnavailable = errors.New("system Tailscale is unavailable")
	ErrIdentity    = errors.New("the owner's Mac could not be verified")
	ErrViewer      = errors.New("the embedded client is unavailable")
	ErrUnreachable = errors.New("Screen Sharing is unreachable")
	ErrUnsupported = errors.New("Apple account authentication is unavailable")
)

type Device struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	IP   string `json:"ip"`
}

type Status struct {
	Devices         []Device `json:"devices"`
	ViewerAvailable bool     `json:"viewer_available"`
}

type Viewer interface {
	Status(context.Context) (Status, error)
	// Launch checks the target using the bounded request context. The
	// returned session runs independently until Wait returns or Stop is called.
	Launch(ctx context.Context, deviceID, dashboardOrigin string) (Session, error)
}

type Session interface {
	// Address is disclosed only once in the approved launch response.
	Address() (origin, ticket string)
	Wait() error
	Stop()
}
