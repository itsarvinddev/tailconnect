package windowdrop

import (
	"strings"
	"testing"
	"time"
)

func TestSanitizeLabel(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{"Notes", "Notes"},
		{"  Mail\n", "Mail"},
		{"Bad\x00\x07Name\x7f", "BadName"},
		{"Tab\tbed", "Tabbed"},
		{"Non\u00a0break", "Non break"},
		{"evil\u202egnp.exe", "evilgnp.exe"},
		{"bad\xffutf8", "badutf8"},
		{strings.Repeat("é", 80), strings.Repeat("é", MaxLabelRunes)},
		{"", ""},
	}
	for _, c := range cases {
		if got := SanitizeLabel(c.in); got != c.want {
			t.Errorf("SanitizeLabel(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestNormalize(t *testing.T) {
	t.Parallel()
	if got := Normalize(Result{Kind: KindApp, Label: "A\x01pp"}); got != (Result{Kind: KindApp, Label: "App"}) {
		t.Fatalf("app: %+v", got)
	}
	if got := Normalize(Result{Kind: KindDesktop, Label: "x"}); got != (Result{Kind: KindDesktop}) {
		t.Fatalf("desktop must drop its label: %+v", got)
	}
	if got := Normalize(Result{Kind: "window", Label: "x"}); got != None() {
		t.Fatalf("an unknown kind must become none: %+v", got)
	}
}

func TestClassifyWindows(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   WindowsWindow
		want Result
	}{
		{"nothing under the point", WindowsWindow{}, None()},
		{"desktop", WindowsWindow{Found: true, Class: "Progman", ExePath: `C:\Windows\explorer.exe`}, Result{Kind: KindDesktop}},
		{"desktop worker", WindowsWindow{Found: true, Class: "WorkerW"}, Result{Kind: KindDesktop}},
		{"explorer folder", WindowsWindow{Found: true, Class: "CabinetWClass", ExePath: `C:\Windows\explorer.exe`}, Result{Kind: KindApp, Label: "File Explorer"}},
		{"legacy explorer", WindowsWindow{Found: true, Class: "ExploreWClass"}, Result{Kind: KindApp, Label: "File Explorer"}},
		{"taskbar", WindowsWindow{Found: true, Class: "Shell_TrayWnd", ExePath: `C:\Windows\explorer.exe`}, None()},
		{"secondary taskbar", WindowsWindow{Found: true, Class: "Shell_SecondaryTrayWnd"}, None()},
		{"own process", WindowsWindow{Found: true, Own: true, Class: "Chrome_WidgetWin_1"}, None()},
		{"own helper", WindowsWindow{Found: true, Class: "X", ExePath: `C:\Program Files\TailAssist\TailAssistWinCapture.exe`}, None()},
		{"zero size", WindowsWindow{Found: true, Empty: true, Class: "Notepad", ExePath: `C:\Windows\notepad.exe`}, None()},
		{"ordinary app", WindowsWindow{Found: true, Class: "Notepad", ExePath: `C:\Windows\System32\notepad.exe`}, Result{Kind: KindApp, Label: "notepad"}},
		{"upper-case extension", WindowsWindow{Found: true, Class: "X", ExePath: `D:\Apps\Slack.EXE`}, Result{Kind: KindApp, Label: "Slack"}},
		{"no image", WindowsWindow{Found: true, Class: "X"}, None()},
	}
	for _, c := range cases {
		if got := ClassifyWindows(c.in); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestRateLimiter(t *testing.T) {
	t.Parallel()
	l := NewRateLimiter(10, 3)
	start := time.Unix(1000, 0)
	allowed := 0
	for i := 0; i < 20; i++ {
		if l.Allow("a", start) {
			allowed++
		}
	}
	if allowed != 3 {
		t.Fatalf("a burst must be capped at 3, got %d", allowed)
	}
	if !l.Allow("b", start) {
		t.Fatal("limits are per key")
	}
	if l.Allow("a", start.Add(50*time.Millisecond)) {
		t.Fatal("half a token must not allow a probe")
	}
	if !l.Allow("a", start.Add(110*time.Millisecond)) {
		t.Fatal("a token refills after 100 ms")
	}
	// Sustained: one probe every 50 ms for two seconds is about 10/s.
	allowed = 0
	now := start.Add(time.Second)
	for i := 0; i < 40; i++ {
		now = now.Add(50 * time.Millisecond)
		if l.Allow("c", now) {
			allowed++
		}
	}
	if allowed < 20 || allowed > 24 {
		t.Fatalf("sustained rate should be about 10/s, got %d in 2s", allowed)
	}
}
