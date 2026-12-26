package markdown

import (
	"os"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
)

func renderWithin(t *testing.T, name, input string, budget time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() { _ = RenderHTML(input); close(done) }()
	select {
	case <-done:
	case <-time.After(budget):
		t.Fatalf("SECURITY: [markdown] %s exceeded %s on %d-byte input", name, budget, len(input))
	}
}

func TestMarkdown_NestedBlockquoteBounded(t *testing.T) {
	if got := string(RenderHTML("> hello\n> world")); !strings.Contains(got, "<blockquote>") {
		t.Fatalf("expected blockquote: %s", got)
	}
	renderWithin(t, "nested blockquote", strings.Repeat("> ", 40000)+"x", 1500*time.Millisecond)
}

func TestMarkdown_NonAdvancingBlockquoteTerminates(t *testing.T) {
	for _, in := range []string{"\f>", "\v>", "\f> a", "\u00a0>"} {
		renderWithin(t, "non-advancing blockquote", in, 500*time.Millisecond)
	}
}

func TestMarkdown_MalformedTableNoPanic(t *testing.T) {
	for _, in := range []string{"|\n||:", "|\n|:-:|:-:|", "a|b\n|", "|\n|||||"} {
		_ = RenderHTML(in)
	}
}

func TestMarkdown_UnmatchedEmphasisBounded(t *testing.T) {
	if got := string(RenderHTML("*hi*")); !strings.Contains(got, "<em>hi</em>") {
		t.Fatalf("expected <em>: %s", got)
	}
	renderWithin(t, "unmatched emphasis", strings.Repeat("_", 200000)+"x", 1500*time.Millisecond)
}

func TestMarkdown_NestedInlineBounded(t *testing.T) {
	if got := string(RenderHTML("[*hi*](u)")); !strings.Contains(got, `<a href="u"><em>hi</em></a>`) {
		t.Fatalf("expected nested link/em: %s", got)
	}
	const n = 200000
	renderWithin(t, "nested links", strings.Repeat("[", n)+"x"+strings.Repeat("](u)", n), 1500*time.Millisecond)
	renderWithin(t, "nested emphasis", strings.Repeat("*", n)+"x"+strings.Repeat("*", n), 1500*time.Millisecond)
}

func TestMarkdown_UnpairedBacktickTailBounded(t *testing.T) {
	if got := string(RenderHTML("a `code` b")); !strings.Contains(got, "<code>code</code>") {
		t.Fatalf("expected inline code: %s", got)
	}
	if got := string(RenderHTML("a `` unclosed")); strings.Contains(got, "<code>") {
		t.Fatalf("unpaired backticks opened code span: %s", got)
	}
	renderWithin(t, "unpaired backtick run + tail", "a"+strings.Repeat("`", 48*1024)+strings.Repeat("x", 48*1024), 1500*time.Millisecond)
}

func bestRenderTime(in string, samples int, ceiling time.Duration) time.Duration {
	lo := time.Duration(1 << 62)
	for range samples {
		start := time.Now()
		_ = RenderHTML(in)
		d := time.Since(start)
		if d < lo {
			lo = d
		}
		if d > ceiling {
			return d
		}
	}
	return lo
}

func TestMarkdown_UnpairedBacktickTailScaling(t *testing.T) {
	if testing.Short() {
		t.Skip("timing test")
	}
	ladder := os.Getenv("MARKDOWN_SCALING_LADDER") == "1"
	const firstShotCeiling = 3 * time.Second
	const samples = 3
	var prev time.Duration
	for i, sz := range []int{256 * 1024, 512 * 1024, 1024 * 1024, 2048 * 1024} {
		elapsed := bestRenderTime("a"+strings.Repeat("`", sz)+strings.Repeat("x", sz), samples, firstShotCeiling)
		t.Logf("run=%d tail=%d best-of-%d %v", sz, sz, samples, elapsed)
		if elapsed > firstShotCeiling {
			t.Fatalf("SECURITY: [markdown] %d-byte run+tail took %v > %v", sz, elapsed, firstShotCeiling)
		}
		if ladder && i > 0 && prev > 0 && float64(elapsed)/float64(prev) > 3.5 {
			t.Fatalf("SECURITY: [markdown] super-linear ratio %.1fx", float64(elapsed)/float64(prev))
		}
		prev = elapsed
	}
}

