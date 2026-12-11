//go:build darwin

package clipboard

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// SystemSyncer uses AppKit through the system JavaScript bridge, retaining a
// zero-CGo build while supporting PNG, HTML and concealed pasteboard markers.
type SystemSyncer struct {
	PollInterval time.Duration
}

// NewPlatformSyncer returns the macOS OS clipboard syncer.
func NewPlatformSyncer() Syncer {
	return &SystemSyncer{PollInterval: 750 * time.Millisecond}
}

func (s *SystemSyncer) Read(ctx context.Context) (Item, error) {
	out, err := limitedOutputLimit(ctx, MaxPlatformBytes*2, "/usr/bin/osascript", "-l", "JavaScript", "-e", readPasteboardScript)
	if err != nil {
		return Item{}, err
	}
	return decodePasteboardItem(out)
}

func decodePasteboardItem(out []byte) (Item, error) {
	var result struct {
		MIME      string   `json:"mime"`
		Data      string   `json:"data"`
		Sensitive bool     `json:"sensitive"`
		Files     []string `json:"files"`
	}
	if err := json.Unmarshal(out, &result); err != nil {
		return Item{}, err
	}
	if result.Sensitive {
		return Item{Sensitive: true}, nil
	}
	if len(result.Files) > 0 {
		return fileReferenceItem(result.Files)
	}
	data, err := base64.StdEncoding.DecodeString(result.Data)
	if err != nil {
		return Item{}, err
	}
	item := Item{MIMEType: result.MIME, Data: data}
	return item, ValidateItem(item)
}

func (s *SystemSyncer) Write(ctx context.Context, item Item) error {
	if err := ValidateItem(item); err != nil {
		return err
	}
	m, _ := NormalizeMIME(item.MIMEType)
	payload, err := json.Marshal(map[string]string{"mime": m, "data": base64.StdEncoding.EncodeToString(item.Data)})
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", writePasteboardScript)
	cmd.Stdin = bytes.NewReader(payload)
	return cmd.Run()
}

func (s *SystemSyncer) WriteFiles(ctx context.Context, paths []string) error {
	if err := validateFilePaths(paths); err != nil {
		return err
	}
	payload, err := json.Marshal(paths)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", writePasteboardFilesScript)
	cmd.Stdin = bytes.NewReader(payload)
	return cmd.Run()
}

func (s *SystemSyncer) ReadFiles(ctx context.Context) ([]string, error) {
	item, err := s.Read(ctx)
	if err != nil {
		return nil, err
	}
	if item.MIMEType != FileReferenceMIME {
		return nil, nil
	}
	return DecodeFileReferences(item)
}

func (s *SystemSyncer) Watch(ctx context.Context) (<-chan Item, error) {
	interval := s.PollInterval
	if interval <= 0 {
		interval = 750 * time.Millisecond
	}
	return watchPasteboard(ctx, pasteboardWatchScript(interval))
}

func pasteboardWatchScript(interval time.Duration) string {
	// One persistent system bridge observes changeCount. Launching AppKit via
	// osascript every poll would add repeated startup cost to idle sessions.
	snapshot := strings.Replace(readPasteboardScript, "JSON.stringify(result);", "return result;", 1)
	return "ObjC.import('AppKit'); function snapshot(){" + snapshot + "}\n" +
		"var pb=$.NSPasteboard.generalPasteboard; var last=-1; var output=$.NSFileHandle.fileHandleWithStandardOutput;\n" +
		"for (;;) { var change=Number(pb.changeCount); if(change!==last){ last=change; try { output.writeData($(JSON.stringify(snapshot())+'\\n').dataUsingEncoding($.NSUTF8StringEncoding)); } catch(error) {} } $.NSThread.sleepForTimeInterval(" + strconv.FormatFloat(interval.Seconds(), 'f', 3, 64) + "); }"
}

func watchPasteboard(ctx context.Context, script string) (<-chan Item, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", script)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	ch := make(chan Item, 4)
	go func() {
		defer close(ch)
		defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
		var lastHash string
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 4096), MaxPlatformBytes*2)
		for scanner.Scan() {
			if ctx.Err() != nil {
				return
			}
			item, err := decodePasteboardItem(scanner.Bytes())
			if err != nil {
				continue
			}
			h := Fingerprint(item)
			if item.Sensitive || h != lastHash {
				lastHash = h
				select {
				case ch <- item:
				default:
				}
			}
		}
	}()
	return ch, nil
}

