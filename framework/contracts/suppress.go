package contracts

import (
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/ownstyle"
	"github.com/DonaldMurillo/gofastr/core/bom"
	"github.com/DonaldMurillo/gofastr/framework/contracts/internal/codetext"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/names"
)

type suppression struct {
	File       string
	Comment    codetext.Comment
	EndComment *codetext.Comment
	Directive  string
	Scope      int
	ScopeEnd   int
	IsFile     bool
	Rules      []string
	Reason     string
	used       bool
}

func (s *suppression) covers(rule Rule, line int) bool {
	if !s.IsFile && (line < s.Scope || line > s.ScopeEnd) {
		return false
	}
	for _, want := range s.Rules {
		if strings.EqualFold(want, rule.ID) || strings.EqualFold(want, rule.Slug) {
			return true
		}
	}
	return false
}

type suppressionSet struct {
	byFile map[string][]*suppression
	issues []Diagnostic
}

type openRange struct {
	sup      *suppression
	rawRules []string
	line     int
}

func collectSuppressions(p *Pass) *suppressionSet {
	set := &suppressionSet{byFile: map[string][]*suppression{}}
	for _, f := range p.files {
		body, ok := p.Source(f.Rel)
		if !ok {
			continue
		}
		set.collectFile(p, f, string(body))
	}
	return set
}

func (s *suppressionSet) collectFile(p *Pass, f SourceFile, source string) {
	var open []*openRange
	for _, c := range commentRanges(p, f, source) {
		marker, ok := names.ParseMarker(c.Text)
		if !ok {
			continue
		}
		switch {
		case marker.Begin:
			open = s.handleBegin(p, f, c, marker, open)
		case marker.End:
			open = s.handleEnd(p, f, c, marker, open)
		default:
			s.handleSingle(p, f, source, c, marker)
		}
	}
	for _, o := range open {
		if o.sup == nil {
			continue
		}
		s.issues = append(s.issues, Diagnostic{
			RuleID: RuleSuppressionMalformed, File: f.Rel, Line: o.line,
			Message: fmt.Sprintf("`//gofastr:allow-begin(%s)` is never closed by `//gofastr:allow-end`", strings.Join(o.rawRules, ",")),
			Snippet: p.Line(f.Rel, o.line),
		})
	}
}

func (s *suppressionSet) handleSingle(p *Pass, f SourceFile, source string, c codetext.Comment, marker names.Marker) {
	sup := &suppression{
		File:      f.Rel,
		Comment:   c,
		Directive: marker.DirectiveName(),
		IsFile:    marker.File,
		Reason:    marker.Reason,
	}
	if !s.validateMarker(p, sup, marker) {
		return
	}
	if len(sup.Rules) == 0 {
		return
	}
	if !assignSingleScope(p, f, source, c, marker, sup) {
		s.issues = append(s.issues, Diagnostic{
			RuleID: RuleSuppressionMalformed, File: f.Rel, Line: c.Line,
			Message: fmt.Sprintf("`//gofastr:allow-block(%s)` must precede or sit on a Go declaration or block; use `//gofastr:allow-begin` / `//gofastr:allow-end` for arbitrary line ranges", strings.Join(marker.Rules, ",")),
			Snippet: p.Line(f.Rel, c.Line),
		})
		return
	}
	s.byFile[sup.File] = append(s.byFile[sup.File], sup)
}

func (s *suppressionSet) handleBegin(p *Pass, f SourceFile, c codetext.Comment, marker names.Marker, open []*openRange) []*openRange {
	sup := &suppression{
		File:      f.Rel,
		Comment:   c,
		Directive: marker.DirectiveName(),
		Scope:     c.Line,
		Reason:    marker.Reason,
	}
	if !s.validateMarker(p, sup, marker) {
		return append(open, &openRange{rawRules: marker.Rules, line: c.Line})
	}
	return append(open, &openRange{sup: sup, rawRules: marker.Rules, line: c.Line})
}

