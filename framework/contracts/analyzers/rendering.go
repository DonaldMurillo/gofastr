package analyzers

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/core/bom"
	"github.com/DonaldMurillo/gofastr/core/fuzzy"
	"github.com/DonaldMurillo/gofastr/framework/contracts"

	"github.com/DonaldMurillo/gofastr/core-ui/check"
	"github.com/DonaldMurillo/gofastr/core-ui/ownstyle"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func init() {
	contracts.Register(&contracts.Analyzer{
		Name: "rendering",
		Doc:  "The one-styling-surface, no-hard-navigation, one-SSE-bus contract.",
		Rules: []string{
			contracts.RuleBespokeCSS,
			contracts.RuleHardNavigation,
			contracts.RuleBespokeEventSource,
			contracts.RuleInlineStyle,
			contracts.RuleInlineScript,
			contracts.RuleUnknownThemeToken,
			contracts.RuleHardcodedTokenValue,
			contracts.RuleFallbackDrift,
			contracts.RuleOwnerlessStylesheet,
			contracts.RuleKitClassSelector,
			contracts.RuleImportant,
			contracts.RuleRawMediaWidth,
			contracts.RuleAnimationNoReduced,
			contracts.RuleStaleStyleSource,
			contracts.RuleUpstreamCandidate,
			contracts.RuleDuplicateStyleName,
			contracts.RuleKitRootStyle,
			contracts.RuleOwnedHandleLeak,
			contracts.RuleAppSheetSelector,
			contracts.RuleTokenCustomProperty,
			contracts.RuleOwnedStatementAtRule,
			contracts.RuleDuplicateTokenValue,
			contracts.RuleRepeatedLiteral,
			contracts.RuleBareThemeLiteral, contracts.RulePhysicalSide,
			contracts.RuleFlexReverse,
		},
		Run: runRenderingAndKitMedia,
	})
}

var (
	cssHyphenProps = strings.Join([]string{
		"background-color", "background-image", "background-size", "background-position",
		"border-radius", "border-color", "border-width", "border-top", "border-bottom",
		"margin-top", "margin-bottom", "margin-left", "margin-right", "margin-inline",
		"padding-top", "padding-bottom", "padding-left", "padding-right", "padding-inline",
		"font-size", "font-family", "font-weight", "font-style", "font-display",
		"line-height", "letter-spacing", "text-align", "text-decoration", "text-transform",
		"flex-direction", "flex-wrap", "flex-grow", "flex-shrink", "align-items",
		"justify-content", "align-self", "grid-template-columns", "grid-template-rows",
		"grid-column", "grid-row", "min-width", "max-width", "min-height", "max-height",
		"box-shadow", "box-sizing", "white-space", "pointer-events", "z-index",
		"overflow-x", "overflow-y", "list-style", "object-fit", "backdrop-filter",
	}, "|")
	cssPlainProps = strings.Join([]string{
		"color", "background", "margin", "padding", "border", "display", "position",
		"top", "right", "bottom", "left", "width", "height", "font", "flex", "gap",
		"opacity", "overflow", "cursor", "transition", "transform", "content", "src",
		"fill", "stroke", "outline", "inset", "appearance", "visibility",
	}, "|")
	cssValueShape = `(?:-?[0-9.]+(?:px|rem|em|%|vh|vw|vmin|vmax|ch|fr|deg|ms|s)\b|#[0-9a-fA-F]{3,8}\b|var\(--)`
)

const (
	notPropChar  = `(?:^|[^-\w])`
	navLead      = `(?:^|[^.\w$])`
	navQualChain = `(?:(?:window|document|self|top|parent|frames)\.)`
)