const readPasteboardScript = `ObjC.import('AppKit');
var pb = $.NSPasteboard.generalPasteboard;
var types = ObjC.deepUnwrap(pb.types) || [];
var secret = types.some(function(t) { return /concealed|passwordmanagerhint|keepass2-password/i.test(t); });
var result = {mime:'text/plain',data:'',sensitive:secret};
if (!secret) {
  if (types.indexOf('public.file-url') >= 0) {
    var objects = pb.pasteboardItems;
    var files = [];
    if (objects && !objects.isNil()) {
      if (Number(objects.count) > 512) throw new Error('too many clipboard file references');
      for (var n=0;n<Number(objects.count);n++) {
        var value = objects.objectAtIndex(n).stringForType('public.file-url');
        if (!value || value.isNil()) continue;
        var url = $.NSURL.URLWithString(value);
        if (!url || url.isNil() || ObjC.unwrap(url.scheme) !== 'file') continue;
        var host = ObjC.unwrap(url.host) || '';
        if (host !== '' && host !== 'localhost') continue;
        files.push(ObjC.unwrap(url.path));
      }
    }
    if (files.length) { result.files=files; result.mime='text/uri-list'; }
  }
  var candidates = [['public.png','image/png'],['public.tiff','image/png'],['public.html','text/html'],['public.utf8-plain-text','text/plain']];
  for (var i=0;i<candidates.length;i++) {
    if (result.files) break;
    if (types.indexOf(candidates[i][0]) < 0) continue;
    var data = pb.dataForType(candidates[i][0]);
    if (data && !data.isNil()) {
      if (candidates[i][0] === 'public.tiff') {
        if (Number(data.length) > 67108864) throw new Error('clipboard bitmap is too large');
        var bitmap = $.NSBitmapImageRep.imageRepWithData(data);
        if (!bitmap || bitmap.isNil() || Number(bitmap.pixelsWide)*Number(bitmap.pixelsHigh) > 16777216) throw new Error('invalid clipboard bitmap');
        data = bitmap.representationUsingTypeProperties($.NSPNGFileType, $({}));
        if (!data || data.isNil()) throw new Error('clipboard PNG conversion failed');
      }
      if (Number(data.length) > 2097152) throw new Error('clipboard payload exceeds maximum allowed bytes');
      result.mime = candidates[i][1]; result.data = ObjC.unwrap(data.base64EncodedStringWithOptions(0)); break;
    }
  }
}
JSON.stringify(result);`

const writePasteboardScript = `ObjC.import('AppKit');
var input = $.NSFileHandle.fileHandleWithStandardInput.readDataToEndOfFile;
var value = JSON.parse(ObjC.unwrap($.NSString.alloc.initWithDataEncoding(input, $.NSUTF8StringEncoding)));
var types = {'text/plain':'public.utf8-plain-text','text/html':'public.html','image/png':'public.png'};
var type = types[value.mime]; if (!type) throw new Error('unsupported clipboard type');
var data = $.NSData.alloc.initWithBase64EncodedStringOptions(value.data,0);
if (!data || data.isNil()) throw new Error('invalid clipboard data');
var pb = $.NSPasteboard.generalPasteboard;
pb.clearContents;
if (!pb.setDataForType(data,type)) throw new Error('pasteboard write failed');`

const writePasteboardFilesScript = `ObjC.import('AppKit');
var input = $.NSFileHandle.fileHandleWithStandardInput.readDataToEndOfFile;
var paths = JSON.parse(ObjC.unwrap($.NSString.alloc.initWithDataEncoding(input, $.NSUTF8StringEncoding)));
var urls = $.NSMutableArray.alloc.init;
paths.forEach(function(path) { urls.addObject($.NSURL.fileURLWithPath(path)); });
var pb = $.NSPasteboard.generalPasteboard;
pb.clearContents;
if (!pb.writeObjects(urls)) throw new Error('pasteboard file write failed');`
