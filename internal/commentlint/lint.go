package commentlint

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

//go:embed policy.json
var policyJSON []byte

type policySpec struct {
	MaxLines                           int      `json:"maxLines"`
	MinWords                           int      `json:"minWords"`
	MaxLicenseLine                     int      `json:"maxLicenseLine"`
	SyntheticPrefixPattern             string   `json:"syntheticPrefixPattern"`
	NumberedStepPattern                string   `json:"numberedStepPattern"`
	BannerPattern                      string   `json:"bannerPattern"`
	JSDocTagPattern                    string   `json:"jsDocTagPattern"`
	ForbiddenCaseInsensitivePatterns   []string `json:"forbiddenCaseInsensitivePatterns"`
	CommentedCodePatterns              []string `json:"commentedCodePatterns"`
	ExternalAuthoritiesCaseInsensitive []string `json:"externalAuthoritiesCaseInsensitive"`
	ExternalAuthoritiesCaseSensitive   []string `json:"externalAuthoritiesCaseSensitive"`
}

type compiledPolicy struct {
	maxLines            int
	minWords            int
	maxLicenseLine      int
	syntheticPrefixRe   *regexp.Regexp
	numberedStepRe      *regexp.Regexp
	bannerRe            *regexp.Regexp
	jsDocTagRe          *regexp.Regexp
	forbiddenRes        []*regexp.Regexp
	commentedCodeRes    []*regexp.Regexp
	externalAuthorityRe []*regexp.Regexp
}

var activePolicy = mustLoadPolicy()

func mustLoadPolicy() compiledPolicy {
	var spec policySpec
	if err := json.Unmarshal(policyJSON, &spec); err != nil {
		panic(fmt.Sprintf("commentlint: invalid policy.json: %v", err))
	}
	compileAll := func(patterns []string, caseInsensitive bool) []*regexp.Regexp {
		out := make([]*regexp.Regexp, 0, len(patterns))
		for _, p := range patterns {
			if caseInsensitive {
				p = "(?i)" + p
			}
			out = append(out, regexp.MustCompile(p))
		}
		return out
	}
	ext := compileAll(spec.ExternalAuthoritiesCaseInsensitive, true)
	ext = append(ext, compileAll(spec.ExternalAuthoritiesCaseSensitive, false)...)
	return compiledPolicy{
		maxLines:            spec.MaxLines,
		minWords:            spec.MinWords,
		maxLicenseLine:      spec.MaxLicenseLine,
		syntheticPrefixRe:   regexp.MustCompile("(?i)" + spec.SyntheticPrefixPattern),
		numberedStepRe:      regexp.MustCompile("(?i)" + spec.NumberedStepPattern),
		bannerRe:            regexp.MustCompile(spec.BannerPattern),
		jsDocTagRe:          regexp.MustCompile("(?m)" + spec.JSDocTagPattern),
		forbiddenRes:        compileAll(spec.ForbiddenCaseInsensitivePatterns, true),
		commentedCodeRes:    compileAll(spec.CommentedCodePatterns, false),
		externalAuthorityRe: ext,
	}
}

type Violation struct {
	Path    string
	Line    int
	Reason  string
	Snippet string
}

func (v Violation) String() string {
	return fmt.Sprintf("%s:%d: %s (%s)", v.Path, v.Line, v.Reason, v.Snippet)
}

type commentGroup struct {
	line       int
	rawFirst   string
	lines      []string
	isBlock    bool
	isJSDoc    bool
	isCgo      bool
	isShebang  bool
	isTrailing bool
	docNames   []string
}

var (
	spdxRe           = regexp.MustCompile(`(?i)SPDX-License-Identifier\s*:`)
	licenseHeaderRe  = regexp.MustCompile(`(?i)^(copyright\b|licensed under\b|this program is free software|permission is hereby granted|redistribution and use|.*gpl-3\.0|.*agpl-3\.0|.*bsd-3-clause|.*mit license|.*apache license)`)
	goDirectiveRe    = regexp.MustCompile(`^(//go:[a-z0-9_]+|//\s*\+build\b|//line\s|/\*line\s|//export\s|//\s*nolint\b)`)
	cDirectiveRe     = regexp.MustCompile(`(?i)^(//\s*(NOLINT(?:NEXTLINE|BEGIN|END)?|clang-format|swiftlint:)|/\*\s*(NOLINT(?:NEXTLINE|BEGIN|END)?|clang-format)\b)`)
	shellDirectiveRe = regexp.MustCompile(`(?i)^#\s*(shellcheck\b|noqa\b|type:\s*ignore\b|pylint:|fmt:|-\*-\s*coding:|Requires\s+-)`)
)

