//go:build darwin

package clipboard

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Named pasteboards isolate native clipboard tests from the user's clipboard.
func privatePasteboard(t *testing.T) func(string) string {
	t.Helper()
	name := fmt.Sprintf("dev.tailassist.clipboard.test.%d", time.Now().UnixNano())
	board := "$.NSPasteboard.pasteboardWithName('" + name + "')"
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", "ObjC.import('AppKit'); "+board+".releaseGlobally;").Run()
	})
	return func(script string) string {
		return strings.ReplaceAll(script, "$.NSPasteboard.generalPasteboard", board)
	}
}

func runPrivatePasteboard(t *testing.T, script string, payload any) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", script)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stdin = bytes.NewReader(raw)
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("JXA private pasteboard: %v: %s", err, stderr.String())
	}
	return out
}

func TestDarwinPrivatePasteboardRichRoundTrip(t *testing.T) {
	private := privatePasteboard(t)
	for _, item := range []Item{{MIMEType: "text/plain", Data: []byte("日本語 🐈")}, {MIMEType: "text/html", Data: []byte("<b>café 日本語 🐈</b>")}, {MIMEType: "image/png", Data: testPNG(t)}} {
		runPrivatePasteboard(t, private(writePasteboardScript), map[string]string{"mime": item.MIMEType, "data": base64.StdEncoding.EncodeToString(item.Data)})
		got, err := decodePasteboardItem(runPrivatePasteboard(t, private(readPasteboardScript), nil))
		if err != nil || got.MIMEType != item.MIMEType || !bytes.Equal(got.Data, item.Data) {
			t.Fatalf("%s roundtrip: %s %v", item.MIMEType, got.MIMEType, err)
		}
	}
	// macOS screenshots frequently advertise TIFF rather than PNG.
	runPrivatePasteboard(t, private(`ObjC.import('AppKit'); var pb=$.NSPasteboard.generalPasteboard; var data=pb.dataForType('public.png'); var bitmap=$.NSBitmapImageRep.imageRepWithData(data); var tiff=bitmap.TIFFRepresentation; pb.clearContents; pb.setDataForType(tiff,'public.tiff');`), nil)
	got, err := decodePasteboardItem(runPrivatePasteboard(t, private(readPasteboardScript), nil))
	if err != nil || got.MIMEType != "image/png" {
		t.Fatalf("TIFF to PNG: %s %v", got.MIMEType, err)
	}
	path := filepath.Join(t.TempDir(), "copy #日本語.txt")
	if err := os.WriteFile(path, []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	runPrivatePasteboard(t, private(writePasteboardFilesScript), []string{path})
	got, err = decodePasteboardItem(runPrivatePasteboard(t, private(readPasteboardScript), nil))
	if err != nil {
		t.Fatal(err)
	}
	files, err := DecodeFileReferences(got)
	if err != nil || len(files) != 1 || files[0] != path {
		t.Fatalf("file reference roundtrip: %v %v", files, err)
	}
	runPrivatePasteboard(t, private(`ObjC.import('AppKit');var pb=$.NSPasteboard.generalPasteboard;pb.clearContents;pb.setStringForType('secret','public.utf8-plain-text');pb.setStringForType('1','org.nspasteboard.ConcealedType');`), nil)
	got, err = decodePasteboardItem(runPrivatePasteboard(t, private(readPasteboardScript), nil))
	if err != nil || !got.Sensitive || len(got.Data) != 0 {
		t.Fatalf("concealed data escaped: %v", err)
	}
}

func TestDarwinPrivatePasteboardPersistentWatcher(t *testing.T) {
	private := privatePasteboard(t)
	runPrivatePasteboard(t, private(writePasteboardScript), map[string]string{"mime": "text/plain", "data": base64.StdEncoding.EncodeToString([]byte("initial"))})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := watchPasteboard(ctx, private(pasteboardWatchScript(50*time.Millisecond)))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case item := <-ch:
		if string(item.Data) != "initial" {
			t.Fatalf("initial watcher value: %+v", item)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("watcher did not start")
	}
	runPrivatePasteboard(t, private(writePasteboardScript), map[string]string{"mime": "text/html", "data": base64.StdEncoding.EncodeToString([]byte("<b>changed</b>"))})
	select {
	case item := <-ch:
		if item.MIMEType != "text/html" || string(item.Data) != "<b>changed</b>" {
			t.Fatalf("watcher update: %+v", item)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("watcher missed change")
	}
	cancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("unexpected duplicate watcher value")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not exit on cancellation")
	}
}
