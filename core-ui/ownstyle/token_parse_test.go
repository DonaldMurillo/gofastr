package ownstyle

import (
	"fmt"
	"strings"
	"testing"
)

type tok struct {
	typ       TokenType
	text      string
	line, col int
}

func checkTokens(t *testing.T, src string, want []tok) {
	t.Helper()
	got := Tokenize(src)
	if len(got) != len(want) {
		t.Fatalf("tokenize %q: got %d tokens, want %d:\n%s", src, len(got), len(want), dumpTokens(got))
	}
	for i, w := range want {
		g := got[i]
		if g.Type != w.typ || g.Text != w.text || g.Line != w.line || g.Col != w.col {
			t.Errorf("tokenize %q [%d]: got %s %q %d:%d, want %s %q %d:%d",
				src, i, g.Type, g.Text, g.Line, g.Col, w.typ, w.text, w.line, w.col)
		}
	}
}

func dumpTokens(toks []Token) string {
	var b strings.Builder
	for i, tk := range toks {
		fmt.Fprintf(&b, "  [%d] %s %q %d:%d\n", i, tk.Type, tk.Text, tk.Line, tk.Col)
	}
	return b.String()
}

func parseOne(t *testing.T, src string) (*Rule, []Diagnostic) {
	t.Helper()
	sheet, diags := Parse(src)
	if len(sheet.Rules) == 0 {
		t.Fatalf("parse %q: no rules (diags %v)", src, diags)
	}
	return sheet.Rules[0], diags
}

func mustParseOne(t *testing.T, src string) *Rule {
	t.Helper()
	r, diags := parseOne(t, src)
	if len(diags) != 0 {
		t.Fatalf("parse %q: unexpected diags: %v", src, diags)
	}
	return r
}

func TestTokenizeIdentsAndFunctions(t *testing.T) {
	checkTokens(t, ".column.over-limit .count{}", []tok{
		{TokenDelim, ".", 1, 1}, {TokenIdent, "column", 1, 2}, {TokenDelim, ".", 1, 8},
		{TokenIdent, "over-limit", 1, 9}, {TokenWhitespace, " ", 1, 19}, {TokenDelim, ".", 1, 20},
		{TokenIdent, "count", 1, 21}, {TokenOpenCurly, "{", 1, 26}, {TokenCloseCurly, "}", 1, 27},
	})
	checkTokens(t, "var(--spacing-md)", []tok{
		{TokenFunction, "var(", 1, 1}, {TokenIdent, "--spacing-md", 1, 5}, {TokenCloseParen, ")", 1, 17},
	})
}

func TestTokenizeCustomPropertyIdents(t *testing.T) {
	checkTokens(t, "--above-md --dark --", []tok{
		{TokenIdent, "--above-md", 1, 1}, {TokenWhitespace, " ", 1, 11},
		{TokenIdent, "--dark", 1, 12}, {TokenWhitespace, " ", 1, 18}, {TokenIdent, "--", 1, 19},
	})
	checkTokens(t, "a - b", []tok{
		{TokenIdent, "a", 1, 1}, {TokenWhitespace, " ", 1, 2}, {TokenDelim, "-", 1, 3},
		{TokenWhitespace, " ", 1, 4}, {TokenIdent, "b", 1, 5},
	})
}

func TestTokenizeNumbers(t *testing.T) {
	checkTokens(t, "1e3px 0.5rem .4 -2px 85%", []tok{
		{TokenDimension, "1e3px", 1, 1}, {TokenWhitespace, " ", 1, 6}, {TokenDimension, "0.5rem", 1, 7},
		{TokenWhitespace, " ", 1, 13}, {TokenNumber, ".4", 1, 14}, {TokenWhitespace, " ", 1, 16},
		{TokenDimension, "-2px", 1, 17}, {TokenWhitespace, " ", 1, 21}, {TokenPercentage, "85%", 1, 22},
	})
	checkTokens(t, "1e", []tok{{TokenDimension, "1e", 1, 1}})
	checkTokens(t, "a + 2", []tok{
		{TokenIdent, "a", 1, 1}, {TokenWhitespace, " ", 1, 2}, {TokenDelim, "+", 1, 3},
		{TokenWhitespace, " ", 1, 4}, {TokenNumber, "2", 1, 5},
	})
	checkTokens(t, "+2px", []tok{{TokenDimension, "+2px", 1, 1}})
}

