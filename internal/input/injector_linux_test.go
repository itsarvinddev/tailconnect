//go:build linux

package input

import (
	"testing"
	"time"
)

func TestLinuxInjectorHighResTrackpadWheelScaling(t *testing.T) {
	inj := NewPlatformInjector().(*LinuxInjector)
	now := time.Now()

	var totalHiRes int32
	var coarseCount int
	for step := 0; step < 10; step++ {
		evs := inj.buildWheelEventsLocked(0, 2, now.Add(time.Duration(step)*16*time.Millisecond))
		for _, ev := range evs {
			if ev.evType == evRel && ev.code == relWheelHiRes {
				totalHiRes += ev.value
			}
			if ev.evType == evRel && ev.code == relWheel {
				coarseCount++
			}
		}
	}
	if totalHiRes != -20 {
		t.Fatalf("expected total REL_WHEEL_HI_RES=-20 for 10x2px trackpad scroll, got %d", totalHiRes)
	}
	if coarseCount != 0 {
		t.Fatalf("expected 0 coarse REL_WHEEL ticks for 20px trackpad gesture, got %d", coarseCount)
	}

	mouseEvs := inj.buildWheelEventsLocked(0, 120, now.Add(200*time.Millisecond))
	var gotHi, gotCoarse int32
	for _, ev := range mouseEvs {
		if ev.evType == evRel && ev.code == relWheelHiRes {
			gotHi = ev.value
		}
		if ev.evType == evRel && ev.code == relWheel {
			gotCoarse = ev.value
		}
	}
	if gotHi != -120 || gotCoarse != -1 {
		t.Fatalf("mouse click expected hiRes=-120 coarse=-1, got hiRes=%d coarse=%d", gotHi, gotCoarse)
	}
}

func TestLinuxInjectorSyntheticModifierSync(t *testing.T) {
	inj := NewPlatformInjector().(*LinuxInjector)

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

	pressed2 := inj.ensureSyntheticModifiersLocked([]string{"ctrl", "alt"})
	if len(pressed2) != 1 || pressed2[0].code != keyLeftAlt || pressed2[0].value != 1 {
		t.Fatalf("expected only keyLeftAlt press, got %+v", pressed2)
	}

	released := inj.releaseSyntheticModifiersLocked([]string{"ctrl"})
	if len(released) != 2 {
		t.Fatalf("expected 2 synthetic modifier releases, got %+v", released)
	}
	if _, still := inj.syntheticMods[keyLeftCtrl]; !still {
		t.Fatal("keyLeftCtrl should remain pressed while still wanted")
	}

	released2 := inj.releaseSyntheticModifiersLocked(nil)
	if len(released2) != 1 || released2[0].code != keyLeftCtrl || released2[0].value != 0 {
		t.Fatalf("expected keyLeftCtrl release, got %+v", released2)
	}
	if len(inj.syntheticMods) != 0 || len(inj.pressedKeys) != 0 {
		t.Fatalf("expected empty maps after release, synthetic=%+v pressed=%+v", inj.syntheticMods, inj.pressedKeys)
	}
}
