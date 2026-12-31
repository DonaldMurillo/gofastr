package ownstyle

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/lazyre"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/names"
)

// RuleRepeatedLiteral is GOFASTR1822 (warn).
const RuleRepeatedLiteral = "GOFASTR1822"

type cssOpenRange struct {
	startLine int
	rules     []string
	valid     bool
}

// Suppressed reports whether a gofastr:allow, gofastr:allow-file, or
// gofastr:allow-begin/allow-end comment in src waives d, the way
// `gofastr verify` reads the marker.
func Suppressed(src string, d Diagnostic) bool {
	if !strings.Contains(src, "gofastr:allow") {
		return false
	}
	bomLen := len(src) - len(stripBOM(src))
	var open []cssOpenRange
	for _, t := range Tokenize(src) {
		if t.Type != TokenComment {
			continue
		}
		m, ok := names.ParseMarker(t.Text)
		if !ok {
			continue
		}
		var hit bool
		open, hit = evalCSSMarker(src, bomLen, t, m, d, open)
		if hit {
			return true
		}
	}
	return false
}

func evalCSSMarker(src string, bomLen int, t Token, m names.Marker, d Diagnostic, open []cssOpenRange) ([]cssOpenRange, bool) {
	switch {
	case m.Begin:
		return append(open, cssOpenRange{startLine: t.Line, rules: m.Rules, valid: validCSSMarker(m)}), false
	case m.End:
		idx := matchCSSOpenRange(open, m.Rules)
		if idx < 0 {
			return open, false
		}
		r := open[idx]
		open = append(open[:idx], open[idx+1:]...)
		return open, r.valid && d.Line >= r.startLine && d.Line <= t.Line && cssRulesMatch(r.rules, d.Rule)
	case m.Block:
		return open, false
	default:
		if !validCSSMarker(m) || !cssRulesMatch(m.Rules, d.Rule) {
			return open, false
		}
		return open, m.File || (d.Line >= t.Line && d.Line <= CSSWaiverScopeEnd(src, t.Start+bomLen, t.End+bomLen, t.Line))
	}
}

func validCSSMarker(m names.Marker) bool {
	return m.Reason != "" && len(m.Rules) > 0 && !slices.Contains(m.Rules, "*") &&
		!slices.ContainsFunc(m.Rules, func(r string) bool { return strings.EqualFold(r, "all") })
}

func cssRulesMatch(rules []string, want string) bool {
	return slices.ContainsFunc(rules, func(r string) bool { return strings.EqualFold(r, want) })
}

func matchCSSOpenRange(open []cssOpenRange, endRules []string) int {
	if len(open) == 0 {
		return -1
	}
	if len(endRules) == 0 {
		return len(open) - 1
	}
	endSet := lowerRuleSet(endRules)
	for i := len(open) - 1; i >= 0; i-- {
		if maps.Equal(lowerRuleSet(open[i].rules), endSet) {
			return i
		}
	}
	return -1
}

func lowerRuleSet(rules []string) map[string]bool {
	out := make(map[string]bool, len(rules))
	for _, r := range rules {
		out[strings.ToLower(r)] = true
	}
	return out
}

// CSSWaiverScopeEnd returns the last line a CSS waiver comment covers; start and end are byte
// offsets into src, BOM included.
func CSSWaiverScopeEnd(src string, start, end, line int) int {
	lineStart := strings.LastIndexByte(src[:start], '\n') + 1
	before := src[lineStart:start]
	if lineStart == 0 {
		before = stripBOM(before)
	}
	if strings.TrimSpace(before) != "" {
		return line
	}
	for _, t := range tokenize(src[end:]) {
		if significant(t) {
			if t.Line == 1 {
				return line
			}
			return line + strings.Count(src[start:end], "\n") + t.Line - 1
		}
	}
	return line
}

// SheetSource is one owned sheet's path and bytes, for the program-wide
// checks.
type SheetSource struct {
	File string
	Src  string
}

// RepeatedLiteral is one GOFASTR1822 occurrence with the other sheets that
// write the same value broken out, so a caller checking sheet groups
// separately — `gofastr verify` runs the rule once per program — can merge two
// findings for a sheet two programs reach into one finding naming every other
// sheet.
type RepeatedLiteral struct {
	File   string
	Pos    Pos
	Value  string
	Cat    string
	Others []string
}

// FileDiagnostic renders the finding; merged Others produce the merged
// message.
func (r RepeatedLiteral) FileDiagnostic() FileDiagnostic {
	return FileDiagnostic{File: r.File, Diag: Diagnostic{
		Rule: RuleRepeatedLiteral, Severity: SeverityWarning,
		Line: r.Pos.Line, Col: r.Pos.Col,
		Message: fmt.Sprintf("%s is also written in %s; declare it once as a %s token in a <name>.tokens.css and read var() in each",
			r.Value, strings.Join(r.Others, ", "), r.Cat),
	}}
}