func TestTokenizeURL(t *testing.T) {
	checkTokens(t, "url(img.png)", []tok{{TokenURL, "url(img.png)", 1, 1}})
	checkTokens(t, "URL( a.png )", []tok{{TokenURL, "URL( a.png )", 1, 1}})
	checkTokens(t, "url(a b)", []tok{{TokenBadURL, "url(a b)", 1, 1}})
	checkTokens(t, `url("a.png")`, []tok{{TokenURL, `url("a.png")`, 1, 1}})
	checkTokens(t, `url(a\).png)`, []tok{{TokenURL, `url(a\).png)`, 1, 1}})
	checkTokens(t, "other(a b)", []tok{
		{TokenFunction, "other(", 1, 1}, {TokenIdent, "a", 1, 7}, {TokenWhitespace, " ", 1, 8},
		{TokenIdent, "b", 1, 9}, {TokenCloseParen, ")", 1, 10},
	})
}

func TestTokenizeStrings(t *testing.T) {
	checkTokens(t, `"a\"b" 'it''s'`, []tok{
		{TokenString, `"a\"b"`, 1, 1}, {TokenWhitespace, " ", 1, 7},
		{TokenString, `'it'`, 1, 8}, {TokenString, `'s'`, 1, 12},
	})
	checkTokens(t, "\"a\nb\"", []tok{
		{TokenBadString, `"a`, 1, 1}, {TokenWhitespace, "\n", 1, 3},
		{TokenIdent, "b", 2, 1}, {TokenString, `"`, 2, 2},
	})
}

func TestTokenizeEscapesInIdents(t *testing.T) {
	checkTokens(t, `.\75 rl(x)`, []tok{
		{TokenDelim, ".", 1, 1}, {TokenFunction, `\75 rl(`, 1, 2},
		{TokenIdent, "x", 1, 9}, {TokenCloseParen, ")", 1, 10},
	})
	checkTokens(t, `.col\umn`, []tok{{TokenDelim, ".", 1, 1}, {TokenIdent, `col\umn`, 1, 2}})
}

func TestTokenizePositionsAcrossLines(t *testing.T) {
	checkTokens(t, ".a {\n  padding: 16px;\n  color: #52525B;\n}\n", []tok{
		{TokenDelim, ".", 1, 1}, {TokenIdent, "a", 1, 2}, {TokenWhitespace, " ", 1, 3},
		{TokenOpenCurly, "{", 1, 4}, {TokenWhitespace, "\n  ", 1, 5}, {TokenIdent, "padding", 2, 3},
		{TokenColon, ":", 2, 10}, {TokenWhitespace, " ", 2, 11}, {TokenDimension, "16px", 2, 12},
		{TokenSemicolon, ";", 2, 16}, {TokenWhitespace, "\n  ", 2, 17}, {TokenIdent, "color", 3, 3},
		{TokenColon, ":", 3, 8}, {TokenWhitespace, " ", 3, 9}, {TokenHash, "#52525B", 3, 10},
		{TokenSemicolon, ";", 3, 17}, {TokenWhitespace, "\n", 3, 18}, {TokenCloseCurly, "}", 4, 1},
		{TokenWhitespace, "\n", 4, 2},
	})
}