var (
	reCSSHyphenRule = regexp.MustCompile(`(?i)` + notPropChar + `(?:` + cssHyphenProps + `)\s*:\s*[^;{}]+[;}]`)
	// RE2 has no lookahead, so looksLikeCSS rejects a match holding `:=`.
	reCSSValueRule = regexp.MustCompile(notPropChar + `(?:` + cssPlainProps + `)\s*:\s*[^;{}]*` + cssValueShape)
	reCSSAtRule    = regexp.MustCompile(`(?i)@(?:font-face|media|keyframes|supports|layer)\b`)
	reStyleTag     = regexp.MustCompile(`(?i)<style[\s>]`)
	reHardNav      = regexp.MustCompile(navLead + navQualChain + `*location\.(?:href|search|pathname)\s*[+]?=(?:[^=]|$)` +
		`|` + navLead + navQualChain + `+location\s*[+]?=(?:[^=]|$)` +
		`|\blocation\s*=\s*["'\x60]|\blocation\.(?:reload|assign|replace)\s*\(`)
	reHardNavBare = regexp.MustCompile(navLead + `location\s*[+]?=(?:[^=]|$)`)
	reEventSource = regexp.MustCompile(`\bnew\s+EventSource\s*\(`)
	reDeclCSS     = regexp.MustCompile(`(?:^|[\s{;"` + "`" + `])(-{0,2}[A-Za-z][A-Za-z-]*)\s*:\s*([^;{}"` + "`" + `]+)`)
	reDeclPair    = regexp.MustCompile(`"([A-Za-z][A-Za-z-]*)",\s*"([^"]+)"`)
)

// looksLikeCSS returns the text that matched, or "" when nothing did.
func looksLikeCSS(line string) string {
	if m := reCSSAtRule.FindString(line); m != "" {
		return m
	}
	if m := reCSSHyphenRule.FindString(line); m != "" {
		return m
	}
	if m := reCSSValueRule.FindString(line); m != "" && !strings.Contains(m, ":=") {
		return m
	}
	return ""
}

func clipTrigger(m string) string {
	m = strings.TrimSpace(m)
	r := []rune(m)
	if len(r) > 48 {
		return string(r[:45]) + "…"
	}
	return m
}

var (
	designSystemPrefixes   = []string{"core-ui/", "framework/ui/", "framework/uihost/", "framework/sdkdocs/", "framework/pluginhost/", "framework/dev/", "battery/"}
	devOnlyPrefixes        = []string{"framework/dev/", "kiln/"}
	navOwnerScriptPrefixes = []string{"core-ui/runtime/", "framework/headless/"}
)

type cssDeclaration struct {
	property, value string
	offset          int
}

func appendCSSDeclarations(out []cssDeclaration, source, delimiter string, pattern *regexp.Regexp) []cssDeclaration {
	if strings.Contains(source, delimiter) {
		for _, m := range pattern.FindAllStringSubmatchIndex(source, -1) {
			out = append(out, cssDeclaration{strings.ToLower(source[m[2]:m[3]]), source[m[4]:m[5]], m[2]})
		}
	}
	return out
}

func scanCSSDeclarations(source string) []cssDeclaration {
	decls := appendCSSDeclarations(nil, source, ":", reDeclCSS)
	return appendCSSDeclarations(decls, source, `",`, reDeclPair)
}

func runRendering(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	var out []contracts.Diagnostic
	for _, f := range p.AppFiles() {
		if body, ok := p.Source(f.Rel); ok {
			out = append(out, scanRenderingAppFile(p, f.Rel, body)...)
		}
	}
	out = append(out, scanRenderingScripts(p)...)
	out = append(out, scanRenderingStyles(p)...)
	out = append(out, checkStyleGenFreshness(p)...)
	out = append(out, checkOwnedStyles(p)...)
	out = append(out, checkInlineScripts(p)...)
	out = append(out, checkInlineStyles(p)...)
	out = append(out, checkStyleTokens(p)...)
	return out, nil
}

func scanRenderingAppFile(p *contracts.Pass, rel string, body []byte) []contracts.Diagnostic {
	lines := strings.Split(string(body), "\n")
	scan := strings.Split(stripComments(string(body)), "\n")
	ownsStyling := hasPrefixAny(rel, designSystemPrefixes)
	devSurface := hasPrefixAny(rel, devOnlyPrefixes)
	ownTheme := hasPrefixAny(rel, ownThemePrefixes)
	var out []contracts.Diagnostic
	var dark darkScheme
	if ownsStyling && !devSurface {
		out = append(out, checkGoPhysicalSides(p, rel, body, lines)...)
	}
	for i, line := range scan {
		lineNo := i + 1
		if ownsStyling {
			out = append(out, checkDesignSystemLine(rel, lineNo, line, lines[i], devSurface, ownTheme, dark.line(line))...)
		}
		if strings.ContainsAny(line, ":@<") || strings.Contains(line, "location") || strings.Contains(line, "EventSource") {
			out = append(out, checkAppSurfaceLine(rel, lineNo, line, lines[i], ownsStyling, devSurface)...)
		}
	}
	return out
}

