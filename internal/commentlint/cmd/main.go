package main

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/itsarvinddev/tailconnect/internal/commentlint"
)

var skippedDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"dist":         true,
	"bin":          true,
	".next":        true,
	".agents":      true,
}

func main() {
	paths, err := collectTargets(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "commentlint: %v\n", err)
		os.Exit(2)
	}

	var violations []commentlint.Violation
	for _, p := range paths {
		if !commentlint.SupportedPath(p) {
			continue
		}
		vs, err := commentlint.CheckFile(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "commentlint: %s: %v\n", p, err)
			os.Exit(2)
		}
		violations = append(violations, vs...)
	}

	if len(violations) > 0 {
		for _, v := range violations {
			fmt.Fprintln(os.Stderr, v.String())
		}
		fmt.Fprintf(os.Stderr, "commentlint: found %d disallowed comment(s)\n", len(violations))
		os.Exit(1)
	}
}

func collectTargets(args []string) ([]string, error) {
	if len(args) == 0 {
		if tracked, err := gitTrackedFiles(); err == nil {
			return tracked, nil
		}
		args = []string{"."}
	}

	seen := map[string]bool{}
	var out []string
	for _, arg := range args {
		info, err := os.Stat(arg)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			clean := filepath.Clean(arg)
			if !seen[clean] {
				seen[clean] = true
				out = append(out, clean)
			}
			continue
		}
		err = filepath.WalkDir(arg, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if skippedDirs[d.Name()] && p != arg {
					return filepath.SkipDir
				}
				return nil
			}
			clean := filepath.Clean(p)
			if !seen[clean] {
				seen[clean] = true
				out = append(out, clean)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(out)
	return out, nil
}

func gitTrackedFiles() ([]string, error) {
	out, err := exec.Command("git", "ls-files", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	seen := map[string]bool{}
	var files []string
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" || seen[l] || hasSkippedDir(l) {
			continue
		}
		if _, err := os.Stat(l); err != nil {
			continue
		}
		seen[l] = true
		files = append(files, l)
	}
	sort.Strings(files)
	return files, nil
}

func hasSkippedDir(p string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if skippedDirs[seg] {
			return true
		}
	}
	return false
}