func TestTokenizeCDOCDCAndComments(t *testing.T) {
	checkTokens(t, "<!-- -->", []tok{{TokenCDO, "<!--", 1, 1}, {TokenWhitespace, " ", 1, 5}, {TokenCDC, "-->", 1, 6}})
	checkTokens(t, "/* hi */ .a", []tok{
		{TokenComment, "/* hi */", 1, 1}, {TokenWhitespace, " ", 1, 9},
		{TokenDelim, ".", 1, 10}, {TokenIdent, "a", 1, 11},
	})
	checkTokens(t, "a > b", []tok{
		{TokenIdent, "a", 1, 1}, {TokenWhitespace, " ", 1, 2}, {TokenDelim, ">", 1, 3},
		{TokenWhitespace, " ", 1, 4}, {TokenIdent, "b", 1, 5},
	})
}

func TestTokenizeAtKeywordAndHash(t *testing.T) {
	checkTokens(t, "@media (min-width: 900px)", []tok{
		{TokenAtKeyword, "@media", 1, 1}, {TokenWhitespace, " ", 1, 7}, {TokenOpenParen, "(", 1, 8},
		{TokenIdent, "min-width", 1, 9}, {TokenColon, ":", 1, 18}, {TokenWhitespace, " ", 1, 19},
		{TokenDimension, "900px", 1, 20}, {TokenCloseParen, ")", 1, 25},
	})
	checkTokens(t, "#fff # x", []tok{
		{TokenHash, "#fff", 1, 1}, {TokenWhitespace, " ", 1, 5}, {TokenDelim, "#", 1, 6},
		{TokenWhitespace, " ", 1, 7}, {TokenIdent, "x", 1, 8},
	})
}

func TestTokenizeUnterminatedCommentAndStringEOF(t *testing.T) {
	checkTokens(t, ".a /* trailing", []tok{
		{TokenDelim, ".", 1, 1}, {TokenIdent, "a", 1, 2}, {TokenWhitespace, " ", 1, 3}, {TokenComment, "/* trailing", 1, 4},
	})
	checkTokens(t, `"abc`, []tok{{TokenString, `"abc`, 1, 1}})
	checkTokens(t, "url(a", []tok{{TokenBadURL, "url(a", 1, 1}})
}

func TestTokenizeCRPairsCountOneLine(t *testing.T) {
	checkTokens(t, "a\r\nb", []tok{{TokenIdent, "a", 1, 1}, {TokenWhitespace, "\r\n", 1, 2}, {TokenIdent, "b", 2, 1}})
}

func TestParseStyleRuleDecls(t *testing.T) {
	r := mustParseOne(t, ".card{padding:16px;color:#52525B;outline:2px solid var(--color-primary) !important}")
	if r.Text != ".card" || !r.Block || r.At || len(r.Decls) != 3 {
		t.Fatalf("rule shape: %+v", r)
	}
	d := r.Decls[0]
	if d.Name != "padding" || d.ValueSrc != "16px" || d.Pos != (Pos{1, 7}) || d.ValuePos != (Pos{1, 15}) || d.Important {
		t.Errorf("decl 0: %+v", d)
	}
	imp := r.Decls[2]
	if !imp.Important || imp.Name != "outline" || imp.ImpPos != (Pos{1, 73}) {
		t.Fatalf("decl 2: %+v", imp)
	}
	if got := tokenRunText(imp.Value); got != "2px solid var( --color-primary )" && !strings.Contains(got, "var(") {
		t.Errorf("value tokens: %q", got)
	}
}

func TestParseNestedAtRules(t *testing.T) {
	src := "@media (--above-md) {\n  .columns { grid-auto-columns: minmax(16rem, 1fr); }\n  @media (--reduced-motion) {\n    .x { animation: none; }\n  }\n}\n"
	sheet := mustParse(t, src)
	if len(sheet.Rules) != 1 {
		t.Fatalf("rules: %d", len(sheet.Rules))
	}
	m := sheet.Rules[0]
	if !m.At || m.Name != "media" || m.Text != "@media (--above-md)" || len(m.Nested) != 2 {
		t.Fatalf("media rule: %+v", m)
	}
	if m.Nested[0].Text != ".columns" || len(m.Nested[0].Decls) != 1 {
		t.Errorf("inner rule: %+v", m.Nested[0])
	}
	inner := m.Nested[1]
	if !inner.At || inner.Name != "media" || len(inner.Nested) != 1 || inner.Nested[0].Text != ".x" {
		t.Fatalf("inner media: %+v", inner)
	}
}