func checkDesignSystemLine(rel string, lineNo int, line, orig string, devSurface, ownTheme bool, inDark []bool) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	if strings.Contains(line, ":") || strings.Contains(line, `",`) {
		out = append(out, checkHardcodedTokenValues(rel, lineNo, line, orig)...)
	}
	if strings.Contains(line, "var(") {
		out = append(out, checkFallbackDrift(rel, lineNo, line, orig, ownTheme, inDark)...)
	}
	decls := scanCSSDeclarations(line)
	out = append(out, checkBareThemeLiterals(rel, lineNo, decls, orig, devSurface)...)
	if !devSurface {
		out = append(out, checkFlexReverse(rel, lineNo, decls, orig)...)
	}
	return out
}

func checkAppSurfaceLine(rel string, lineNo int, line, orig string, ownsStyling, devSurface bool) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	if !ownsStyling {
		if d, ok := bespokeCSSDiag(rel, lineNo, line, orig); ok {
			out = append(out, d)
		}
	}
	if !devSurface && reHardNav.MatchString(line) {
		out = append(out, hardNavDiag(rel, lineNo, orig))
	}
	if !devSurface && reEventSource.MatchString(line) {
		out = append(out, eventSourceDiag(rel, lineNo, orig))
	}
	return out
}

func bespokeCSSDiag(rel string, lineNo int, line, orig string) (contracts.Diagnostic, bool) {
	trigger := looksLikeCSS(line)
	isStyle := reStyleTag.MatchString(line)
	if trigger == "" && !isStyle {
		return contracts.Diagnostic{}, false
	}
	what, detail := "a CSS rule", fmt.Sprintf(": matched `%s`", clipTrigger(trigger))
	if isStyle {
		what, detail = "a <style> block", ""
	}
	return contracts.Diagnostic{
		RuleID: contracts.RuleBespokeCSS, File: rel, Line: lineNo,
		Message: fmt.Sprintf("%s is defined outside the design system%s", what, detail),
		Snippet: strings.TrimSpace(orig),
	}, true
}

func hardNavDiag(rel string, lineNo int, orig string) contracts.Diagnostic {
	return contracts.Diagnostic{
		RuleID: contracts.RuleHardNavigation, File: rel, Line: lineNo,
		Message: "full page load used to navigate: scroll position, focus, and every open island are discarded",
		Snippet: strings.TrimSpace(orig),
	}
}

func eventSourceDiag(rel string, lineNo int, orig string) contracts.Diagnostic {
	return contracts.Diagnostic{
		RuleID: contracts.RuleBespokeEventSource, File: rel, Line: lineNo,
		Message: "bespoke EventSource: server pushes belong on the shared /__gofastr/sse bus",
		Snippet: strings.TrimSpace(orig),
	}
}

func scanRenderingScripts(p *contracts.Pass) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, f := range p.ScriptFiles() {
		if hasPrefixAny(f.Rel, devOnlyPrefixes) || hasPrefixAny(f.Rel, navOwnerScriptPrefixes) {
			continue
		}
		body, ok := p.Source(f.Rel)
		if !ok {
			continue
		}
		lines := strings.Split(string(body), "\n")
		for i, line := range strings.Split(stripScriptComments(string(body)), "\n") {
			if reHardNav.MatchString(line) || reHardNavBare.MatchString(line) {
				out = append(out, hardNavDiag(f.Rel, i+1, lines[i]))
			}
			if reEventSource.MatchString(line) {
				out = append(out, eventSourceDiag(f.Rel, i+1, lines[i]))
			}
		}
	}
	return out
}

