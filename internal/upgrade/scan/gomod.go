package scan

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
)

func (e *engine) gomodFiles() {
	if len(e.gomodNotes) == 0 {
		return
	}
	e.gomodMatchers(e.moduleRoot)
	fs.WalkDir(e.appFS, ".", func(rel string, entry fs.DirEntry, err error) error {
		if err != nil {
			e.noteUnscanned(rel, "unreadable: "+err.Error())
			return nil
		}
		if entry.IsDir() {
			if rel != "." && nestedModuleSkip(entry.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Name() == "go.mod" {
			directory := filepath.Join(e.root, filepath.FromSlash(path.Dir(rel)))
			if directory != e.moduleRoot {
				e.gomodMatchers(directory)
			}
		}
		return nil
	})
}

func (e *engine) gomodMatchers(moduleRoot string) {
	if len(e.gomodNotes) == 0 {
		return
	}
	rel := "go.mod"
	if rp, err := filepath.Rel(e.root, moduleRoot); err == nil && rp != "." {
		rel = path.Join(filepath.ToSlash(rp), "go.mod")
	}
	r, err := os.OpenRoot(moduleRoot)
	if err != nil {
		e.noteUnscanned(rel, "unreadable: "+err.Error())
		return
	}
	defer r.Close()
	data, err := r.ReadFile("go.mod")
	if err != nil {
		e.noteUnscanned(rel, "unreadable: "+err.Error())
		return
	}
	f, err := modfile.Parse("go.mod", data, nil)
	if err != nil {
		e.noteUnscanned(rel, "did not parse: "+err.Error())
		return
	}
	version, line := "1.16", 1
	if f.Go != nil {
		version = f.Go.Version
		if f.Go.Syntax != nil {
			line = f.Go.Syntax.Start.Line
		}
	}
	for _, n := range e.gomodNotes {
		below := n.Find.GoMod.GoBelow
		if !goVersionLess(version, below) {
			continue
		}
		e.add(n, Hit{File: rel, Line: line, Why: "gomod go " + version + " < " + below})
	}
}

func goVersionLess(a, b string) bool {
	va, aok := normalizeGoVersion(a)
	vb, bok := normalizeGoVersion(b)
	if !aok || !bok {
		return false
	}
	return semver.Compare(va, vb) < 0
}

func goPrerelease(s string) (string, string, bool) {
	for _, tag := range []string{"alpha", "beta", "rc"} {
		i := strings.LastIndex(s, tag)
		if i <= 0 {
			continue
		}
		n := s[i+len(tag):]
		if !allDigits(n) {
			return "", "", false
		}
		return s[:i], tag + "." + n, true
	}
	return s, "", true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func normalizeGoVersion(s string) (string, bool) {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "go"), "v")
	s, pre, ok := goPrerelease(s)
	if !ok {
		return "", false
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 || (pre != "" && len(parts) != 2) {
		return "", false
	}
	bare := len(parts) == 2 && pre == ""
	for len(parts) < 3 {
		parts = append(parts, "0")
	}
	for _, p := range parts {
		if !allDigits(p) {
			return "", false
		}
	}
	v := "v" + strings.Join(parts, ".")
	switch {
	case pre != "":
		v += "-" + pre
	case bare:
		v += "-0"
	}
	return v, true
}