func TestMarkdown_DistinctBacktickRunLengthsBounded(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("*")
	for l := 1; l <= 1414; l++ {
		sb.WriteString(strings.Repeat("`", l))
		sb.WriteString("x")
	}
	renderWithin(t, "distinct-length backtick runs", sb.String(), 1500*time.Millisecond)
}

func TestMarkdown_GiantBacktickRunNoInt32Wrap(t *testing.T) {
	if os.Getenv("MARKDOWN_BIGINPUT") != "1" {
		t.Skip("allocates a >2 GiB block; opt in with MARKDOWN_BIGINPUT=1")
	}
	runLen := 1<<31 + 2
	got := string(Render("x" + strings.Repeat("`", runLen)).HTML)
	if !strings.HasPrefix(got, "<p>x``") || !strings.HasSuffix(got, "```</p>\n") || len(got) != len("<p>x")+runLen+len("</p>\n") {
		t.Fatalf("giant run mangled: len=%d", len(got))
	}
}

func TestMarkdown_UnclosedCommentsLinear(t *testing.T) {
	renderWithin(t, "unclosed comments", strings.Repeat("<!--\n", 40000), 1500*time.Millisecond)
	renderWithin(t, "close with trailing text", strings.Repeat("<!--\n", 40000)+"--> x\n", 1500*time.Millisecond)
	renderWithin(t, "openers in a list item", "- a\n"+strings.Repeat("  <!--\n", 40000)+"--> x\n", 1500*time.Millisecond)
	renderWithin(t, "openers with text", strings.Repeat("<!-- a\n", 40000)+"b --> c\n", 1500*time.Millisecond)
	renderWithin(t, "long close line", strings.Repeat("<!--\n", 40000)+"--> x"+strings.Repeat(" ", 1<<20)+"\n", 1500*time.Millisecond)
}

func TestMarkdown_UnclosedLinkLinear(t *testing.T) {
	for in, want := range map[string]string{
		"[a](u)": `<a href="u">a</a>`, "![a](i.png)": `<img src="i.png" alt="a">`,
		"[a [b] c](u)": `<a href="u">a [b] c</a>`, "[[a](u)": `[<a href="u">a</a>`,
		"[a] [b](u)": `[a] <a href="u">b</a>`, "[a](u) [b](v)": `<a href="u">a</a> <a href="v">b</a>`,
		"[a](u [b](v)": `<a href="u [b](v">a</a>`, "x ] [a](u) ]": `x ] <a href="u">a</a> ]`,
		"[a]](u)": `[a]](u)`, "[*b*](u) [c](w": `<a href="u"><em>b</em></a> [c](w`,
	} {
		if got := string(RenderHTML(in)); !strings.Contains(got, want) {
			t.Errorf("RenderHTML(%q) = %q, want %q", in, got, want)
		}
	}
	const n = 100000
	for name, attack := range map[string]string{
		"unclosed [": strings.Repeat("[", 2*n), "unclosed ](": strings.Repeat("[x](", n),
		"brackets no paren": strings.Repeat("[", n) + strings.Repeat("]", n), "unclosed ![": strings.Repeat("![", n),
		"unclosed image ](": strings.Repeat("![x](", n), "bracket then text": strings.Repeat("[", n) + strings.Repeat("x", n),
		"closed text no (": strings.Repeat("[x]", n), "paren far after ](": strings.Repeat("[x](", n) + ")",
		"one ]( many openers": strings.Repeat("[", n) + "](" + strings.Repeat("x", n),
	} {
		renderWithin(t, name, attack, 1500*time.Millisecond)
	}
}

func TestNestedLinksShareIndex(t *testing.T) {
	const n = 200000
	in := strings.Repeat("[", n) + "x" + strings.Repeat("](u)", n)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	RenderHTML(in)
	runtime.ReadMemStats(&after)
	if got, maxAlloc := after.TotalAlloc-before.TotalAlloc, uint64(400*len(in)); got > maxAlloc {
		t.Fatalf("nested links allocated %d MB > %d MB", got>>20, maxAlloc>>20)
	}
}