func scanRenderingStyles(p *contracts.Pass) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, f := range p.StyleFiles() {
		if inTestdataPath(f.Rel) {
			continue
		}
		ownsStyling := hasPrefixAny(f.Rel, designSystemPrefixes)
		if !ownsStyling && (strings.HasSuffix(f.Rel, ".style.css") || strings.HasSuffix(f.Rel, ".tokens.css")) {
			continue
		}
		body, ok := p.Source(f.Rel)
		if !ok {
			continue
		}
		out = append(out, scanOneStyleFile(f.Rel, string(body), ownsStyling)...)
	}
	return out
}

func scanOneStyleFile(rel, body string, ownsStyling bool) []contracts.Diagnostic {
	clean := blankCSSCommentsAndStrings(body)
	if ownsStyling {
		if hasPrefixAny(rel, devOnlyPrefixes) {
			return nil
		}
		return scanPhysicalSides(rel, clean, strings.Split(body, "\n"), nil, nil)
	}
	if stylesheetOnlyCustomProperties(clean) {
		return nil
	}
	for i, line := range strings.Split(clean, "\n") {
		if strings.TrimSpace(line) != "" {
			return []contracts.Diagnostic{{
				RuleID: contracts.RuleOwnerlessStylesheet, File: rel, Line: i + 1,
				Message: fmt.Sprintf("%s has no owner; rename it to <name>.style.css beside the layout, screen or component it styles (app.style.css for page-wide classes) and run gofastr gen styles",
					path.Base(rel)),
			}}
		}
	}
	return nil
}

func generatedStyleSibling(base string) (string, bool) {
	if stem, ok := strings.CutSuffix(base, ".style.css"); ok {
		return ownstyle.GeneratedFileName(stem), true
	}
	if stem, ok := strings.CutSuffix(base, ".tokens.css"); ok {
		return ownstyle.GeneratedTokensFileName(stem), true
	}
	return "", false
}

func checkStyleGenFreshness(p *contracts.Pass) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, f := range p.StyleFiles() {
		if inTestdataPath(f.Rel) {
			continue
		}
		base := path.Base(f.Rel)
		genName, ok := generatedStyleSibling(base)
		if !ok {
			continue
		}
		css, ok := p.Source(f.Rel)
		if !ok {
			continue
		}
		gen, hasGen := p.Source(path.Join(path.Dir(f.Rel), genName))
		if !hasGen {
			out = append(out, contracts.Diagnostic{
				RuleID: contracts.RuleStaleStyleSource, File: f.Rel, Line: 1,
				Message: fmt.Sprintf("%s has no generated sibling %s; run gofastr gen styles", base, genName),
			})
			continue
		}
		cssBody := bom.Trim(codegen.StripMarker(f.Rel, string(css)))
		if got, hasHash := generatedSourceHash(gen); !hasHash || got != ownstyle.SourceHash(cssBody) {
			out = append(out, contracts.Diagnostic{
				RuleID: contracts.RuleStaleStyleSource, File: f.Rel, Line: 1,
				Message: fmt.Sprintf("%s changed since its Go was generated; run gofastr gen styles", base),
			})
		}
	}
	return out
}

func generatedSourceHash(gen []byte) (hash string, ok bool) {
	for _, line := range strings.Split(string(gen), "\n") {
		if rest, isHash := strings.CutPrefix(strings.TrimSpace(line), ownstyle.SourceHashHeader); isHash {
			return strings.TrimSpace(rest), true
		}
	}
	return "", false
}

type cssCustomPropScan struct {
	start, parens, brackets, valueBraces int
	custom                               bool
}

func (s *cssCustomPropScan) step(clean string, i int) bool {
	c := clean[i]
	s.parens, s.brackets = stepCSSBrackets(c, s.parens, s.brackets)
	if s.parens != 0 || s.brackets != 0 {
		return true
	}
	switch c {
	case ':':
		if strings.HasPrefix(strings.TrimSpace(clean[s.start:i]), "--") {
			s.custom = true
		}
	case '{':
		if s.custom {
			s.valueBraces++
		} else {
			s.start = i + 1
		}
	case ';', '}':
		return s.endDecl(clean, i, c)
	}
	return true
}

