//go:build linux

package input

import "testing"

func TestLinuxInjectorSyntheticModifierSync(t *testing.T) {
	inj := NewPlatformInjector().(*LinuxInjector)

	// Missing Ctrl + Shift should be pressed synthetically.
	pressed := inj.ensureSyntheticModifiersLocked([]string{"ctrl", "shift"})
	if len(pressed) != 2 {
		t.Fatalf("expected 2 synthetic modifier events, got %+v", pressed)
	}
	if _, ok := inj.syntheticMods[keyLeftCtrl]; !ok {
		t.Fatalf("expected keyLeftCtrl in syntheticMods: %+v", inj.syntheticMods)
	}
	if _, ok := inj.syntheticMods[keyLeftShift]; !ok {
		t.Fatalf("expected keyLeftShift in syntheticMods: %+v", inj.syntheticMods)
	}

	// If Ctrl is already held, only missing Alt should be pressed synthetically.
	pressed2 := inj.ensureSyntheticModifiersLocked([]string{"ctrl", "alt"})
	if len(pressed2) != 1 || pressed2[0].code != keyLeftAlt || pressed2[0].value != 1 {
		t.Fatalf("expected only keyLeftAlt press, got %+v", pressed2)
	}

	// Releasing while only ctrl remains wanted should release shift + alt.
	released := inj.releaseSyntheticModifiersLocked([]string{"ctrl"})
	if len(released) != 2 {
		t.Fatalf("expected 2 synthetic modifier releases, got %+v", released)
	}
	if _, still := inj.syntheticMods[keyLeftCtrl]; !still {
		t.Fatal("keyLeftCtrl should remain pressed while still wanted")
	}

	// Releasing with empty modifiers releases remaining synthetic modifiers.
	released2 := inj.releaseSyntheticModifiersLocked(nil)
	if len(released2) != 1 || released2[0].code != keyLeftCtrl || released2[0].value != 0 {
		t.Fatalf("expected keyLeftCtrl release, got %+v", released2)
	}
	if len(inj.syntheticMods) != 0 || len(inj.pressedKeys) != 0 {
		t.Fatalf("expected empty maps after release, synthetic=%+v pressed=%+v", inj.syntheticMods, inj.pressedKeys)
	}
}
