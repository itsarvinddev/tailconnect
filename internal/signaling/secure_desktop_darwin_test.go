//go:build darwin

package signaling

import (
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/remoteunlock"
)

func TestSecureDesktopHelperReadinessSeparateFromScreenCapture(t *testing.T) {
	status := remoteunlock.Status{Signed: true, Connected: true, LockStateKnown: true, Registration: "enabled", ConsoleSession: "desktop", InputReady: true}
	if s := macHelperStatus(status); !s.Ready || s.Active || s.LockedPointerOnly {
		t.Fatal("helper incorrectly requires a capture grant", s)
	}
	status.Locked, status.ConsoleSession = true, "locked"
	if s := macHelperStatus(status); s.Ready || s.Active || s.LockedPointerOnly {
		t.Fatal("lock overclaimed readiness", s)
	}
	status.LeaseActive = true
	if s := macHelperStatus(status); s.Ready || !s.Active || !s.LockedPointerOnly {
		t.Fatal("locked grant not limited", s)
	}
	status.Registration = "requires_approval"
	if s := macHelperStatus(status); s.Ready || s.Active || s.LockedPointerOnly || !s.ApprovalRequired {
		t.Fatal("unapproved helper", s)
	}
}
