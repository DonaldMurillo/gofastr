package primitives

import (
	"bytes"
	"go/scanner"
	"go/token"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// LintProse checks project-wide limits when no package or owned file needs review.
func (c *Registry) LintProse(changed []string) []Finding {
	kinds := map[string]bool{}
	for _, file := range changed {
		if file == "AGENTS.md" {
			kinds[KindMaxAgentsLines] = true
		}
		switch {
		case strings.HasSuffix(file, ".go"):
			kinds[KindMaxGoCommentPercent] = true
			kinds[KindMaxGoCommentLines] = true
			kinds[KindMaxGoInternalCommentLines] = true
			kinds[KindMaxGoDocCommentLines] = true
		case strings.HasSuffix(strings.ToLower(file), ".md"):
			kinds[KindMaxMarkdownFiles] = true
		}
		if ad := adapterForPath(c.languages, file); ad != nil && ad.Name() != "go" {
			kinds[KindMaxSourceCommentLines] = true
			kinds[KindMaxSourceTestCommentLines] = true
		}
	}
	if len(kinds) == 0 {
		return nil
	}
	l := c.newLinter()
	for _, p := range c.Primitives {
		l.proseLimits(p, p.File, p.Invariants, kinds)
	}
	for _, ns := range c.NorthStars {
		l.proseLimits(nil, ns.File, ns.Invariants, kinds)
	}
	return l.out
}

func (l *linter) proseLimits(p *Primitive, file string, invs []Invariant, kinds map[string]bool) {
	l.file = file
	for _, inv := range invs {
		for _, e := range inv.EnforcedBy {
			switch {
			case !kinds[e.Kind]:
			case isSourceCommentKind(e.Kind):
				l.sourceCommentLimit(e, p, inv)
			default:
				l.enforcer(e)
			}
		}
	}
}

func (l *linter) countLimit(e Enforcer) (int, bool) {
	limit, err := strconv.Atoi(e.Ref)
	if err != nil || limit < 0 {
		l.errf(e.Line, "%s must be a non-negative integer", e.Kind)
		return 0, false
	}
	return limit, true
}

func guideLineCount(guide []byte) int {
	lines := strings.Count(string(guide), "\n")
	if len(guide) > 0 && guide[len(guide)-1] != '\n' {
		lines++
	}
	return lines
}

func (l *linter) agentsLimit(e Enforcer) {
	limit, ok := l.countLimit(e)
	if !ok {
		return
	}
	data, err := fs.ReadFile(l.c.fsys, "AGENTS.md")
	if err != nil {
		l.errf(e.Line, "cannot read AGENTS.md: %v", err)
	} else if lines := guideLineCount(data); lines > limit {
		l.errf(e.Line, "AGENTS.md has %d lines (limit %d). Move rules into primitives/.", lines, limit)
	}
}

func (l *linter) markdownLimit(e Enforcer) {
	limit, ok := l.countLimit(e)
	if !ok {
		return
	}
	files, err := l.markdown()
	if err != nil {
		l.errf(e.Line, "cannot count Markdown files: %v", err)
		return
	}
	if len(files) > limit {
		l.errf(e.Line, "found %d Markdown files (limit %d). Reuse existing docs and put rules in primitives/. Files include %q", len(files), limit, files[:min(len(files), 8)])
	}
}

func (l *linter) commentLimit(e Enforcer) {
	limit, err := strconv.Atoi(e.Ref)
	if err != nil || limit < 0 || limit > 100 {
		l.errf(e.Line, "%s must be an integer from 0 to 100", e.Kind)
		return
	}
	lines, err := l.goLines()
	if err != nil {
		l.errf(e.Line, "cannot count Go comments: %v", err)
		return
	}
	comments, total := lines.codeComments+lines.testComments, lines.codeLines+lines.testLines
	if comments*100 > limit*total {
		l.errf(e.Line, "Go comments take %d/%d nonblank lines, over %d%%. Keep API docs and directives, move rules and decisions into primitives/.", comments, total, limit)
	}
}

func skipSourceDir(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") ||
		name == "testdata" || name == "node_modules"
}

func skipProseDir(name string) bool {
	return skipSourceDir(name) || name == "vendor" || name == "dist"
}

func markdownFiles(fsys fs.FS, omit ...string) ([]string, error) {
	var files []string
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != "." && (skipProseDir(d.Name()) || slices.Contains(omit, path)) {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			files = append(files, path)
		}
		return nil
	})
	return files, err
}

type goLineCounts struct {
	codeComments, codeLines int
	testComments, testLines int
	testFiles               int
}

func countGoLines(fsys fs.FS, directivePrefixes ...string) (goLineCounts, error) {
	var lines goLineCounts
	err := walkGoProse(fsys, func(path string) error {
		c, n, err := scanGoFileComments(fsys, path, directivePrefixes)
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, "_test.go") {
			if n > 0 {
				lines.testFiles++
			}
			lines.testComments += c
			lines.testLines += n
		} else {
			lines.codeComments += c
			lines.codeLines += n
		}
		return nil
	})
	return lines, err
}

func walkGoProse(fsys fs.FS, visit func(string) error) error {
	return fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != "." && skipProseDir(d.Name()) {
			return fs.SkipDir
		}
		if d.Type().IsRegular() && strings.HasSuffix(d.Name(), ".go") {
			return visit(path)
		}
		return nil
	})
}

var (
	genGoHeader = regexp.MustCompile(`^// Code generated .* DO NOT EDIT\.$|^//gofastr:generated(\s|$)`)
	goDirective = regexp.MustCompile(`^//(go:|gofastr:|nolint|line |export | ?\+build)`)
)

func isDirectiveComment(text string, extra []string) bool {
	if goDirective.MatchString(text) {
		return true
	}
	for _, p := range extra {
		if validDirectivePrefix(p) && strings.HasPrefix(text, p) {
			return true
		}
	}
	return false
}

func generatedSource(data []byte) bool {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	file := token.NewFileSet().AddFile("", -1, len(data))
	var s scanner.Scanner
	s.Init(file, data, nil, scanner.ScanComments)
	for {
		pos, kind, text := s.Scan()
		if kind != token.COMMENT {
			return false
		}
		if genGoHeader.MatchString(text) && file.PositionFor(pos, false).Column == 1 {
			return true
		}
	}
}

func scanGoFileComments(fsys fs.FS, path string, directivePrefixes []string) (comments, total int, err error) {
	data, err := fs.ReadFile(fsys, path)
	if err != nil || generatedSource(data) {
		return 0, 0, err
	}
	for raw := range bytes.Lines(data) {
		line := bytes.TrimLeft(raw, " \t\r\n")
		if len(line) == 0 {
			continue
		}
		total++
		if bytes.HasPrefix(line, []byte("//")) && !isDirectiveComment(string(line), directivePrefixes) {
			comments++
		}
	}
	return comments, total, nil
}
