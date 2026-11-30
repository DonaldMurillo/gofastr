package scan

import (
	"github.com/DonaldMurillo/gofastr/internal/bom"
	"path"
	"strings"
)

const minifiedLineBytes = 1000

func (e *engine) textFile(rel string, read func() ([]byte, bool)) {
	if len(e.textWants) == 0 || strings.HasSuffix(rel, ".go") || isMinifiedName(rel) {
		return
	}
	var wants []textWant
	for _, w := range e.textWants {
		if matchGlob(w.tm.Glob, rel) {
			wants = append(wants, w)
		}
	}
	if len(wants) == 0 {
		return
	}
	src, ok := read()
	if !ok {
		return
	}
	skipLong := isScriptName(rel)
	src = bom.TrimBytes(src)
	for i, line := range strings.Split(string(src), "\n") {
		if skipLong && len(line) > minifiedLineBytes {
			continue
		}
		for _, w := range wants {
			if w.tm.Match.MatchString(line) {
				e.add(w.n, Hit{File: rel, Line: i + 1, Col: 1, Why: "text " + w.tm.Match.String()})
			}
		}
	}
}

func isScriptName(rel string) bool {
	switch path.Ext(rel) {
	case ".js", ".mjs", ".cjs":
		return true
	}
	return false
}

func isMinifiedName(rel string) bool {
	if !isScriptName(rel) {
		return false
	}
	base := path.Base(rel)
	return strings.HasSuffix(strings.TrimSuffix(base, path.Ext(base)), ".min")
}

func matchGlob(pattern, name string) bool {
	return globSegments(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func globSegments(pat, name []string) bool {
	if len(pat) == 0 {
		return len(name) == 0
	}
	if pat[0] == "**" {
		for i := range len(name) + 1 {
			if globSegments(pat[1:], name[i:]) {
				return true
			}
		}
		return false
	}
	if len(name) == 0 {
		return false
	}
	if ok, err := path.Match(pat[0], name[0]); err != nil || !ok {
		return false
	}
	return globSegments(pat[1:], name[1:])
}