func TestParseNestedStyleRules(t *testing.T) {
	r := mustParseOne(t, ".card { padding: 8px; & .title { font-weight: 700; } .meta { color: red; } }")
	if len(r.Decls) != 1 || len(r.Nested) != 2 || r.Nested[0].Text != "& .title" || r.Nested[1].Text != ".meta" {
		t.Fatalf("unexpected nested rules: %+v", r)
	}
}

func TestParseKeyframes(t *testing.T) {
	r := mustParseOne(t, "@keyframes settle {\n  from { background: red; }\n  50% { opacity: .4; }\n  to { background: blue; }\n}\n")
	if !r.At || r.Name != "keyframes" || len(r.Nested) != 3 || r.Nested[1].Text != "50%" || len(r.Nested[1].Decls) != 1 {
		t.Fatalf("keyframes rule: %+v", r)
	}
}

func TestParseDocComments(t *testing.T) {
	sheet := mustParse(t, "/* The board screen. */\n:scope { display: grid; }\n/* A flag: more cards than\n   the column's WIP limit. */\n/* Second paragraph attaches too. */\n.column.over-limit .count { color: red; }\n")
	if len(sheet.Rules) != 2 || sheet.Rules[0].Doc != "The board screen." {
		t.Fatalf("rules: %+v", sheet.Rules)
	}
	want := "A flag: more cards than\nthe column's WIP limit.\nSecond paragraph attaches too."
	if sheet.Rules[1].Doc != want {
		t.Errorf("rule 1 doc: %q", sheet.Rules[1].Doc)
	}
}

func TestParseTrailingCommentIsNotDoc(t *testing.T) {
	sheet := mustParse(t, ".a { color: red; }   /* trailing remark */\n.b { color: blue; }\n")
	if sheet.Rules[1].Doc != "" {
		t.Errorf("trailing comment leaked into doc: %q", sheet.Rules[1].Doc)
	}
	sheet, _ = Parse(".a { color: red; }\n/* own line */\n.b { color: blue; }\n")
	if sheet.Rules[1].Doc != "own line" {
		t.Errorf("own-line comment: %q", sheet.Rules[1].Doc)
	}
}

func TestParseStatementAtRule(t *testing.T) {
	sheet := mustParse(t, "@import url(theme.css);\n.a { color: red; }\n")
	r := sheet.Rules[0]
	if !r.At || r.Name != "import" || r.Block || r.Text != "@import url(theme.css)" {
		t.Fatalf("import rule: %+v", r)
	}
}

func TestParseCustomPropertyDeclaration(t *testing.T) {
	r := mustParseOne(t, ".a{--accent:#B91C1C;--trail: var(--accent, 4px)}")
	if r.Decls[0].Name != "--accent" || r.Decls[0].ValueSrc != "#B91C1C" || r.Decls[1].ValueSrc != "var(--accent, 4px)" {
		t.Errorf("custom props: %+v", r.Decls)
	}
}

func TestParseErrors(t *testing.T) {
	cases := []struct{ src, want string }{
		{".a { color: red", "unclosed '{'"},
		{".a { color red; }", "has no ':'"},
		{".a { 12px: red; }", "expected a property name"},
		{".a { color: \"unterminated", "unterminated string"},
		{".a { background: url(a b); }", "invalid url()"},
		{".a { color: red; }", ""},
	}
	for _, tc := range cases {
		_, diags := Parse(tc.src)
		if tc.want == "" {
			if len(diags) != 0 {
				t.Errorf("%q: unexpected diags %v", tc.src, diags)
			}
			continue
		}
		if !hasRuleContaining(diags, RuleParseError, tc.want) {
			t.Errorf("%q: no diagnostic mentioning %q in %v", tc.src, tc.want, diags)
		}
	}
}