func TestLinkWindowStopsAtItsEnd(t *testing.T) {
	assertRenderP(t, map[string]string{
		"[[a](b](c)": `<a href="c">[a](b</a>`, "*[a*](u)": `*<a href="u">a*</a>`,
		"*[a](b*)": `*<a href="b*">a</a>`, "*[*a*](b)*": `<em><a href="b"><em>a</em></a></em>`,
		"[[a](b)](c)": `<a href="c"><a href="b">a</a></a>`,
	})
}

func TestMarkdown_XSSInLinkTarget(t *testing.T) {
	if out := string(Render(`[click me](javascript:alert(1))`).HTML); strings.Contains(out, `href="javascript:alert(1)"`) {
		t.Errorf("SECURITY: [markdown] javascript href: %s", out)
	}
}

func TestMarkdown_XSSInImageData(t *testing.T) {
	if out := string(Render(`![img](javascript:alert(1))`).HTML); strings.Contains(out, `src="javascript:alert(1)"`) {
		t.Errorf("SECURITY: [markdown] javascript img src: %s", out)
	}
}

func TestMarkdown_HTMLTagEscaped(t *testing.T) {
	if out := string(Render(`Hello <script>alert('xss')</script> world`).HTML); strings.Contains(out, "<script>") {
		t.Errorf("SECURITY: [markdown] raw <script>: %s", out)
	}
}

func TestMarkdown_CodeBlockEscaped(t *testing.T) {
	if out := string(Render("```\n<script>alert('xss')</script>\n```").HTML); strings.Contains(out, "<script>alert") && !strings.Contains(out, "&lt;script&gt;") {
		t.Errorf("SECURITY: [markdown] code block unescaped: %s", out)
	}
}

func TestMarkdown_InlineCodeEscaped(t *testing.T) {
	if out := string(Render("Here is `<script>alert(1)</script>` inline code").HTML); strings.Contains(out, "<script>alert") && !strings.Contains(out, "&lt;script&gt;") {
		t.Errorf("SECURITY: [markdown] inline code unescaped: %s", out)
	}
}

func TestMarkdown_HeadingIDSanitized(t *testing.T) {
	out := string(Render(`# Hello "World" <script>`).HTML)
	if strings.Contains(out, `<script>`) {
		t.Errorf("unescaped heading: %s", out)
	}
	if _, after, ok := strings.Cut(out, `id="`); ok {
		if id, _, ok := strings.Cut(after, `"`); ok && strings.ContainsAny(id, `"<>&'`) {
			t.Errorf("dangerous heading ID %q", id)
		}
	}
}

func TestMarkdown_ImageEventHandlers(t *testing.T) {
	out := string(Render(`![a](" onerror="alert(1))`).HTML)
	_, rest, ok := strings.Cut(out, "<img ")
	if !ok {
		t.Fatalf("expected <img>: %s", out)
	}
	tag, _, ok := strings.Cut(rest, ">")
	if !ok {
		t.Fatalf("malformed <img>: %s", out)
	}
	if n := strings.Count(tag, `"`); n != 4 {
		t.Errorf("SECURITY: [markdown] img tag has %d quotes: %s", n, tag)
	}
}

func TestMarkdown_DataURIImage(t *testing.T) {
	if out := string(Render(`![xss](data:text/html,<script>alert(1)</script>)`).HTML); strings.Contains(out, `src="data:text/html,<script>`) {
		t.Errorf("SECURITY: [markdown] data:text/html in img: %s", out)
	}
}

func TestMarkdown_FrontmatterNotInOutput(t *testing.T) {
	if out := string(Render("---\nsecret: super-secret-key\npassword: admin123\n---\n# Hello").HTML); strings.Contains(out, "super-secret-key") || strings.Contains(out, "admin123") {
		t.Errorf("SECURITY: [markdown] frontmatter leaked: %s", out)
	}
}

func TestMarkdown_LinkDataURIVerify(t *testing.T) {
	if out := string(Render(`[click](data:text/html,<h1>Hello</h1>)`).HTML); strings.Contains(out, `href="data:text/html`) {
		t.Errorf("SECURITY: [markdown] data:text/html in link: %s", out)
	}
}

