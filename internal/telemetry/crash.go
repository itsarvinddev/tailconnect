package telemetry

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

type CrashComponent string

const (
	ComponentAgent   CrashComponent = "agent"
	ComponentDesktop CrashComponent = "desktop"
	ComponentWeb     CrashComponent = "web"
)

type CrashKind string

const (
	CrashKindPanic       CrashKind = "panic"
	CrashKindFatal       CrashKind = "fatal"
	CrashKindJSError     CrashKind = "js_error"
	CrashKindJSRejection CrashKind = "js_rejection"
)

const (
	MaxCrashFrames       = 16
	MaxCrashFrameLen     = 160
	MaxCrashErrorClass   = 80
	MaxCrashEventsPerDay = 20
)

type CrashReport struct {
	Component  CrashComponent
	Kind       CrashKind
	ErrorClass string
	Frames     []string
}

var (
	errorClassPattern  = regexp.MustCompile(`^[A-Za-z0-9 _.:()-]{1,80}$`)
	fingerprintPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)
	framePattern       = regexp.MustCompile(`^[A-Za-z0-9_./()*\[\]{}<>$:@+?-]{1,160}$`)
	jsErrorNamePattern = regexp.MustCompile(`^[A-Za-z]{1,40}$`)
	hexNumberPattern   = regexp.MustCompile(`0[xX][0-9a-fA-F]+`)
	digitRunPattern    = regexp.MustCompile(`[0-9]+`)
	quotedPattern      = regexp.MustCompile("\"[^\"]*\"|'[^']*'|`[^`]*`")
	bracketedPattern   = regexp.MustCompile(`\[[^\[\]]*\]|\{[^{}]*\}|<[^<>]*>`)
	numericOnlyPattern = regexp.MustCompile(`^[N:, ]*$`)
	spaceRunPattern    = regexp.MustCompile(`\s+`)
	recoveredSuffix    = regexp.MustCompile(`\s*\[recovered[^\]]*\]\s*$`)
)

func (e Event) validateCrash() error {
	switch e.Component {
	case ComponentAgent, ComponentDesktop:
		if e.Kind != CrashKindPanic && e.Kind != CrashKindFatal {
			return fmt.Errorf("invalid crash kind %q for component %q", e.Kind, e.Component)
		}
	case ComponentWeb:
		if e.Kind != CrashKindJSError && e.Kind != CrashKindJSRejection {
			return fmt.Errorf("invalid crash kind %q for component %q", e.Kind, e.Component)
		}
	default:
		return fmt.Errorf("invalid crash component %q", e.Component)
	}
	if !errorClassPattern.MatchString(e.ErrorClass) {
		return fmt.Errorf("invalid crash error_class %q", e.ErrorClass)
	}
	if !fingerprintPattern.MatchString(e.Fingerprint) {
		return fmt.Errorf("invalid crash fingerprint %q", e.Fingerprint)
	}
	if len(e.Frames) == 0 || len(e.Frames) > MaxCrashFrames {
		return fmt.Errorf("crash frames must hold 1 to %d entries, got %d", MaxCrashFrames, len(e.Frames))
	}
	for _, f := range e.Frames {
		if !framePattern.MatchString(f) {
			return fmt.Errorf("invalid crash frame %q", f)
		}
	}
	if CrashFingerprint(e.Component, e.Kind, e.ErrorClass, e.Frames) != e.Fingerprint {
		return errors.New("crash fingerprint does not match its contents")
	}
	return nil
}

func CrashFingerprint(component CrashComponent, kind CrashKind, errorClass string, frames []string) string {
	payload := string(component) + "\n" + string(kind) + "\n" + errorClass + "\n" + strings.Join(frames, "\n")
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])[:16]
}

func SanitizeFrame(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if b.Len() >= MaxCrashFrameLen {
			break
		}
		if isFrameRune(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte('?')
		}
	}
	return b.String()
}

func isFrameRune(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	}
	return strings.ContainsRune("_./()*[]{}<>$:@+-?", r)
}

