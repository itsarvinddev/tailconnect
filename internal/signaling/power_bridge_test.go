package signaling

import (
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/power"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

func TestSyncPowerInhibitTracksActiveRoomCount(t *testing.T) {
	srv := NewServer(ServerConfig{
		Manager: NewManager(ManagerConfig{HostName: "HostMac"}),
	})
	defer func() { _ = srv.Close() }()

	// No rooms: nothing is held.
	srv.syncPowerInhibit()
	if srv.powerInhibitor != nil {
		t.Fatal("no rooms must not hold an idle inhibit")
	}

	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "Power",
		Mode:  protocol.RoomModePrivateTailnet,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	srv.syncPowerInhibit()
	first := srv.powerInhibitor
	if first == nil {
		t.Fatal("an open room must hold an idle inhibit")
	}

	// Idempotent: a second call must not stack a second inhibit.
	srv.syncPowerInhibit()
	if srv.powerInhibitor != first {
		t.Fatal("syncPowerInhibit must be idempotent while a room is open")
	}

	if _, err := srv.manager.CloseRoom(room.ID); err != nil {
		t.Fatalf("CloseRoom: %v", err)
	}
	srv.syncPowerInhibit()
	if srv.powerInhibitor != nil {
		t.Fatal("closing the last room must release the idle inhibit")
	}
}

func TestReleasePowerInhibitIsSafeWhenIdle(t *testing.T) {
	srv := NewServer(ServerConfig{
		Manager: NewManager(ManagerConfig{HostName: "HostMac"}),
	})
	defer func() { _ = srv.Close() }()

	// Must not panic or double-release.
	srv.releasePowerInhibit()
	srv.releasePowerInhibit()
	if srv.powerInhibitor != nil {
		t.Fatal("releasePowerInhibit must clear the inhibitor")
	}
}

func TestPowerInhibitNeverFailsTheCaller(t *testing.T) {
	// Whatever the platform offers, Inhibit must return a usable value rather
	// than an error, so starting a session can never be blocked by it.
	inh := power.Inhibit(t.Context(), "test")
	if inh == nil {
		t.Fatal("Inhibit must always return an Inhibitor")
	}
	if inh.Backend() == "" {
		t.Fatal("Inhibitor must report a backend name")
	}
	if err := inh.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	// Releasing twice must be safe.
	_ = inh.Release()
}