func TestMarkdown_SchemeInteriorControlChar(t *testing.T) {
	for _, ctrl := range []string{"\t", "\n", "\r", "\x00"} {
		for _, src := range []string{"[x](java" + ctrl + "script:alert(1))", "![x](java" + ctrl + "script:alert(1))"} {
			out := string(Render(src).HTML)
			deScripted := strings.ToLower(strings.ReplaceAll(out, ctrl, ""))
			if strings.Contains(deScripted, "java") && strings.Contains(deScripted, "script:alert") && !strings.Contains(deScripted, `="#"`) {
				t.Errorf("SECURITY: [markdown] control byte %q smuggled scheme: %s", ctrl, out)
			}
		}
	}
}

func TestMarkdown_FenceInfoAttrEscaped(t *testing.T) {
	if clean := string(Render("```go\nx := 1\n```").HTML); !strings.Contains(clean, `class="language-go"`) {
		t.Errorf("expected language-go: %s", clean)
	}
	for _, info := range []string{`"><img src=x onerror=alert(1)>`, `go"><script>alert(1)</script>`, `x" onmouseover="alert(1)`} {
		if out := string(Render("```" + info + "\nbody\n```").HTML); strings.Contains(out, "<img") || strings.Contains(out, "<script") {
			t.Errorf("SECURITY: [markdown] fence info broke out: %s", out)
		}
	}
}

func checkTableCellSafe(t *testing.T, d string) {
	t.Helper()
	out := string(RenderHTML(d))
	if strings.Contains(out, "<script") || strings.Contains(out, "<img src=x") || strings.Contains(out, `href="javascript:`) {
		t.Errorf("SECURITY: [markdown] table cell unsafe for %q: %s", d, out)
	}
	if _, rest, ok := strings.Cut(out, "<img"); ok {
		if tag, _, ok := strings.Cut(rest, ">"); ok && strings.Contains(tag, `" onerror=`) {
			t.Errorf("SECURITY: [markdown] img attr breakout: %s", tag)
		}
	}
}

func TestMarkdown_TableCellsEscapeInline(t *testing.T) {
	for _, d := range []string{
		"| h |\n| --- |\n| <script>alert(1)</script> |",
		"| h |\n| --- |\n| [x](javascript:alert(1)) |",
		"| h |\n| --- |\n| ![o](x\" onerror=\"alert(1)) |",
		"| <img src=x onerror=alert(1)> |\n| --- |\n| c |",
	} {
		checkTableCellSafe(t, d)
	}
	if out := string(RenderHTML("| a | b |\n| --- |\n| 1 | 2 |")); strings.Contains(out, "<table>") {
		t.Errorf("bad table accepted: %s", out)
	}
	if out := string(RenderHTML("| a | b |\n| --- | --- |\n| 1 | 2 |")); !strings.Contains(out, "<td>1</td>") {
		t.Errorf("ordinary table broken: %s", out)
	}
}

func checkAlignClasses(t *testing.T, re *regexp.Regexp, want, d string) {
	t.Helper()
	out := string(RenderHTML(d))
	if want == "none" && strings.Contains(out, "md-align-") {
		t.Errorf("plain delimiter gained class: %s", out)
	} else if want != "none" && !strings.Contains(out, `class="md-align-`+want+`"`) {
		t.Errorf("delimiter %s missing class: %s", want, out)
	}
	for _, m := range re.FindAllString(out, -1) {
		if m != `class="md-align-left"` && m != `class="md-align-right"` && m != `class="md-align-center"` {
			t.Errorf("SECURITY: [markdown] non-enum class %q", m)
		}
	}
}

func TestMarkdown_TableAlignClassFixedSet(t *testing.T) {
	classRe := regexp.MustCompile(`class="[^"]*"`)
	for want, d := range map[string]string{
		"left": "| h |\n| :--- |\n| c |", "right": "| h |\n| ---: |\n| c |",
		"center": "| h |\n| :--: |\n| c |", "none": "| h |\n| --- |\n| c |",
	} {
		checkAlignClasses(t, classRe, want, d)
	}
	for _, d := range []string{"| h |\n| :javascript:x: |\n| c |", "| h |\n| :\"onmouseover=\"alert(1): |\n| c |"} {
		if out := string(RenderHTML(d)); strings.Contains(out, "<table") || strings.Contains(out, `class="`) {
			t.Errorf("SECURITY: [markdown] hostile delimiter became table: %s", out)
		}
	}
}