func (s *cssCustomPropScan) endDecl(clean string, i int, c byte) bool {
	if s.valueBraces > 0 {
		if c == '}' {
			s.valueBraces--
		}
		return true
	}
	if strings.TrimSpace(clean[s.start:i]) != "" && !s.custom {
		return false
	}
	s.start, s.custom = i+1, false
	return true
}

func stylesheetOnlyCustomProperties(clean string) bool {
	var s cssCustomPropScan
	for i := range len(clean) {
		if !s.step(clean, i) {
			return false
		}
	}
	return strings.TrimSpace(clean[s.start:]) == ""
}

func stepCSSBrackets(c byte, parens, brackets int) (int, int) {
	switch c {
	case '(':
		parens++
	case ')':
		parens--
	case '[':
		brackets++
	case ']':
		brackets--
	}
	return parens, brackets
}

func checkStyleTokens(p *contracts.Pass) []contracts.Diagnostic {
	files := p.StyleFiles()
	if len(files) == 0 {
		return nil
	}
	declared, cleaned := collectStyleFileTokens(p, files)
	names := style.TokenNames()
	known := make(map[string]bool, len(names))
	for _, n := range names {
		known[n] = true
	}
	var out []contracts.Diagnostic
	for _, f := range files {
		if !isOwnedStylePath(f.Rel) {
			out = append(out, checkFileStyleTokens(p, f.Rel, cleaned[f.Rel], declared, known, names)...)
		}
	}
	return out
}

func collectStyleFileTokens(p *contracts.Pass, files []contracts.SourceFile) (map[string]bool, map[string]string) {
	declared := map[string]bool{}
	cleaned := make(map[string]string, len(files))
	for _, f := range files {
		if body, ok := p.Source(f.Rel); ok {
			clean := blankCSSCommentsAndStrings(string(body))
			cleaned[f.Rel] = clean
			collectDeclared(clean, declared)
		}
	}
	return declared, cleaned
}

func checkFileStyleTokens(p *contracts.Pass, rel, clean string, declared, known map[string]bool, names []string) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, loc := range reVarRef.FindAllStringSubmatchIndex(clean, -1) {
		name := clean[loc[2]:loc[3]]
		if varRefHasFallback(clean, loc[3]) || declared[name] || runtimeOwnedPrefix(name) || known[name] {
			continue
		}
		msg := fmt.Sprintf("theme emits no `--%s`", name)
		if fix, ok := closestToken(name, names); ok {
			msg += fmt.Sprintf("; did you mean `--%s`?", fix)
		}
		line := 1 + strings.Count(clean[:loc[0]], "\n")
		out = append(out, contracts.Diagnostic{
			RuleID: contracts.RuleUnknownThemeToken, File: rel, Line: line, Message: msg, Snippet: p.Line(rel, line),
		})
	}
	return out
}

func runtimeOwnedPrefix(name string) bool {
	//gofastr:allow(layerprefix) the token checker names the layer prefixes to exempt them
	return strings.HasPrefix(name, "ui-") || strings.HasPrefix(name, "fui-") ||
		strings.HasPrefix(name, "cui-") || strings.HasPrefix(name, "hui-")
}

var (
	reCSSCustomProp = regexp.MustCompile(`--([A-Za-z0-9_-]+)\s*:`)
	reAtProperty    = regexp.MustCompile(`(?i)@property\s+--([A-Za-z0-9_-]+)`)
	reVarRef        = regexp.MustCompile(`(?i)var\(\s*--([A-Za-z0-9_-]+)`)
)

func collectDeclared(clean string, into map[string]bool) {
	for _, m := range reAtProperty.FindAllStringSubmatch(clean, -1) {
		into[m[1]] = true
	}
	var brace, paren, pos int
	for _, m := range reCSSCustomProp.FindAllStringSubmatchIndex(clean, -1) {
		brace, paren, pos = advanceCSSDepth(clean, pos, m[0], brace, paren)
		if brace > 0 && paren == 0 {
			into[clean[m[2]:m[3]]] = true
		}
	}
}