func (s *suppressionSet) handleEnd(p *Pass, f SourceFile, c codetext.Comment, marker names.Marker, open []*openRange) []*openRange {
	idx := matchOpenRange(open, marker.Rules)
	if idx < 0 {
		msg := "`//gofastr:allow-end` has no matching `//gofastr:allow-begin`"
		if len(marker.Rules) > 0 {
			msg = fmt.Sprintf("`//gofastr:allow-end(%s)` has no matching `//gofastr:allow-begin`", strings.Join(marker.Rules, ","))
		}
		s.issues = append(s.issues, Diagnostic{
			RuleID: RuleSuppressionMalformed, File: f.Rel, Line: c.Line,
			Message: msg,
			Snippet: p.Line(f.Rel, c.Line),
		})
		return open
	}
	matched := open[idx]
	open = append(open[:idx], open[idx+1:]...)
	if matched.sup != nil && len(matched.sup.Rules) > 0 {
		endCopy := c
		matched.sup.ScopeEnd = c.Line
		matched.sup.EndComment = &endCopy
		s.byFile[f.Rel] = append(s.byFile[f.Rel], matched.sup)
	}
	return open
}

func matchOpenRange(open []*openRange, endRules []string) int {
	if len(open) == 0 {
		return -1
	}
	if len(endRules) == 0 {
		return len(open) - 1
	}
	for i := len(open) - 1; i >= 0; i-- {
		if sameRuleSet(open[i].rawRules, endRules) {
			return i
		}
	}
	return -1
}

func sameRuleSet(a, b []string) bool {
	return maps.Equal(canonicalRuleSet(a), canonicalRuleSet(b))
}

func canonicalRuleSet(rules []string) map[string]bool {
	out := make(map[string]bool, len(rules))
	for _, r := range rules {
		if rule, ok := LookupRule(r); ok {
			out[rule.ID] = true
		} else {
			out[strings.ToLower(r)] = true
		}
	}
	return out
}

func assignSingleScope(p *Pass, f SourceFile, source string, c codetext.Comment, marker names.Marker, sup *suppression) bool {
	if sup.IsFile {
		return true
	}
	sup.Scope = c.Line
	scopeLine := scopeLineFor(source, c)
	if marker.Block {
		if f.IsCSS || f.IsScript {
			return false
		}
		end, ok := blockScopeEndFor(p, f.Rel, c.Line, scopeLine)
		if !ok {
			return false
		}
		sup.ScopeEnd = end
		return true
	}
	if f.IsCSS {
		sup.ScopeEnd = ownstyle.CSSWaiverScopeEnd(source, c.Start, c.End, c.Line)
		return true
	}
	sup.ScopeEnd = scopeEndFor(p, f.Rel, c.Line, scopeLine)
	return true
}

func commentRanges(p *Pass, f SourceFile, source string) []codetext.Comment {
	if file, ok := p.AST(f.Rel); ok {
		var out []codetext.Comment
		fset := p.FileSet()
		for _, group := range file.Comments {
			for _, c := range group.List {
				if !strings.Contains(c.Text, "gofastr:allow") {
					continue
				}
				pos := fset.PositionFor(c.Pos(), false)
				end := pos.Offset + goCommentLen(source[pos.Offset:])
				out = append(out, codetext.Comment{
					Line: pos.Line, Text: source[pos.Offset:end], Start: pos.Offset, End: end,
				})
			}
		}
		return out
	}
	if !strings.Contains(source, "gofastr:allow") {
		return nil
	}
	if !f.IsCSS {
		return codetext.Comments(source, f.IsScript)
	}
	var out []codetext.Comment
	bomLen := len(source) - len(bom.Trim(source))
	for _, tok := range ownstyle.Tokenize(source) {
		if tok.Type == ownstyle.TokenComment {
			out = append(out, codetext.Comment{
				Line: tok.Line, Text: tok.Text, Start: tok.Start + bomLen, End: tok.End + bomLen,
			})
		}
	}
	return out
}

func goCommentLen(source string) int {
	if strings.HasPrefix(source, "/*") {
		return strings.Index(source[2:], "*/") + 4
	}
	line, _, _ := strings.Cut(source, "\n")
	return len(strings.TrimSuffix(line, "\r"))
}