func TestMarkdown_LinkURLBoundaryShapes(t *testing.T) {
	for _, d := range []string{
		"[t](javascript:alert(1))x)", "[t]( javascript:alert(1) )", "[t](JaVaScRiPt:alert(1))",
		"[t](data:image/svg+xml;base64,AAAA)", "[t](vbscript:msgbox)",
	} {
		lower := strings.ToLower(string(RenderHTML(d)))
		for _, scheme := range []string{`href="javascript:`, `href="vbscript:`, `href="data:image/svg`, `href="data:text/html`} {
			if strings.Contains(lower, scheme) {
				t.Errorf("SECURITY: [markdown] smuggled %q in %s", scheme, lower)
			}
		}
	}
	if out := string(RenderHTML("[t](https://example.com/a(b))")); !strings.Contains(out, `href="https://example.com/a(b)"`) {
		t.Errorf("safe URL mangled: %s", out)
	}
}

func TestMarkdown_FrontmatterDelimShapes(t *testing.T) {
	out := string(Render("--- \ntitle: \"<script>alert(1)</script>\"\n--- \nbody text\n").HTML)
	if strings.Contains(out, "<script") || !strings.Contains(out, "body text") {
		t.Errorf("padded frontmatter: %s", out)
	}
	if out = string(Render("---\ntitle: \"<img src=x onerror=alert(1)>\"\nno closing delimiter").HTML); strings.Contains(out, "<img src=x") {
		t.Errorf("unclosed frontmatter executed: %s", out)
	}
	if out = string(Render("---\nx: [link](javascript:alert(1))\n---\nok").HTML); strings.Contains(out, `href="javascript:`) || strings.Contains(out, "<script") {
		t.Errorf("frontmatter rendered live markup: %s", out)
	}
}

func TestFrontmatterDupKeysNotLastWins(t *testing.T) {
	doc := Render("---\ntitle: Safe Title\ntitle: EVIL<title>\n---\nbody text\n")
	if doc.Frontmatter["title"] != "Safe Title" || strings.Contains(string(doc.HTML), "EVIL") {
		t.Errorf("dup key: %q %s", doc.Frontmatter["title"], doc.HTML)
	}
	if doc = Render("---\ntitle: First\ntitle: Second\n---\n\nNo heading here.\n"); doc.Title != "First" {
		t.Errorf("Title = %q, want First", doc.Title)
	}
	if doc = Render("---\ntitle: Only\nauthor: Don\n---\n\nNo heading here.\n"); doc.Title != "Only" {
		t.Errorf("single title = %q", doc.Title)
	}
}

var (
	hrefAttrRe = regexp.MustCompile(`<a href="([^"]*)"`)
	srcAttrRe  = regexp.MustCompile(`<img src="([^"]*)"`)
)

func firstAttrVal(t *testing.T, re *regexp.Regexp, out string) string {
	t.Helper()
	m := re.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no match in %q", out)
	}
	return m[1]
}

func TestMarkdownAnchorSchemeAllowlist(t *testing.T) {
	for _, u := range []string{"//evil.example", "file:///etc/passwd", "ftp://evil.example/x", "blob:https://evil.example/1", "ws://evil.example/ws"} {
		if href := firstAttrVal(t, hrefAttrRe, string(RenderHTML("[x]("+u+")"))); href != "#" && !urlsafe.OK(href, urlsafe.Anchor) {
			t.Errorf("href %q from %q fails urlsafe Anchor", href, u)
		}
	}
}

func TestMarkdownImageSchemeAllowlist(t *testing.T) {
	for _, u := range []string{"//evil.example/a.png", "file:///etc/passwd.png", "blob:https://evil.example/1", "ws://evil.example/a.png"} {
		if src := firstAttrVal(t, srcAttrRe, string(RenderHTML("![x]("+u+")"))); src != "#" && !urlsafe.OK(src, urlsafe.ImageSource) {
			t.Errorf("src %q from %q fails urlsafe ImageSource", src, u)
		}
	}
}