func CheckFile(path string) ([]Violation, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return CheckBytes(path, data)
}

func CheckBytes(path string, src []byte) ([]Violation, error) {
	base := filepath.Base(path)
	ext := strings.ToLower(filepath.Ext(path))

	switch {
	case ext == ".go":
		return checkGo(path, src)
	case ext == ".c" || ext == ".cpp" || ext == ".h" || ext == ".m" || ext == ".swift":
		return checkCLike(path, string(src), ext == ".swift"), nil
	case ext == ".sh" || ext == ".conf" || base == "Makefile":
		return checkHashLineLang(path, string(src), false), nil
	case ext == ".py":
		return checkPython(path, string(src)), nil
	case ext == ".ps1":
		return checkPowerShell(path, string(src)), nil
	case ext == ".sql":
		return checkSQL(path, string(src)), nil
	case ext == ".nsi":
		return checkNSI(path, string(src)), nil
	default:
		return nil, nil
	}
}

func SupportedPath(path string) bool {
	base := filepath.Base(path)
	if base == "Makefile" {
		return true
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go", ".c", ".cpp", ".h", ".m", ".swift", ".sh", ".conf", ".py", ".ps1", ".sql", ".nsi":
		return true
	default:
		return false
	}
}

func collectGoDeclDocs(af *ast.File) map[*ast.CommentGroup][]string {
	docs := map[*ast.CommentGroup][]string{}
	add := func(cg *ast.CommentGroup, names ...string) {
		if cg == nil || len(names) == 0 {
			return
		}
		docs[cg] = append(docs[cg], names...)
	}
	if af.Doc != nil {
		add(af.Doc, "Package")
	}
	for _, decl := range af.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Name != nil {
				add(d.Doc, d.Name.Name)
			}
		case *ast.GenDecl:
			var specNames []string
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					if s.Name != nil {
						add(s.Doc, s.Name.Name)
						specNames = append(specNames, s.Name.Name)
					}
					switch t := s.Type.(type) {
					case *ast.StructType:
						if t.Fields != nil {
							for _, f := range t.Fields.List {
								for _, n := range f.Names {
									add(f.Doc, n.Name)
								}
							}
						}
					case *ast.InterfaceType:
						if t.Methods != nil {
							for _, f := range t.Methods.List {
								for _, n := range f.Names {
									add(f.Doc, n.Name)
								}
							}
						}
					}
				case *ast.ValueSpec:
					for _, n := range s.Names {
						add(s.Doc, n.Name)
						specNames = append(specNames, n.Name)
					}
				}
			}
			add(d.Doc, specNames...)
		}
	}
	return docs
}

func hasCodeBeforeCol(srcLines []string, line, col int) bool {
	if line < 1 || line > len(srcLines) {
		return false
	}
	row := srcLines[line-1]
	idx := col - 1
	if idx > len(row) {
		idx = len(row)
	}
	if idx <= 0 {
		return false
	}
	return strings.TrimSpace(row[:idx]) != ""
}

func checkGo(path string, src []byte) ([]Violation, error) {
	fset := token.NewFileSet()
	af, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}

	cgoGroups := map[*ast.CommentGroup]bool{}
	for _, decl := range af.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.IMPORT {
			continue
		}
		for _, spec := range gd.Specs {
			is, ok := spec.(*ast.ImportSpec)
			if !ok || is.Path == nil || is.Path.Value != `"C"` {
				continue
			}
			if is.Doc != nil {
				cgoGroups[is.Doc] = true
			}
			if len(gd.Specs) == 1 && gd.Doc != nil {
				cgoGroups[gd.Doc] = true
			}
		}
	}

	declDocs := collectGoDeclDocs(af)
	srcLines := strings.Split(string(src), "\n")

	var violations []Violation
	for _, cg := range af.Comments {
		if cgoGroups[cg] {
			continue
		}
		groups := splitGoCommentGroup(fset, srcLines, cg, declDocs[cg])
		for _, g := range groups {
			if reason, ok := validateGroup(g, isGoDirective); !ok {
				violations = append(violations, Violation{
					Path:    path,
					Line:    g.line,
					Reason:  reason,
					Snippet: summarizeSnippet(g.rawFirst),
				})
			}
		}
	}
	return violations, nil
}