func advanceCSSDepth(clean string, pos, limit, brace, paren int) (int, int, int) {
	for ; pos < limit; pos++ {
		switch clean[pos] {
		case '{':
			brace++
		case '}':
			brace = max(brace-1, 0)
		case '(':
			paren++
		case ')':
			paren = max(paren-1, 0)
		}
	}
	return brace, paren, pos
}

func varRefHasFallback(s string, i int) bool {
	depth := 1 // already inside the var( the name belongs to
	for ; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return false
			}
		case ',':
			if depth == 1 {
				return true
			}
		}
	}
	return false
}

func blankCSSCommentsAndStrings(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	for i := 0; i < len(src); i++ {
		switch c := src[i]; {
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			i = blankCSSComment(&b, src, i)
		case c == '"' || c == '\'':
			i = blankCSSQuoted(&b, src, i, c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func blankCSSComment(b *strings.Builder, src string, i int) int {
	b.WriteString("  ")
	for i += 2; i < len(src); i++ {
		if src[i] == '*' && i+1 < len(src) && src[i+1] == '/' {
			b.WriteString("  ")
			return i + 1
		}
		if src[i] == '\n' {
			b.WriteByte('\n')
		} else {
			b.WriteByte(' ')
		}
	}
	return len(src) - 1
}

func blankCSSQuoted(b *strings.Builder, src string, i int, quote byte) int {
	b.WriteByte(' ')
	for i++; i < len(src); i++ {
		c := src[i]
		if c == '\\' && i+1 < len(src) {
			b.WriteByte(' ')
			if src[i+1] == '\n' {
				b.WriteByte('\n')
			} else {
				b.WriteByte(' ')
			}
			i++
		} else if c == quote {
			b.WriteByte(' ')
			return i
		} else if c == '\n' { // unescaped newline: bad-string recovery
			b.WriteByte('\n')
			return i
		} else {
			b.WriteByte(' ')
		}
	}
	return len(src) - 1
}

func closestToken(name string, names []string) (string, bool) {
	best, bestDist := "", 3
	for _, cand := range names {
		if d := fuzzy.Levenshtein(name, cand); d < bestDist {
			best, bestDist = cand, d
		}
	}
	return best, best != ""
}

var (
	propTokenCategories  = ownstyle.PropTokenCategories
	tokenPropAlternation = func() string {
		props := sortedKeys(propTokenCategories)
		return strings.Join(props, "|")
	}()
	reTokenValueCSS  = regexp.MustCompile(notPropChar + `(` + tokenPropAlternation + `)\s*:\s*([^;{}"'` + "`" + `\n]*)`)
	reTokenValuePair = regexp.MustCompile(`"(` + tokenPropAlternation + `)"\s*,\s*"([^"]*)"`)
)

var tokenValueIndex = sync.OnceValue(func() map[string][]string {
	out := map[string][]string{}
	for k, v := range style.ThemeToTokens(style.DefaultTheme()) {
		if strings.HasPrefix(k, "dark.") || style.BareKeyword(v) {
			continue
		}
		lv := strings.ToLower(v)
		out[lv] = append(out[lv], k)
	}
	return out
})

func checkHardcodedTokenValues(rel string, lineNo int, scan, orig string) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	if strings.Contains(scan, ":") {
		for _, m := range reTokenValueCSS.FindAllStringSubmatch(scan, -1) {
			if d, ok := hardcodedTokenDiag(rel, lineNo, m[1], m[2], orig); ok {
				out = append(out, d)
			}
		}
	}
	if strings.Contains(scan, `",`) {
		for _, m := range reTokenValuePair.FindAllStringSubmatch(scan, -1) {
			if d, ok := hardcodedTokenDiag(rel, lineNo, m[1], m[2], orig); ok {
				out = append(out, d)
			}
		}
	}
	return out
}

func hardcodedTokenDiag(rel string, lineNo int, prop, raw, orig string) (contracts.Diagnostic, bool) {
	val := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), "!important"))
	if val == "" || strings.Contains(val, "{") || strings.Contains(strings.ToLower(val), "var(") {
		return contracts.Diagnostic{}, false
	}
	toks := matchingTokensForProp(prop, val)
	if len(toks) == 0 {
		return contracts.Diagnostic{}, false
	}
	slices.Sort(toks)
	dashed := make([]string, len(toks))
	for i, k := range toks {
		dashed[i] = "--" + k
	}
	first := toks[0]
	cat := style.TokenCategory(first)
	ref := "{" + cat + "." + strings.TrimPrefix(first, cat+"-") + "}"
	return contracts.Diagnostic{
		RuleID: contracts.RuleHardcodedTokenValue, File: rel, Line: lineNo,
		Message: fmt.Sprintf("%s: %s is the declared value of %s; write var(--%s) (or the %s builder reference) so a token change reaches it",
			prop, val, strings.Join(dashed, " / "), first, ref),
		Snippet: strings.TrimSpace(orig),
	}, true
}