func TestParseValueSrcKeepsInteriorTrivia(t *testing.T) {
	r, _ := parseOne(t, ".a{grid-template-areas:\n  \"summary summary\"\n  \"files   main\";\n}")
	if r.Decls[0].ValueSrc != "\"summary summary\"\n  \"files   main\"" {
		t.Errorf("value source = %q", r.Decls[0].ValueSrc)
	}
}

func TestParseBOMSourceSlices(t *testing.T) {
	r := mustParseOne(t, "\ufeff.card { --accent: #abc; color: var(--accent); }")
	if r.Text != ".card" || r.Decls[0].ValueSrc != "#abc" || r.Decls[1].ValueSrc != "var(--accent)" {
		t.Errorf("prelude = %q, values = %q and %q", r.Text, r.Decls[0].ValueSrc, r.Decls[1].ValueSrc)
	}
}

func TestParseDeclarationTrivia(t *testing.T) {
	t.Run("before colon", func(t *testing.T) {
		r := mustParseOne(t, ".a { color /* property */ : inherit; }")
		if len(r.Decls) != 1 || r.Decls[0].ValueSrc != "inherit" {
			t.Fatalf("want color declaration, got %v", r.Decls)
		}
	})
	t.Run("inside priority", func(t *testing.T) {
		const src = ".a { outline: 0 /* value */ solid ! /* priority */ IMPORTANT; }"
		r := mustParseOne(t, src)
		if len(r.Decls) != 1 {
			t.Fatalf("want outline declaration, got %v", r.Decls)
		}
		d := r.Decls[0]
		if !d.Important || d.ImpPos != (Pos{1, 35}) || d.ValueSrc != "0 /* value */ solid" {
			t.Errorf("priority = %t at %+v, value = %q", d.Important, d.ImpPos, d.ValueSrc)
		}
		if !hasRuleAtCol(Check("card.style.css", src, KindScoped, nil), RuleImportant, 35) {
			t.Error("missing !important diagnostic at column 35")
		}
	})
}

func TestParsePositions(t *testing.T) {
	r := mustParseOne(t, "\n\n.card .fui-card__body { gap: 0; }")
	if r.Pos != (Pos{3, 1}) || r.Decls[0].Pos != (Pos{3, 25}) {
		t.Errorf("pos: rule=%+v decl=%+v", r.Pos, r.Decls[0].Pos)
	}
}

func TestParseDeclAfterNestedRuleIsError(t *testing.T) {
	sheet, diags := Parse(".a { & { color: var(--color-primary); } color: var(--color-text); }")
	if len(diags) != 1 || diags[0].Rule != RuleParseError || !strings.Contains(diags[0].Message, "declaration after a nested rule") || diags[0].Line != 1 || diags[0].Col != 41 {
		t.Fatalf("unexpected diags: %v", diags)
	}
	if len(sheet.Rules) != 1 || len(sheet.Rules[0].Decls) != 1 || len(sheet.Rules[0].Nested) != 1 {
		t.Fatalf("recovery lost the rule: %+v", sheet.Rules[0])
	}
	if _, clean := Parse(".a { color: red; & { color: blue; } }"); len(clean) != 0 {
		t.Fatalf("clean order flagged: %v", clean)
	}
}

func TestSameScaleValueFoldsASCIIOnly(t *testing.T) {
	if !SameScaleValue("16PX", "1rem") || !SameScaleValue("INHERIT", "inherit") {
		t.Error("an ASCII case difference no longer compares equal")
	}
	if SameScaleValue("İnherit", "inherit") || SameScaleValue("Keep", "keep") {
		t.Error("a Unicode look-alike compared equal to an ASCII value")
	}
}