func splitGoCommentGroup(fset *token.FileSet, srcLines []string, cg *ast.CommentGroup, docNames []string) []commentGroup {
	var out []commentGroup
	var cur *commentGroup
	flush := func() {
		if cur != nil {
			out = append(out, *cur)
			cur = nil
		}
	}

	for _, c := range cg.List {
		pos := fset.Position(c.Pos())
		line := pos.Line
		trailing := hasCodeBeforeCol(srcLines, line, pos.Column)
		raw := c.Text
		isBlock := strings.HasPrefix(raw, "/*")
		if isGoDirective(raw) {
			flush()
			out = append(out, commentGroup{
				line:       line,
				rawFirst:   raw,
				lines:      []string{stripCommentSyntax(raw, "//")},
				isBlock:    isBlock,
				isTrailing: trailing,
			})
			continue
		}
		if isBlock {
			flush()
			out = append(out, commentGroup{
				line:       line,
				rawFirst:   firstLine(raw),
				lines:      splitBlockLines(raw),
				isBlock:    true,
				isJSDoc:    strings.HasPrefix(raw, "/**") && !strings.HasPrefix(raw, "/**/"),
				isTrailing: trailing,
				docNames:   docNames,
			})
			continue
		}
		if trailing {
			flush()
			out = append(out, commentGroup{
				line:       line,
				rawFirst:   raw,
				lines:      []string{stripCommentSyntax(raw, "//")},
				isTrailing: true,
			})
			continue
		}
		if cur == nil {
			cur = &commentGroup{
				line:     line,
				rawFirst: raw,
				lines:    []string{stripCommentSyntax(raw, "//")},
				docNames: docNames,
			}
		} else {
			cur.lines = append(cur.lines, stripCommentSyntax(raw, "//"))
		}
	}
	flush()
	return out
}

func isGoDirective(raw string) bool {
	return goDirectiveRe.MatchString(strings.TrimSpace(raw))
}

func isCDirective(raw string) bool {
	return cDirectiveRe.MatchString(strings.TrimSpace(raw))
}

func isShellDirective(raw string) bool {
	return shellDirectiveRe.MatchString(strings.TrimSpace(raw))
}

func matchesGoDocNarration(firstLine string, docNames []string) bool {
	if len(docNames) == 0 {
		return false
	}
	fields := strings.Fields(firstLine)
	if len(fields) == 0 {
		return false
	}
	firstWord := strings.Trim(fields[0], "`'\"*:,.()")
	for _, name := range docNames {
		if firstWord == name {
			return true
		}
	}
	return false
}

func hasExternalAuthority(text string) bool {
	for _, re := range activePolicy.externalAuthorityRe {
		if re.MatchString(text) {
			return true
		}
	}
	return false
}

func validateGroup(g commentGroup, isDirective func(string) bool) (string, bool) {
	if g.isCgo || g.isShebang {
		return "", true
	}
	if isDirective != nil && isDirective(g.rawFirst) {
		return "", true
	}
	if isLicenseHeader(g) {
		return "", true
	}
	if g.isTrailing {
		return "disallowed trailing comment; remove it or place an external-constraint comment on its own line above", false
	}
	if g.isJSDoc {
		return "disallowed docblock comment; remove it or fix the code/API instead", false
	}

	nonEmptyLines := make([]string, 0, len(g.lines))
	for _, l := range g.lines {
		if t := strings.TrimSpace(l); t != "" {
			nonEmptyLines = append(nonEmptyLines, t)
		}
	}
	if len(nonEmptyLines) == 0 {
		return "disallowed empty comment", false
	}

	nonEmpty := nonEmptyLines[0]
	fullText := strings.Join(nonEmptyLines, "\n")
	joined := strings.Join(nonEmptyLines, " ")

	if activePolicy.syntheticPrefixRe.MatchString(nonEmpty) {
		return "disallowed synthetic External(...) prefix; state the external constraint in plain prose", false
	}
	if matchesGoDocNarration(nonEmpty, g.docNames) {
		return "disallowed Go doc comment restating declaration; remove it or fix the API/type instead", false
	}
	if activePolicy.bannerRe.MatchString(fullText) {
		return "disallowed banner/section comment; remove it", false
	}
	if activePolicy.numberedStepRe.MatchString(nonEmpty) {
		return "disallowed numbered step comment; structure the code instead", false
	}
	if activePolicy.jsDocTagRe.MatchString(fullText) {
		return "disallowed doc tag comment; express contracts in types/APIs instead", false
	}
	for _, re := range activePolicy.forbiddenRes {
		if re.MatchString(fullText) {
			return "disallowed hack/TODO/internal-rule comment; fix the code, type, API, or lint rule instead", false
		}
	}
	for _, line := range nonEmptyLines {
		for _, re := range activePolicy.commentedCodeRes {
			if re.MatchString(line) {
				return "disallowed commented-out code; delete it", false
			}
		}
	}
	if len(nonEmptyLines) > activePolicy.maxLines {
		return fmt.Sprintf("comment exceeds %d lines; keep external constraint notes concise", activePolicy.maxLines), false
	}
	if len(strings.Fields(joined)) < activePolicy.minWords {
		return "disallowed short/label comment; remove it or explain a concrete external constraint", false
	}
	if !hasExternalAuthority(joined) {
		return "disallowed comment; remove it, fix the code/API/type/lint rule, or reference the concrete external OS/browser/spec/dependency constraint", false
	}

	return "", true
}

