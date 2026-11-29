// Package allow drops a repo analyzer's diagnostic on a line covered by
// a `//gofastr:allow(<analyzer>) <why>` marker: a trailing or inline
// marker covers its own line, and one alone on its line covers the next
// non-blank line too. A marker with no reason silences nothing.
package allow

import (
	"bytes"
	"go/token"
	"os"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/names"
	"golang.org/x/tools/go/analysis"
)

// Guard rewrites a's Run, in place, so diagnostics on an allowed line
// are dropped, and returns a.
func Guard(a *analysis.Analyzer) *analysis.Analyzer {
	orig := a.Run
	name := a.Name
	a.Run = func(pass *analysis.Pass) (any, error) {
		allowed := collect(pass, name)
		if len(allowed) == 0 {
			return orig(pass)
		}
		report := pass.Report
		pass.Report = func(d analysis.Diagnostic) {
			p := pass.Fset.Position(d.Pos)
			if allowed[lineKey{p.Filename, p.Line}] {
				return
			}
			report(d)
		}
		return orig(pass)
	}
	return a
}

type lineKey struct {
	file string
	line int
}

// Allowed reports whether pos sits on a line a marker naming name
// covers, for an analyzer whose marked site exports a fact instead of
// reporting.
func Allowed(pass *analysis.Pass, name string) func(token.Pos) bool {
	allowed := collect(pass, name)
	return func(pos token.Pos) bool {
		p := pass.Fset.Position(pos)
		return allowed[lineKey{p.Filename, p.Line}]
	}
}

func collect(pass *analysis.Pass, name string) map[lineKey]bool {
	out := map[lineKey]bool{}
	for _, f := range pass.Files {
		var src []byte
		for _, cg := range f.Comments {
			for _, c := range cg.List {
				m, ok := names.ParseMarker(c.Text)
				if !ok || m.File || m.Reason == "" || !slices.Contains(m.Rules, name) {
					continue
				}
				pos := pass.Fset.Position(c.Pos())
				end := pass.Fset.Position(c.End())
				out[lineKey{pos.Filename, pos.Line}] = true
				if src == nil {
					src = readFile(pass, pos.Filename)
				}
				if standsAlone(src, pos, end) {
					out[lineKey{end.Filename, nextCodeLine(src, end)}] = true
				}
			}
		}
	}
	return out
}

func nextCodeLine(src []byte, end token.Position) int {
	line := end.Line
	rest := src[min(end.Offset, len(src)):]
	if i := bytes.IndexByte(rest, '\n'); i >= 0 {
		rest = rest[i+1:]
	} else {
		return line + 1
	}
	for len(rest) > 0 {
		line++
		next, after, _ := bytes.Cut(rest, []byte("\n"))
		if len(bytes.TrimSpace(next)) > 0 {
			return line
		}
		rest = after
	}
	return end.Line + 1
}

func readFile(pass *analysis.Pass, name string) []byte {
	if pass.ReadFile != nil {
		if b, err := pass.ReadFile(name); err == nil {
			return b
		}
	}
	b, _ := os.ReadFile(name)
	return b
}

func standsAlone(src []byte, pos, end token.Position) bool {
	if pos.Offset > len(src) || end.Offset > len(src) {
		return false
	}
	start := pos.Offset
	for start > 0 && src[start-1] != '\n' {
		start--
	}
	if strings.TrimSpace(string(src[start:pos.Offset])) != "" {
		return false
	}
	stop := end.Offset
	for stop < len(src) && src[stop] != '\n' {
		stop++
	}
	return strings.TrimSpace(string(src[end.Offset:stop])) == ""
}

// Names lists the registered repo analyzers, from internal/analyzers/names.
var Names = names.Analyzers

// Known reports whether name is a registered repo analyzer.
func Known(name string) bool { return names.Known(name) }