// RepeatedLiteralsIn runs GOFASTR1822 over the given sheets and returns each
// occurrence with the other sheets that write the value (see
// [RepeatedLiteral]).
func RepeatedLiteralsIn(sheets []SheetSource, tokens map[string]string) []RepeatedLiteral {
	valueIndex := buildValueIndex(tokens)
	type key struct{ cat, value string }
	type site struct {
		file  string
		value string
		pos   Pos
	}
	sites := map[key][]site{}
	for _, s := range sheets {
		sheet, _ := Parse(s.Src)
		var visit func(rules []*Rule)
		visit = func(rules []*Rule) {
			for _, r := range rules {
				for _, d := range r.Decls {
					prop := propName(d)
					cats, ok := propTokenCategories[prop]
					if !ok {
						continue
					}
					v := strings.TrimSpace(d.ValueSrc)
					lv := strings.ToLower(v)
					if v == "" || style.BareKeyword(v) || strings.Contains(lv, "var(") || strings.Contains(v, "{") || structuralLiteral(prop, lv) {
						continue
					}
					if tokenValueFor(valueIndex[normalizeNumber(lv)], cats) {
						continue
					}
					k := key{cats[0], lv}
					sites[k] = append(sites[k], site{s.File, v, d.ValuePos})
				}
				visit(r.Nested)
			}
		}
		visit(sheet.Rules)
	}
	var out []RepeatedLiteral
	for _, k := range slices.SortedFunc(maps.Keys(sites), func(a, b key) int {
		if a.cat != b.cat {
			return strings.Compare(a.cat, b.cat)
		}
		return strings.Compare(a.value, b.value)
	}) {
		ss := sites[k]
		files := map[string]bool{}
		for _, s := range ss {
			files[s.file] = true
		}
		if len(files) < 2 {
			continue
		}
		for _, s := range ss {
			var others []string
			for _, f := range slices.Sorted(maps.Keys(files)) {
				if f != s.file {
					others = append(others, f)
				}
			}
			out = append(out, RepeatedLiteral{
				File: s.file, Pos: s.pos, Value: s.value, Cat: k.cat, Others: others,
			})
		}
	}
	return out
}

var zeroLength = lazyre.Pattern{Expr: `^[+-]?0*\.?0+([a-z]+|%)?$`}

func structuralLiteral(prop, lv string) bool {
	switch lv {
	case "100%", "100svh", "100dvh", "100vh":
		return true
	}
	if prop == "z-index" && lv == "-1" {
		return true
	}
	parts := strings.Fields(lv)
	for _, p := range parts {
		if !zeroLength.MatchString(p) {
			return false
		}
	}
	return len(parts) > 0
}

func tokenValueFor(holders []string, cats []string) bool {
	for _, h := range holders {
		if slices.Contains(cats, style.TokenCategory(h)) {
			return true
		}
	}
	return false
}

// CheckTokenFiles parses every tokens file of a program and runs the checks
// that need all of them.
func CheckTokenFiles(files []SheetSource, builtins map[string]string) (parsed map[string]*TokensFile, tokens []AppTokenAt, diags []FileDiagnostic) {
	parsed = map[string]*TokensFile{}
	owner := map[string]string{}
	for _, f := range files {
		tf, ds := ParseTokens(f.Src)
		for _, d := range ds {
			diags = append(diags, FileDiagnostic{File: f.File, Diag: d})
		}
		parsed[f.File] = tf
		for _, tk := range tf.Tokens {
			at := func(format string, args ...any) {
				diags = append(diags, FileDiagnostic{File: f.File, Diag: Diagnostic{
					Rule: ruleTokensFile, Severity: SeverityError,
					Line: tk.Pos.Line, Col: tk.Pos.Col, Message: fmt.Sprintf(format, args...),
				}})
			}
			if _, builtin := builtins[tk.Key]; builtin {
				at("--%s is a built-in theme token; set its value on the theme, or give the app token a name of its own", tk.Key)
				continue
			}
			if prev, dup := owner[tk.Key]; dup {
				at("--%s is already declared in %s; a token has one home", tk.Key, prev)
				continue
			}
			owner[tk.Key] = f.File
			tokens = append(tokens, AppTokenAt{File: f.File, Token: tk})
		}
	}
	diags = append(diags, DuplicateTokenValues(tokens, builtins)...)
	return parsed, tokens, diags
}

// CheckTokens is the token map owned sheets are checked against.
func CheckTokens(builtins map[string]string, app []AppTokenAt) map[string]string {
	out := make(map[string]string, len(builtins)+len(app))
	maps.Copy(out, builtins)
	for _, a := range app {
		out[a.Token.Key] = a.Token.Light
		if a.Token.Dark != "" {
			out["dark."+a.Token.Key] = a.Token.Dark
		}
	}
	return out
}