func isLicenseHeader(g commentGroup) bool {
	if g.line > activePolicy.maxLicenseLine {
		return false
	}
	for _, l := range g.lines {
		t := strings.TrimSpace(l)
		if spdxRe.MatchString(t) || licenseHeaderRe.MatchString(t) {
			return true
		}
	}
	return false
}

func firstNonEmpty(lines []string) string {
	for _, l := range lines {
		if t := strings.TrimSpace(l); t != "" {
			return t
		}
	}
	return ""
}

func firstLine(s string) string {
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return s[:idx]
	}
	return s
}

func summarizeSnippet(s string) string {
	s = strings.TrimSpace(firstLine(s))
	if len(s) > 72 {
		return s[:69] + "..."
	}
	return s
}

func stripCommentSyntax(raw, prefix string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, prefix)
	return strings.TrimSpace(s)
}

func splitBlockLines(raw string) []string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "/*")
	s = strings.TrimSuffix(s, "*/")
	parts := strings.Split(s, "\n")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		t := strings.TrimSpace(p)
		t = strings.TrimPrefix(t, "*")
		out = append(out, strings.TrimSpace(t))
	}
	return out
}

type rawToken struct {
	line      int
	col       int
	raw       string
	prefix    string
	isBlock   bool
	isJSDoc   bool
	isShebang bool
}

func groupTokens(srcLines []string, tokens []rawToken, isDirective func(string) bool) []commentGroup {
	var out []commentGroup
	var cur *commentGroup
	lastLine := -10
	lastCol := -1

	flush := func() {
		if cur != nil {
			out = append(out, *cur)
			cur = nil
		}
	}

	for _, tok := range tokens {
		trailing := hasCodeBeforeCol(srcLines, tok.line, tok.col)
		if tok.isShebang {
			flush()
			out = append(out, commentGroup{
				line:      tok.line,
				rawFirst:  tok.raw,
				lines:     []string{tok.raw},
				isShebang: true,
			})
			continue
		}
		if isDirective != nil && isDirective(tok.raw) {
			flush()
			out = append(out, commentGroup{
				line:       tok.line,
				rawFirst:   firstLine(tok.raw),
				lines:      []string{stripCommentSyntax(tok.raw, tok.prefix)},
				isBlock:    tok.isBlock,
				isTrailing: trailing,
			})
			continue
		}
		if tok.isBlock {
			flush()
			var lines []string
			if strings.HasPrefix(tok.raw, "<#") {
				body := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(tok.raw), "<#"), "#>")
				for _, l := range strings.Split(body, "\n") {
					lines = append(lines, strings.TrimSpace(l))
				}
			} else {
				lines = splitBlockLines(tok.raw)
			}
			out = append(out, commentGroup{
				line:       tok.line,
				rawFirst:   firstLine(tok.raw),
				lines:      lines,
				isBlock:    true,
				isJSDoc:    tok.isJSDoc,
				isTrailing: trailing,
			})
			continue
		}
		if trailing {
			flush()
			out = append(out, commentGroup{
				line:       tok.line,
				rawFirst:   tok.raw,
				lines:      []string{stripCommentSyntax(tok.raw, tok.prefix)},
				isTrailing: true,
			})
			continue
		}

		if cur != nil && tok.line == lastLine+1 && tok.col == lastCol {
			cur.lines = append(cur.lines, stripCommentSyntax(tok.raw, tok.prefix))
			lastLine = tok.line
			continue
		}
		flush()
		cur = &commentGroup{
			line:     tok.line,
			rawFirst: tok.raw,
			lines:    []string{stripCommentSyntax(tok.raw, tok.prefix)},
		}
		lastLine = tok.line
		lastCol = tok.col
	}
	flush()
	return out
}