func matchingTokensForProp(prop, val string) []string {
	cats := propTokenCategories[prop]
	var toks []string
	for _, k := range tokenValueIndex()[strings.ToLower(val)] {
		if slices.Contains(cats, style.TokenCategory(k)) {
			toks = append(toks, k)
		}
	}
	return toks
}

func hasPrefixAny(rel string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(rel, p) || strings.Contains(rel, "/"+p) { //gofastr:allow(GOFASTR1006) every element of designSystemPrefixes/devOnlyPrefixes ends in "/", so the boundary is in the data
			return true
		}
	}
	return false
}

func checkInlineCSP(p *contracts.Pass, scan func(*token.FileSet, *ast.File, string, []byte) *check.Result, emit func(rel string, line int) contracts.Diagnostic) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, f := range p.AppFiles() {
		if !strings.HasSuffix(f.Rel, ".go") {
			continue
		}
		file, ok := p.AST(f.Rel)
		if !ok {
			continue
		}
		raw, ok := p.Source(f.Rel)
		if !ok {
			continue
		}
		if res := scan(p.FileSet(), file, f.Abs, raw); res != nil {
			for _, v := range res.Violations {
				out = append(out, emit(f.Rel, v.Line))
			}
		}
	}
	return out
}

func checkInlineScripts(p *contracts.Pass) []contracts.Diagnostic {
	return checkInlineCSP(p, check.ScanInlineScriptsIn, func(rel string, line int) contracts.Diagnostic {
		return contracts.Diagnostic{
			RuleID: contracts.RuleInlineScript, File: rel, Line: line,
			Message: "script element with an inline body: a strict CSP refuses to execute it, so the page ships and the script silently never runs",
			Snippet: p.Line(rel, line),
		}
	})
}

func checkInlineStyles(p *contracts.Pass) []contracts.Diagnostic {
	return checkInlineCSP(p, check.ScanInlineStylesIn, func(rel string, line int) contracts.Diagnostic {
		return contracts.Diagnostic{
			RuleID: contracts.RuleInlineStyle, File: rel, Line: line,
			Message: "inline style attribute: it outranks every stylesheet rule and is blocked under a strict CSP",
		}
	})
}

var (
	driftCategories  = map[string]bool{"spacing": true, "radii": true, "stroke": true, "leading": true, "tracking": true, "opacity": true, "text": true, "duration": true}
	colourCategories = map[string]bool{"color": true, "tk": true}
	ownThemePrefixes = []string{"battery/desktop/ui/"}
	colourKeywords   = map[string]bool{"currentcolor": true, "transparent": true, "inherit": true, "initial": true, "unset": true, "revert": true, "revert-layer": true}
)

type schemeTokens struct{ light, dark map[string]string }

var themeTokens = sync.OnceValue(func() schemeTokens {
	t := schemeTokens{light: map[string]string{}, dark: map[string]string{}}
	canon := style.DefaultTheme()
	canon.DarkColors = style.DefaultDarkColors()
	for k, v := range style.ThemeToTokens(canon) {
		if name, ok := strings.CutPrefix(k, "dark."); ok {
			t.dark[name] = v
		} else {
			t.light[name] = v
		}
	}
	return t
})

func declaredTokenValues() map[string]string { return themeTokens().light }

var reHex = regexp.MustCompile(`^#([0-9A-Fa-f]{3}|[0-9A-Fa-f]{6})$`)