func commentLineBounds(source string, c codetext.Comment) (start, end int, standalone bool) {
	start = strings.LastIndexByte(source[:c.Start], '\n') + 1
	if start == 0 {
		start = len(source) - len(bom.Trim(source))
	}
	end = len(source)
	if i := strings.IndexByte(source[c.End:], '\n'); i >= 0 {
		end = c.End + i
	}
	standalone = names.MarkerAlone(source, c.Start, c.End)
	return
}

func scopeLineFor(source string, c codetext.Comment) int {
	if !names.MarkerAlone(source, c.Start, c.End) {
		return c.Line
	}
	off, ok := names.NextTextLine(source, c.End)
	if !ok {
		return c.Line
	}
	return c.Line + strings.Count(source[c.Start:off], "\n")
}

func scopeEndFor(p *Pass, rel string, commentLine, scope int) int {
	file, ok := p.AST(rel)
	if !ok {
		return scope
	}
	end := scope
	if fn, hit := funcDocDecl(p, file, commentLine); hit {
		if fnLine := p.Position(fn.Pos()).Line; fnLine > end {
			end = fnLine
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		lit, isLit := n.(*ast.BasicLit)
		if !isLit || lit.Kind != token.STRING {
			return true
		}
		if p.Position(lit.Pos()).Line == scope {
			if e := p.Position(lit.End()).Line; e > end {
				end = e
			}
		}
		return true
	})
	return end
}

// funcDocDecl returns the top-level FuncDecl whose attached Doc comment group
// contains commentLine.
func funcDocDecl(p *Pass, file *ast.File, commentLine int) (*ast.FuncDecl, bool) {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Doc == nil {
			continue
		}
		start := p.Position(fn.Doc.Pos()).Line
		end := p.Position(fn.Doc.End()).Line
		if commentLine >= start && commentLine <= end {
			return fn, true
		}
	}
	return nil, false
}

// blockScopeEndFor resolves the end line of the declaration or block targeted
// by a `//gofastr:allow-block(...)` directive in a Go file.
func blockScopeEndFor(p *Pass, rel string, commentLine, scopeLine int) (int, bool) {
	file, ok := p.AST(rel)
	if !ok {
		return 0, false
	}
	if fn, hit := funcDocDecl(p, file, commentLine); hit {
		return p.Position(fn.End()).Line, true
	}
	best := 0
	ast.Inspect(file, func(n ast.Node) bool {
		if !isBlockTargetNode(n) {
			return true
		}
		start := p.Position(n.Pos()).Line
		if start == scopeLine || start == commentLine {
			if end := p.Position(n.End()).Line; end > best {
				best = end
			}
		}
		return true
	})
	return best, best > 0
}

func isBlockTargetNode(n ast.Node) bool {
	switch n.(type) {
	case *ast.FuncDecl, *ast.GenDecl, *ast.BlockStmt, *ast.LabeledStmt,
		*ast.IfStmt, *ast.ForStmt, *ast.RangeStmt,
		*ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt,
		*ast.CaseClause, *ast.CommClause, *ast.FuncLit:
		return true
	default:
		return false
	}
}

func (s *suppressionSet) validateMarker(p *Pass, sup *suppression, marker names.Marker) bool {
	file, line := sup.File, sup.Comment.Line
	directive := sup.Directive
	rules := marker.Rules

	if len(rules) == 0 {
		s.issues = append(s.issues, Diagnostic{
			RuleID: RuleSuppressionMalformed, File: file, Line: line,
			Message: fmt.Sprintf("`//%s()` names no rule", directive),
			Snippet: p.Line(file, line),
		})
		return false
	}

	for _, r := range rules {
		if strings.EqualFold(r, "all") || r == "*" {
			s.issues = append(s.issues, Diagnostic{
				RuleID: RuleSuppressionMalformed, File: file, Line: line,
				Message: fmt.Sprintf("`//%s(%s)` is not allowed: name each rule explicitly", directive, r),
				Snippet: p.Line(file, line),
			})
			return false
		}
	}

	if sup.Reason == "" {
		s.issues = append(s.issues, Diagnostic{
			RuleID: RuleSuppressionNoReason, File: file, Line: line,
			Message: fmt.Sprintf("`//%s(%s)` has no reason", directive, strings.Join(rules, ",")),
			Snippet: p.Line(file, line),
		})
		return false
	}

	s.addRules(p, sup, directive, marker)
	return true
}

