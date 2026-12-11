package display

import "testing"

func TestConfiguredDriverCountPreservesDisabledOutputs(t *testing.T) {
	one := Status{Displays: []Display{{ID: "v0", Virtual: true}}}
	if safeVDDBase(3, one) {
		t.Fatal("disabled outputs would be destroyed")
	}
	if !safeVDDBase(1, one) {
		t.Fatal("complete topology refused")
	}
	for _, s := range []string{
		"<settings/>",
		"<count>-1</count>",
		"<count>17</count>",
		"<count>2</count><count>1</count>",
		"<count>&external;</count>",
		"<settings><other><count>2</count></other></settings>",
		"<settings><monitors><count>2</count><count>1</count></monitors></settings>",
		"<settings><monitors><count>17</count></monitors></settings>",
	} {
		if _, e := parseVDDConfiguredCount([]byte(s)); e == nil {
			t.Fatalf("accepted ambiguous/invalid config: %s", s)
		}
	}
	if n, e := parseVDDConfiguredCount([]byte("<settings><monitors><count>3</count></monitors></settings>")); e != nil || n != 3 {
		t.Fatal(n, e)
	}
	if n, e := parseVDDConfiguredCount([]byte("<settings><resolutions><count>9</count></resolutions><monitors><count>2</count></monitors></settings>")); e != nil || n != 2 {
		t.Fatalf("expected monitors/count=2 ignoring unrelated count, got (%d, %v)", n, e)
	}
}

func TestIsVDDMatchesOnlyMttVDD(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		want     bool
	}{
		{"Virtual Display Driver by MikeTheTech", `ROOT\MTTVDD\0000`, true},
		{"Virtual Display Driver by MTT", `DISPLAY\MTTVDD\0001`, true},
		{"MTT Virtual Display", `ROOT\DISPLAY\0000`, true},
		{"Virtual Display", `IDDCX\MTT_DISPLAY`, true},
		{"Parsec Virtual Display Driver", `ROOT\PARSEC\0000`, false},
		{"Parsec Virtual Display Adapter", `ROOT\PARSEC\0000`, false},
		{"Generic Virtual Display Driver", `PCI\VEN_1234`, false},
		{"IddSampleDriver", `ROOT\IDDSAMPLEDRIVER\0000`, false},
	} {
		if got := isVDD(tc.name, tc.id); got != tc.want {
			t.Errorf("isVDD(%q, %q) = %v, want %v", tc.name, tc.id, got, tc.want)
		}
	}
}
func TestNewDriverOutputRequiresExactPreservedTopology(t *testing.T) {
	before := Status{Displays: []Display{{ID: "old", Virtual: true}}}
	after := Status{Displays: []Display{{ID: "old", Virtual: true}, {ID: "new", Virtual: true}}}
	if d, ok := addedVDDOutput(before, after, 1); !ok || d.ID != "new" {
		t.Fatal("new output not identified")
	}
	for _, after := range []Status{{Displays: []Display{{ID: "foreign", Virtual: true}, {ID: "new", Virtual: true}}}, {Displays: []Display{{ID: "old", Virtual: true}}}, {Displays: []Display{{ID: "old", Virtual: true}, {ID: "new", Virtual: true}, {ID: "external", Virtual: true}}}} {
		if _, ok := addedVDDOutput(before, after, 1); ok {
			t.Fatal("accepted changed/unconfirmed topology")
		}
	}
}
