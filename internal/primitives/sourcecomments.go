package primitives

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

type sourceFileComments struct {
	lines, first int
}

var (
	genSourceHeader = regexp.MustCompile(`(?i)@generated\b|\bgenerated\b.*\bdo not (edit|modify|make direct changes)\b|\bdo not (edit|modify)\b.*\bgenerated\b`)
	sourceDirective = map[string]*regexp.Regexp{
		"js":     regexp.MustCompile(`^(eslint-(disable|enable|env)|@ts-(expect-error|ignore|nocheck|check)\b|prettier-ignore|biome-ignore|oxlint-(disable|enable)|deno-(lint|fmt)-ignore|(v8|c8|istanbul) ignore|@(vitest|jest)-environment\b|@vite-ignore|webpack[A-Z]\w*:|turbopackIgnore:|@?__(PURE|NO_SIDE_EFFECTS)__|<(reference|amd-module|amd-dependency) |@jsx(ImportSource|Runtime|Frag)?\b|@? ?sourceMappingURL=)`),
		"python": regexp.MustCompile(`^(type:|noqa\b|pragma:|pylint:|mypy:|ruff:|fmt:|isort:|pyright:|nosec\b|-\*- coding|(en)?coding[:=])`),
	}
)

var blockDirective = regexp.MustCompile(`^(eslint|globals?|exported)\s`)

func isSourceCommentKind(kind string) bool {
	return kind == KindMaxSourceCommentLines || kind == KindMaxSourceTestCommentLines
}

func (l *linter) sourceCommentLimit(e Enforcer, p *Primitive, inv Invariant) {
	limit, ok := l.countLimit(e)
	if !ok {
		return
	}
	tests, what := e.Kind == KindMaxSourceTestCommentLines, "source"
	if tests {
		what = "test"
	}
	total, first := 0, ""
	for _, file := range l.sourceCommentScope(e, p, inv) {
		ad := l.sourceAdapter(file)
		if ad == nil || ad.IsTestFile(file) != tests {
			continue
		}
		data, err := fs.ReadFile(l.c.fsys, file)
		if err != nil {
			l.errf(e.Line, "cannot count comments in %s: %v", file, err)
			continue
		}
		counts := countSourceComments(data, ad.BlankComments(file, data), ad.Name(), l.c.config.directivePrefixes)
		if total == 0 && counts.lines > 0 {
			first = fmt.Sprintf("%s:%d", file, counts.first)
		}
		total += counts.lines
	}
	if total > limit {
		l.errf(e.Line, "too many comment lines in %s files (%d > %d), starting at %s. Put project rules in primitives/.", what, total, limit, first)
	}
}

func (l *linter) sourceAdapter(file string) LanguageAdapter {
	ad := adapterForPath(l.c.languages, file)
	if ad == nil || ad.Name() == "go" {
		return nil
	}
	return ad
}

func (l *linter) sourceCommentScope(e Enforcer, p *Primitive, inv Invariant) []string {
	seen := map[string]bool{}
	visit := func(file string) {
		if dir := path.Dir(file); dir == "." || !slices.ContainsFunc(strings.Split(dir, "/"), skipOwnedDir) {
			seen[file] = true
		}
	}
	if p == nil {
		l.visitOwnedSource(e, visit)
	}
	for _, entry := range defaultCheckScope(p, inv) {
		files, err := l.expand(entry)
		if err != nil {
			l.errf(e.Line, "cannot read %q: %v", entry, err)
		}
		for _, file := range files {
			visit(file)
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

func (l *linter) visitOwnedSource(e Enforcer, visit func(string)) {
	if len(l.c.config.ownedSource) == 0 {
		l.errf(e.Line, "%s on a north star counts the files below owned_source, and the project settings name none", e.Kind)
	}
	isSource := func(file string) bool { return l.sourceAdapter(file) != nil }
	for _, ref := range l.c.config.ownedSource {
		if err := walkSources(l.c.fsys, ref.Value, skipOwnedDir, isSource, visit); err != nil && !errors.Is(err, errNoSource) {
			l.errf(e.Line, "cannot scan owned_source %q: %v", ref.Value, err)
		}
	}
}

func countSourceComments(src, blank []byte, lang string, prefixes []string) sourceFileComments {
	const bom = "\xef\xbb\xbf"
	lines := bytes.Split(bytes.TrimPrefix(src, []byte(bom)), []byte("\n"))
	blanked := bytes.Split(bytes.TrimPrefix(blank, []byte(bom)), []byte("\n"))
	if len(blanked) != len(lines) || generatedSourceHeader(lines, blanked) {
		return sourceFileComments{}
	}
	var counts sourceFileComments
	scan := directiveScan{directive: sourceDirective[lang], prefixes: prefixes, nested: lang == "rust"}
	for i, line := range lines {
		if !scan.counts(line, blanked[i], i == 0) {
			continue
		}
		if counts.lines == 0 {
			counts.first = i + 1
		}
		counts.lines++
	}
	return counts
}

type directiveScan struct {
	directive        *regexp.Regexp
	prefixes         []string
	nested           bool
	blockDepth       int
	blockIsDirective bool
}

func (s *directiveScan) counts(line, blanked []byte, first bool) bool {
	counted := false
	for at := 0; ; {
		start := commentFrom(line, blanked, at)
		if start < 0 {
			return counted
		}
		if s.blockDepth == 0 {
			text := string(line[start:])
			directive := first && start == 0 && strings.HasPrefix(text, "#!") || s.isDirective(text)
			if !strings.HasPrefix(text, "/*") {
				return counted || !directive
			}
			s.blockDepth, s.blockIsDirective = 1, directive
			start += 2
		}
		counted = counted || !s.blockIsDirective
		at, s.blockDepth = scanBlockComment(line, start, s.blockDepth, s.nested)
	}
}

func commentFrom(line, blanked []byte, at int) int {
	for i := at; i < len(line); i++ {
		if (i >= len(blanked) || line[i] != blanked[i]) && !unicode.IsSpace(rune(line[i])) {
			return i
		}
	}
	return -1
}

func (s *directiveScan) isDirective(text string) bool {
	if slices.ContainsFunc(s.prefixes, func(p string) bool { return strings.HasPrefix(text, p) }) {
		return true
	}
	body := strings.TrimLeft(text, "/*#! \t")
	if strings.HasPrefix(text, "/*") && s.directive != nil && blockDirective.MatchString(body) {
		return true
	}
	return s.directive != nil && s.directive.MatchString(body)
}

func generatedSourceHeader(lines, blanked [][]byte) bool {
	var head []string
	for i, line := range lines {
		switch {
		case len(bytes.TrimSpace(line)) == 0 || i == 0 && bytes.HasPrefix(line, []byte("#!")):
			continue
		case len(bytes.TrimSpace(blanked[i])) != 0:
			return genSourceHeader.MatchString(strings.Join(head, " "))
		}
		head = append(head, string(line))
	}
	return genSourceHeader.MatchString(strings.Join(head, " "))
}