var (
	mdTags = map[string]bool{
		"p": true, "a": true, "img": true, "code": true, "pre": true, "em": true,
		"strong": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true,
		"h6": true, "ul": true, "ol": true, "li": true, "blockquote": true,
		"table": true, "thead": true, "tbody": true, "tr": true, "th": true,
		"td": true, "hr": true, "br": true,
	}
	mdAttrs = map[string]bool{
		"href": true, "src": true, "alt": true, "id": true, "class": true,
		"tabindex": true, "data-meta": true, "start": true, "title": true,
	}
)

func checkTokenAttrs(t *testing.T, input, out string, tok html.Token) {
	t.Helper()
	if !mdTags[tok.Data] {
		t.Fatalf("input %q produced tag <%s> in %q", input, tok.Data, out)
	}
	for _, a := range tok.Attr {
		if !mdAttrs[a.Key] {
			t.Fatalf("input %q produced attr %s on <%s> in %q", input, a.Key, tok.Data, out)
		}
		if a.Key == "href" && a.Val != "#" && !urlsafe.OK(a.Val, urlsafe.Anchor) {
			t.Fatalf("input %q produced href %q in %q", input, a.Val, out)
		}
		if a.Key == "src" && a.Val != "#" && !urlsafe.OK(a.Val, urlsafe.ImageSource) {
			t.Fatalf("input %q produced src %q in %q", input, a.Val, out)
		}
	}
}

func checkRenderedSafe(t *testing.T, input, out string) {
	t.Helper()
	z := html.NewTokenizer(strings.NewReader(out))
	for {
		switch tt := z.Next(); tt {
		case html.ErrorToken:
			return
		case html.CommentToken, html.DoctypeToken:
			t.Fatalf("input %q produced %v in %q", input, tt, out)
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			checkTokenAttrs(t, input, out, z.Token())
		}
	}
}

func checkTitleTags(t *testing.T, input, out string) {
	t.Helper()
	z := html.NewTokenizer(strings.NewReader(out))
	for tt := z.Next(); tt != html.ErrorToken; tt = z.Next() {
		tok := z.Token()
		for _, a := range tok.Attr {
			if a.Key == "title" && tok.Data != "a" && tok.Data != "img" {
				t.Fatalf("input %q produced title on <%s> in %q", input, tok.Data, out)
			}
		}
	}
}

func FuzzRenderHTMLSafe(f *testing.F) {
	for _, s := range []string{
		"<script>alert(1)</script>", "[x](javascript:alert(1))", "![x](data:text/html,<script>)",
		"[x](java\tscript:alert(1))", "[x](&#106;avascript:alert(1))", `[x]("onmouseover=alert(1) x=")`,
		"```\"><img src=x onerror=alert(1)>\nx\n```", "# <img src=x>", "| a | b |\n|:-|-:|\n| <b> | c |",
		`[a](/\evil.com)`, "[![a](x)](javascript:1)", "[a](//evil.com)", "<!-- x -->",
		`![a](data:image/png;base64,AAAA" onerror="x)`, "`<a>`", "*<i>*",
		`[a](javascript:alert(1) "t")`, `![a](/x '" onerror="alert(1)')`, `[a](/x (<b title=1>))`, `[a](/x "\"><script>")`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, input string) {
		out := string(RenderHTML(input))
		checkRenderedSafe(t, input, out)
		checkTitleTags(t, input, out)
	})
}

func FuzzRenderHTML(f *testing.F) {
	for _, s := range []string{
		"", "# hi", "plain text", "> > > > > x", strings.Repeat("> ", 500) + "x",
		strings.Repeat("*", 1000), strings.Repeat("[", 500) + "a", "[a](javascript:alert(1))",
		"```\n<script>\n```", "---\ntitle: x\n---\nbody", strings.Repeat("_a_", 500),
	} {
		f.Add(s)
	}
	f.Fuzz(func(_ *testing.T, input string) { _ = RenderHTML(input) })
}
