package signaling

import (
	"errors"
	"testing"
)

func TestResolveSystemSettingsCommand(t *testing.T) {
	fakeLookPath := func(name string) (string, error) {
		if name == "open" || name == "gnome-control-center" || name == "rundll32" {
			return "/usr/bin/" + name, nil
		}
		return "", errors.New("not found")
	}

	bin, args, target := resolveSystemSettingsCommand("darwin", "accessibility", fakeLookPath)
	if bin != "/usr/bin/open" || len(args) != 1 || target != "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility" {
		t.Fatalf("unexpected darwin accessibility command: bin=%q args=%v target=%q", bin, args, target)
	}

	_, _, scrTarget := resolveSystemSettingsCommand("darwin", "screen_recording", fakeLookPath)
	if scrTarget != "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture" {
		t.Fatalf("unexpected darwin screen_recording target: %q", scrTarget)
	}

	lBin, lArgs, _ := resolveSystemSettingsCommand("linux", "accessibility", fakeLookPath)
	if lBin != "/usr/bin/gnome-control-center" || len(lArgs) != 1 || lArgs[0] != "universal-access" {
		t.Fatalf("unexpected linux settings command: bin=%q args=%v", lBin, lArgs)
	}

	wBin, wArgs, _ := resolveSystemSettingsCommand("windows", "microphone", fakeLookPath)
	if wBin != "/usr/bin/rundll32" || len(wArgs) != 2 || wArgs[1] != "ms-settings:privacy-microphone" {
		t.Fatalf("unexpected windows settings command: bin=%q args=%v", wBin, wArgs)
	}
}