func normHex(v string) string {
	if !reHex.MatchString(v) {
		return ""
	}
	v = strings.ToUpper(v)
	if len(v) == 4 {
		return string([]byte{'#', v[1], v[1], v[2], v[2], v[3], v[3]})
	}
	return v
}

func colourFallback(name, fallback string, dark bool) (want string, fine bool) {
	t := themeTokens()
	want, declared := t.light[name]
	if !declared {
		return "", true
	}
	if d, ok := t.dark[name]; dark && ok {
		want = d
	}
	if colourKeywords[strings.ToLower(fallback)] {
		return want, true
	}
	got := normHex(fallback)
	return want, got != "" && got == normHex(want)
}

type darkScheme struct{ depth int }

var reDarkPrelude = regexp.MustCompile(`prefers-color-scheme:\s*dark|data-color-scheme="?dark|data-theme="?dark`)

func (d *darkScheme) line(s string) []bool {
	if d.depth == 0 && !strings.Contains(s, "dark") {
		return nil // the common line: nothing dark to open or close
	}
	dark := make([]bool, len(s))
	preludes := reDarkPrelude.FindAllStringIndex(s, -1)
	pending := false
	for i := 0; i < len(s); i++ {
		if d.depth == 0 && len(preludes) > 0 && i == preludes[0][0] {
			pending = true
		}
		for len(preludes) > 0 && i >= preludes[0][1]-1 {
			preludes = preludes[1:]
		}
		switch s[i] {
		case '{':
			if d.depth > 0 || pending {
				d.depth++
				pending = false
			}
		case '}':
			d.depth = max(d.depth-1, 0)
		}
		dark[i] = d.depth > 0
	}
	return dark
}

var (
	reVarFallback    = regexp.MustCompile(`var\(\s*--([A-Za-z0-9_-]+)\s*,\s*([^(),]+?)\s*\)`)
	reColourFallback = regexp.MustCompile(`var\(\s*--((?:color|tk)-[A-Za-z0-9_-]+)\s*,\s*([^()]*?(?:\([^()]*\))?)\s*\)`)
)

func fallbackDriftDiag(rel string, lineNo int, orig, name, fallback, declared, scheme string) contracts.Diagnostic {
	return contracts.Diagnostic{
		RuleID: contracts.RuleFallbackDrift, File: rel, Line: lineNo,
		Message: fmt.Sprintf("var(--%s, %s): the theme declares --%s as %s%s, so a themed page renders %s and the fallback teaches a value that does not exist; write var(--%s, %s)",
			name, fallback, name, declared, scheme, declared, name, declared),
		Snippet: strings.TrimSpace(orig),
	}
}

func checkFallbackDrift(rel string, lineNo int, scan, orig string, ownTheme bool, dark []bool) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, m := range reVarFallback.FindAllStringSubmatch(scan, -1) {
		name, fallback := m[1], strings.TrimSpace(m[2])
		if declared, ok := declaredTokenValues()[name]; driftCategories[style.TokenCategory(name)] && ok && !ownstyle.SameScaleValue(fallback, declared) {
			out = append(out, fallbackDriftDiag(rel, lineNo, orig, name, fallback, declared, ""))
		}
	}
	if ownTheme {
		return out
	}
	return append(out, checkColourFallbacks(rel, lineNo, scan, orig, dark)...)
}

func checkColourFallbacks(rel string, lineNo int, scan, orig string, dark []bool) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, ix := range reColourFallback.FindAllStringSubmatchIndex(scan, -1) {
		name, fallback := scan[ix[2]:ix[3]], strings.TrimSpace(scan[ix[4]:ix[5]])
		if !colourCategories[style.TokenCategory(name)] || strings.HasPrefix(fallback, "var(") || strings.Contains(fallback, `"`) {
			continue
		}
		inDark := ix[0] < len(dark) && dark[ix[0]]
		want, fine := colourFallback(name, fallback, inDark)
		if fine {
			continue
		}
		scheme := " in the light scheme"
		if inDark {
			scheme = " in this dark-scheme block"
		}
		out = append(out, fallbackDriftDiag(rel, lineNo, orig, name, fallback, want, scheme))
	}
	return out
}
