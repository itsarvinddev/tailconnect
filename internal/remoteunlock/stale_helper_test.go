package remoteunlock

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

// repairBridge models macOS refusing the first registration after a removal
// and the helper answering correctly once a later one succeeds.
type repairBridge struct {
	*fakeBridge
	refuse int
}

func (b *repairBridge) Call(ctx context.Context, r request) (response, error) {
	out, err := b.fakeBridge.Call(ctx, r)
	if r.Operation != "register" {
		return out, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.refuse > 0 {
		b.refuse--
		return response{}, errors.New("registration refused")
	}
	b.status = Status{Registration: "enabled", Connected: true}
	return out, nil
}

func TestStaleHelperIsReRegisteredOnce(t *testing.T) {
	old := staleHelperRecheck
	staleHelperRecheck = time.Millisecond
	t.Cleanup(func() { staleHelperRecheck = old })
	stale := Status{Registration: "enabled", Hint: "helper reply failed identity verification or decoding"}

	b := &repairBridge{fakeBridge: &fakeBridge{status: stale}, refuse: 1}
	m := &Manager{rpc: b}
	if !m.RepairStaleHelper(context.Background()) {
		t.Fatal("a stale helper was not repaired")
	}
	want := []string{"status", "status", "unregister", "register", "register", "status"}
	if got := b.ops(); !reflect.DeepEqual(got, want) {
		t.Fatalf("operations = %v, want %v", got, want)
	}
	if m.RepairStaleHelper(context.Background()) {
		t.Fatal("the repair ran twice in one process")
	}

	never := &repairBridge{fakeBridge: &fakeBridge{status: stale}, refuse: 99}
	if (&Manager{rpc: never}).RepairStaleHelper(context.Background()) {
		t.Fatal("a registration that never succeeds was reported as repaired")
	}

	for name, st := range map[string]Status{
		"healthy":        {Registration: "enabled", Connected: true},
		"not registered": {Registration: "not_registered", Hint: stale.Hint},
		"other failure":  {Registration: "enabled", Hint: "Grant Screen Recording"},
	} {
		b := &fakeBridge{status: st}
		if newTestManager(b).RepairStaleHelper(context.Background()) {
			t.Fatalf("%s: helper was re-registered", name)
		}
		if got := b.ops(); !reflect.DeepEqual(got, []string{"status"}) {
			t.Fatalf("%s: operations = %v", name, got)
		}
	}
}
