package signaling

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type exitStatus int

func (e exitStatus) Error() string { return "exit status" }
func (e exitStatus) ExitCode() int { return int(e) }

func TestInputAccessGrant(t *testing.T) {
	found := func(name string) (string, error) { return "/usr/bin/" + name, nil }
	missing := func(string) (string, error) { return "", errors.New("not found") }
	for _, tc := range []struct {
		name     string
		lookPath func(string) (string, error)
		result   error
		want     error
	}{
		{"granted", found, nil, nil},
		{"closed", found, exitStatus(126), errInputAccessCancelled},
		{"not authorised", found, exitStatus(127), errInputAccessUnavailable},
		{"no pkexec", missing, nil, errInputAccessUnavailable},
	} {
		var ran []string
		runner := inputAccessRunner{lookPath: tc.lookPath, run: func(_ context.Context, name string, args ...string) error {
			ran = append([]string{name}, args...)
			return tc.result
		}}
		if err := runner.grant(context.Background()); !errors.Is(err, tc.want) {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(ran) > 0 && (ran[0] != "/usr/bin/pkexec" || !strings.Contains(ran[len(ran)-1], `TAG+="uaccess"`)) {
			t.Fatalf("%s: ran %v", tc.name, ran)
		}
	}
}

func TestInternalErrorsAreReplacedWithPlainMessages(t *testing.T) {
	raw := `Get "https://example.test/x?sig=secret": dial tcp: lookup example.test: no such host`
	for code := range internalErrorMessages {
		got := plainErrorMessage(code, raw)
		if strings.Contains(got, "://") || strings.Contains(got, "dial tcp") || got == "" {
			t.Fatalf("%s: %q", code, got)
		}
	}
	if got := plainErrorMessage("invalid_pin", "invalid room PIN"); got != "invalid room PIN" {
		t.Fatalf("deliberate message was replaced: %q", got)
	}
}