func SanitizeFrames(raw []string) []string {
	out := make([]string, 0, min(len(raw), MaxCrashFrames))
	for _, f := range raw {
		if len(out) == MaxCrashFrames {
			break
		}
		if s := SanitizeFrame(f); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func GoFrame(function, file string, line int) string {
	return SanitizeFrame(function + "@" + shortenGoPath(file) + ":" + strconv.Itoa(line))
}

func shortenGoPath(file string) string {
	file = strings.TrimSpace(file)
	if !isAbsolutePath(file) {
		return strings.ReplaceAll(file, `\`, "/")
	}
	parts := strings.FieldsFunc(file, func(r rune) bool { return r == '/' || r == '\\' })
	if len(parts) > 2 {
		parts = parts[len(parts)-2:]
	}
	return strings.Join(parts, "/")
}

func isAbsolutePath(p string) bool {
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) {
		return true
	}
	return len(p) >= 3 && p[1] == ':' && (p[2] == '/' || p[2] == '\\') &&
		((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z'))
}

func SanitizeJSFrame(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	fn, loc := "", raw
	if i := strings.LastIndex(raw, "@"); i >= 0 {
		fn, loc = raw[:i], raw[i+1:]
	}
	if i := strings.IndexAny(loc, "?#"); i >= 0 {
		loc = loc[:i]
	}
	if i := strings.LastIndexAny(loc, `/\`); i >= 0 {
		loc = loc[i+1:]
	}
	fn = strings.TrimSpace(fn)
	if fn == "" || strings.Contains(fn, "://") {
		fn = "?"
	}
	if loc == "" {
		loc = "?"
	}
	return SanitizeFrame(fn + "@" + loc)
}

func SanitizeJSFrames(raw []string) []string {
	out := make([]string, 0, min(len(raw), MaxCrashFrames))
	for _, f := range raw {
		if len(out) == MaxCrashFrames {
			break
		}
		if s := SanitizeJSFrame(f); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func JSErrorClass(name string) string {
	name = strings.TrimSpace(name)
	if jsErrorNamePattern.MatchString(name) {
		return name
	}
	return "Error"
}

func GoErrorClass(kind CrashKind, message string) string {
	message = strings.TrimSpace(recoveredSuffix.ReplaceAllString(strings.TrimSpace(message), ""))
	if kind == CrashKindPanic && !strings.HasPrefix(message, "runtime error: ") {
		return string(CrashKindPanic)
	}
	if cls := sanitizeRuntimeMessage(message); cls != "" {
		return cls
	}
	return string(kind)
}

func sanitizeRuntimeMessage(msg string) string {
	msg = hexNumberPattern.ReplaceAllString(msg, "N")
	msg = digitRunPattern.ReplaceAllString(msg, "N")
	msg = quotedPattern.ReplaceAllString(msg, "")
	for {
		next := bracketedPattern.ReplaceAllStringFunc(msg, func(m string) string {
			inner := m[1 : len(m)-1]
			if numericOnlyPattern.MatchString(inner) {
				return " " + inner + " "
			}
			return " "
		})
		if next == msg {
			break
		}
		msg = next
	}
	return SanitizeErrorClass(msg)
}

func SanitizeErrorClass(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case strings.ContainsRune(" _.:()-", r):
			b.WriteRune(r)
		case r == '\t' || r == '\n' || r == '\r':
			b.WriteByte(' ')
		}
	}
	out := strings.TrimSpace(spaceRunPattern.ReplaceAllString(b.String(), " "))
	if len(out) > MaxCrashErrorClass {
		out = strings.TrimSpace(out[:MaxCrashErrorClass])
	}
	return out
}

type ParsedGoCrash struct {
	Kind       CrashKind
	ErrorClass string
	Frames     []string
}

func ParseGoCrash(output string) (ParsedGoCrash, bool) {
	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	var parsed ParsedGoCrash
	start := -1
	for i, line := range lines {
		if msg, ok := strings.CutPrefix(line, "panic: "); ok {
			parsed.Kind = CrashKindPanic
			parsed.ErrorClass = GoErrorClass(CrashKindPanic, msg)
			start = i + 1
			break
		}
		if msg, ok := strings.CutPrefix(line, "fatal error: "); ok {
			parsed.Kind = CrashKindFatal
			parsed.ErrorClass = GoErrorClass(CrashKindFatal, msg)
			start = i + 1
			break
		}
	}
	if start < 0 {
		return ParsedGoCrash{}, false
	}

	type rawFrame struct {
		function string
		file     string
		line     int
	}
	var frames []rawFrame
	inStack := false
	for i := start; i < len(lines); i++ {
		line := lines[i]
		if !inStack {
			if strings.HasPrefix(line, "goroutine ") && strings.HasSuffix(strings.TrimSpace(line), ":") {
				inStack = true
			}
			continue
		}
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "goroutine ") {
			break
		}
		if strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "created by ") || strings.HasPrefix(line, "...") {
			continue
		}
		if i+1 >= len(lines) || !strings.HasPrefix(lines[i+1], "\t") {
			continue
		}
		file, lineNo, ok := parseGoFileLine(lines[i+1])
		i++
		if !ok {
			continue
		}
		frames = append(frames, rawFrame{function: goFunctionName(line), file: file, line: lineNo})
	}

	firstApp := 0
	for firstApp < len(frames) && isRuntimeFrame(frames[firstApp].function) {
		firstApp++
	}
	if firstApp == len(frames) {
		firstApp = 0
	}
	for _, f := range frames[firstApp:] {
		if len(parsed.Frames) == MaxCrashFrames {
			break
		}
		if s := GoFrame(f.function, f.file, f.line); s != "" {
			parsed.Frames = append(parsed.Frames, s)
		}
	}
	if len(parsed.Frames) == 0 {
		parsed.Frames = []string{"unknown"}
	}
	return parsed, true
}

func goFunctionName(line string) string {
	line = strings.TrimSpace(line)
	if strings.HasSuffix(line, ")") {
		if i := strings.LastIndex(line, "("); i > 0 {
			line = line[:i]
		}
	}
	return line
}

func parseGoFileLine(line string) (string, int, bool) {
	line = strings.TrimSpace(line)
	if i := strings.LastIndex(line, " +0x"); i >= 0 {
		line = line[:i]
	}
	i := strings.LastIndex(line, ":")
	if i <= 0 {
		return "", 0, false
	}
	n, err := strconv.Atoi(line[i+1:])
	if err != nil {
		return "", 0, false
	}
	return line[:i], n, true
}

func isRuntimeFrame(function string) bool {
	return function == "panic" ||
		strings.HasPrefix(function, "runtime.") ||
		strings.HasPrefix(function, "internal/runtime/")
}