func (s *suppressionSet) addRules(p *Pass, sup *suppression, directive string, marker names.Marker) {
	file, line := sup.File, sup.Comment.Line
	for _, r := range marker.Rules {
		if names.Known(r) {
			if !marker.LineScoped() {
				s.issues = append(s.issues, Diagnostic{
					RuleID: RuleSuppressionMalformed, File: file, Line: line,
					Message: fmt.Sprintf("`//%s(%s)` is not supported: vet analyzer %q only honors line-level `//gofastr:allow(%s)`", directive, r, r, r),
					Snippet: p.Line(file, line),
				})
			}
			continue
		}
		if _, ok := LookupRule(r); !ok {
			d := Diagnostic{
				RuleID: RuleSuppressionUnknownRule, File: file, Line: line,
				Message: fmt.Sprintf("`//%s(%s)` names a rule that is not in the catalog", directive, r),
				Snippet: p.Line(file, line),
			}
			if near := SuggestRules(r); len(near) > 0 {
				d.Suggestion = "did you mean: " + strings.Join(near, ", ")
			}
			s.issues = append(s.issues, d)
			continue
		}
		sup.Rules = append(sup.Rules, r)
	}
}

func (s *suppressionSet) suppressed(d Diagnostic, rule Rule) bool {
	_, hit := s.waive(d, rule)
	return hit
}

func (s *suppressionSet) waive(d Diagnostic, rule Rule) (reason string, hit bool) {
	for _, sup := range s.byFile[d.File] {
		if sup.covers(rule, d.Line) {
			sup.used = true
			if !hit {
				reason = sup.Reason
			}
			hit = true
		}
	}
	return reason, hit
}

func (s *suppressionSet) stale(active func(Rule) bool) []*suppression {
	var out []*suppression
	files := make([]string, 0, len(s.byFile))
	for f := range s.byFile {
		files = append(files, f)
	}
	sort.Strings(files)
	for _, f := range files {
		for _, sup := range s.byFile[f] {
			if !sup.used && sup.rulesActive(active) {
				out = append(out, sup)
			}
		}
	}
	return out
}

func (s *suppression) rulesActive(active func(Rule) bool) bool {
	for _, name := range s.Rules {
		r, ok := LookupRule(name)
		if !ok || !active(r) {
			return false
		}
	}
	return true
}

func (s *suppression) staleDiagnostic(p *Pass) Diagnostic {
	return Diagnostic{
		RuleID: RuleSuppressionStale, File: s.File, Line: s.Comment.Line,
		Message:    fmt.Sprintf("suppression for %s matches nothing here", strings.Join(s.Rules, ", ")),
		Suggestion: "delete the directive: the finding it silenced is gone",
		Snippet:    p.Line(s.File, s.Comment.Line),
		Evidence:   map[string]string{"reason": s.Reason},
	}
}

func (s *suppression) deletion(p *Pass) *SuggestedFix {
	body, ok := p.Source(s.File)
	if !ok {
		return nil
	}
	first, ok := commentDeleteEdit(s.File, body, s.Comment)
	if !ok {
		return nil
	}
	edits := []TextEdit{first}
	if s.EndComment != nil {
		second, ok := commentDeleteEdit(s.File, body, *s.EndComment)
		if !ok {
			return nil
		}
		edits = append(edits, second)
	}
	return &SuggestedFix{
		Description: "delete the stale suppression",
		Edits:       edits,
	}
}

func commentDeleteEdit(file string, body []byte, c codetext.Comment) (TextEdit, bool) {
	if c.Start < 0 || c.End <= c.Start || c.End > len(body) || string(body[c.Start:c.End]) != c.Text {
		return TextEdit{}, false
	}
	start, end := c.Start, c.End
	if lineStart, lineEnd, standalone := commentLineBounds(string(body), c); standalone {
		start, end = lineStart, min(lineEnd+1, len(body))
	}
	return TextEdit{File: file, Start: start, End: end, Old: string(body[start:end])}, true
}