func validateTokens(path, src string, tokens []rawToken, isDirective func(string) bool) []Violation {
	srcLines := strings.Split(src, "\n")
	var out []Violation
	for _, g := range groupTokens(srcLines, tokens, isDirective) {
		if reason, ok := validateGroup(g, isDirective); !ok {
			out = append(out, Violation{
				Path:    path,
				Line:    g.line,
				Reason:  reason,
				Snippet: summarizeSnippet(g.rawFirst),
			})
		}
	}
	return out
}

func checkCLike(path, src string, allowNestedBlock bool) []Violation {
	var tokens []rawToken
	n := len(src)
	line, col := 1, 1
	i := 0

	advance := func(c byte) {
		if c == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}

	if strings.HasPrefix(src, "#!") {
		end := strings.IndexByte(src, '\n')
		if end < 0 {
			end = n
		}
		tokens = append(tokens, rawToken{line: 1, col: 1, raw: src[:end], isShebang: true})
		for ; i < end; i++ {
			advance(src[i])
		}
	}

	for i < n {
		c := src[i]
		if c == 'R' && i+1 < n && src[i+1] == '"' {
			j := i + 2
			for j < n && src[j] != '(' && src[j] != '\n' && j-i < 20 {
				j++
			}
			if j < n && src[j] == '(' {
				delim := ")" + src[i+2:j] + `"`
				endIdx := strings.Index(src[j+1:], delim)
				if endIdx >= 0 {
					target := j + 1 + endIdx + len(delim)
					for ; i < target; i++ {
						advance(src[i])
					}
					continue
				}
			}
		}
		if allowNestedBlock && strings.HasPrefix(src[i:], `"""`) {
			for k := 0; k < 3; k++ {
				advance(src[i])
				i++
			}
			for i < n {
				if src[i] == '\\' && i+1 < n {
					advance(src[i])
					advance(src[i+1])
					i += 2
					continue
				}
				if strings.HasPrefix(src[i:], `"""`) {
					for k := 0; k < 3; k++ {
						advance(src[i])
						i++
					}
					break
				}
				advance(src[i])
				i++
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote := c
			advance(c)
			i++
			for i < n {
				if src[i] == '\\' && i+1 < n {
					advance(src[i])
					advance(src[i+1])
					i += 2
					continue
				}
				ch := src[i]
				advance(ch)
				i++
				if ch == quote || ch == '\n' {
					break
				}
			}
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '/' {
			startLine, startCol, start := line, col, i
			for i < n && src[i] != '\n' {
				advance(src[i])
				i++
			}
			tokens = append(tokens, rawToken{
				line:   startLine,
				col:    startCol,
				raw:    src[start:i],
				prefix: "//",
			})
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '*' {
			startLine, startCol, start := line, col, i
			depth := 1
			advance(src[i])
			advance(src[i+1])
			i += 2
			for i < n && depth > 0 {
				if allowNestedBlock && src[i] == '/' && i+1 < n && src[i+1] == '*' {
					depth++
					advance(src[i])
					advance(src[i+1])
					i += 2
					continue
				}
				if src[i] == '*' && i+1 < n && src[i+1] == '/' {
					depth--
					advance(src[i])
					advance(src[i+1])
					i += 2
					continue
				}
				advance(src[i])
				i++
			}
			raw := src[start:i]
			tokens = append(tokens, rawToken{
				line:    startLine,
				col:     startCol,
				raw:     raw,
				isBlock: true,
				isJSDoc: strings.HasPrefix(raw, "/**") && !strings.HasPrefix(raw, "/**/"),
			})
			continue
		}
		advance(c)
		i++
	}

	return validateTokens(path, src, tokens, isCDirective)
}

func checkHashLineLang(path, src string, _ bool) []Violation {
	var tokens []rawToken
	lines := strings.Split(src, "\n")
	inSingle := false
	inDouble := false
	heredocDelim := ""

	for idx, l := range lines {
		lineNum := idx + 1
		if lineNum == 1 && strings.HasPrefix(l, "#!") {
			tokens = append(tokens, rawToken{line: 1, col: 1, raw: l, isShebang: true})
			continue
		}
		if heredocDelim != "" {
			if strings.TrimLeft(l, "\t") == heredocDelim {
				heredocDelim = ""
			}
			continue
		}

		for i := 0; i < len(l); i++ {
			c := l[i]
			if inSingle {
				if c == '\'' {
					inSingle = false
				}
				continue
			}
			if inDouble {
				if c == '\\' && i+1 < len(l) {
					i++
					continue
				}
				if c == '"' {
					inDouble = false
				}
				continue
			}
			if c == '\\' && i+1 < len(l) {
				i++
				continue
			}
			if c == '\'' {
				inSingle = true
				continue
			}
			if c == '"' {
				inDouble = true
				continue
			}
			if c == '<' && i+1 < len(l) && l[i+1] == '<' && (i+2 >= len(l) || l[i+2] != '<') {
				rest := strings.TrimLeft(l[i+2:], "- \t")
				rest = strings.Trim(rest, `'"`)
				if fields := strings.Fields(rest); len(fields) > 0 {
					cand := strings.Trim(fields[0], `'"`)
					if isSimpleIdent(cand) {
						heredocDelim = cand
					}
				}
				continue
			}
			if c == '#' {
				if i == 0 || isShellCommentBoundary(l[i-1]) {
					tokens = append(tokens, rawToken{
						line:   lineNum,
						col:    i + 1,
						raw:    l[i:],
						prefix: "#",
					})
					break
				}
			}
		}
	}

	return validateTokens(path, src, tokens, isShellDirective)
}

func isSimpleIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func isShellCommentBoundary(prev byte) bool {
	return prev == ' ' || prev == '\t' || prev == ';' || prev == '&' || prev == '|' || prev == '('
}

func checkPython(path, src string) []Violation {
	var tokens []rawToken
	n := len(src)
	line, col := 1, 1
	i := 0
	advance := func(c byte) {
		if c == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}

	if strings.HasPrefix(src, "#!") {
		end := strings.IndexByte(src, '\n')
		if end < 0 {
			end = n
		}
		tokens = append(tokens, rawToken{line: 1, col: 1, raw: src[:end], isShebang: true})
		for ; i < end; i++ {
			advance(src[i])
		}
	}

	for i < n {
		c := src[i]
		if (c == '"' || c == '\'') && i+2 < n && src[i+1] == c && src[i+2] == c {
			q := c
			for k := 0; k < 3; k++ {
				advance(src[i])
				i++
			}
			for i < n {
				if src[i] == '\\' && i+1 < n {
					advance(src[i])
					advance(src[i+1])
					i += 2
					continue
				}
				if i+2 < n && src[i] == q && src[i+1] == q && src[i+2] == q {
					for k := 0; k < 3; k++ {
						advance(src[i])
						i++
					}
					break
				}
				advance(src[i])
				i++
			}
			continue
		}
		if c == '"' || c == '\'' {
			q := c
			advance(c)
			i++
			for i < n {
				if src[i] == '\\' && i+1 < n {
					advance(src[i])
					advance(src[i+1])
					i += 2
					continue
				}
				ch := src[i]
				advance(ch)
				i++
				if ch == q || ch == '\n' {
					break
				}
			}
			continue
		}
		if c == '#' {
			startLine, startCol, start := line, col, i
			for i < n && src[i] != '\n' {
				advance(src[i])
				i++
			}
			tokens = append(tokens, rawToken{
				line:   startLine,
				col:    startCol,
				raw:    src[start:i],
				prefix: "#",
			})
			continue
		}
		advance(c)
		i++
	}

	return validateTokens(path, src, tokens, isShellDirective)
}

func checkPowerShell(path, src string) []Violation {
	var tokens []rawToken
	n := len(src)
	line, col := 1, 1
	i := 0
	advance := func(c byte) {
		if c == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}

	for i < n {
		c := src[i]
		if c == '@' && i+1 < n && (src[i+1] == '\'' || src[i+1] == '"') {
			q := src[i+1]
			advance(c)
			advance(q)
			i += 2
			endSeq := "\n" + string(q) + "@"
			if idx := strings.Index(src[i:], endSeq); idx >= 0 {
				target := i + idx + len(endSeq)
				for ; i < target; i++ {
					advance(src[i])
				}
				continue
			}
		}
		if c == '\'' {
			advance(c)
			i++
			for i < n {
				if src[i] == '\'' {
					advance(src[i])
					i++
					if i < n && src[i] == '\'' {
						advance(src[i])
						i++
						continue
					}
					break
				}
				advance(src[i])
				i++
			}
			continue
		}
		if c == '"' {
			advance(c)
			i++
			for i < n {
				if src[i] == '`' && i+1 < n {
					advance(src[i])
					advance(src[i+1])
					i += 2
					continue
				}
				ch := src[i]
				advance(ch)
				i++
				if ch == '"' {
					break
				}
			}
			continue
		}
		if c == '<' && i+1 < n && src[i+1] == '#' {
			startLine, startCol, start := line, col, i
			advance(src[i])
			advance(src[i+1])
			i += 2
			for i < n {
				if src[i] == '#' && i+1 < n && src[i+1] == '>' {
					advance(src[i])
					advance(src[i+1])
					i += 2
					break
				}
				advance(src[i])
				i++
			}
			tokens = append(tokens, rawToken{
				line:    startLine,
				col:     startCol,
				raw:     src[start:i],
				isBlock: true,
			})
			continue
		}
		if c == '#' {
			startLine, startCol, start := line, col, i
			for i < n && src[i] != '\n' {
				advance(src[i])
				i++
			}
			tokens = append(tokens, rawToken{
				line:   startLine,
				col:    startCol,
				raw:    src[start:i],
				prefix: "#",
			})
			continue
		}
		advance(c)
		i++
	}

	return validateTokens(path, src, tokens, isShellDirective)
}

func checkSQL(path, src string) []Violation {
	var tokens []rawToken
	n := len(src)
	line, col := 1, 1
	i := 0
	advance := func(c byte) {
		if c == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}

	for i < n {
		c := src[i]
		if c == '\'' || c == '"' {
			q := c
			advance(c)
			i++
			for i < n {
				if src[i] == q {
					advance(src[i])
					i++
					if i < n && src[i] == q {
						advance(src[i])
						i++
						continue
					}
					break
				}
				advance(src[i])
				i++
			}
			continue
		}
		if c == '-' && i+1 < n && src[i+1] == '-' {
			startLine, startCol, start := line, col, i
			for i < n && src[i] != '\n' {
				advance(src[i])
				i++
			}
			tokens = append(tokens, rawToken{
				line:   startLine,
				col:    startCol,
				raw:    src[start:i],
				prefix: "--",
			})
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '*' {
			startLine, startCol, start := line, col, i
			advance(src[i])
			advance(src[i+1])
			i += 2
			for i < n {
				if src[i] == '*' && i+1 < n && src[i+1] == '/' {
					advance(src[i])
					advance(src[i+1])
					i += 2
					break
				}
				advance(src[i])
				i++
			}
			tokens = append(tokens, rawToken{
				line:    startLine,
				col:     startCol,
				raw:     src[start:i],
				isBlock: true,
			})
			continue
		}
		advance(c)
		i++
	}

	return validateTokens(path, src, tokens, nil)
}

func checkNSI(path, src string) []Violation {
	var tokens []rawToken
	lines := strings.Split(src, "\n")
	for idx, l := range lines {
		lineNum := idx + 1
		inQuote := byte(0)
		for i := 0; i < len(l); i++ {
			c := l[i]
			if inQuote != 0 {
				if c == '$' && i+1 < len(l) {
					i++
					continue
				}
				if c == inQuote {
					inQuote = 0
				}
				continue
			}
			if c == '"' || c == '\'' || c == '`' {
				inQuote = c
				continue
			}
			if (c == ';' || c == '#') && (i == 0 || l[i-1] == ' ' || l[i-1] == '\t') {
				tokens = append(tokens, rawToken{
					line:   lineNum,
					col:    i + 1,
					raw:    l[i:],
					prefix: string(c),
				})
				break
			}
		}
	}
	return validateTokens(path, src, tokens, nil)
}
