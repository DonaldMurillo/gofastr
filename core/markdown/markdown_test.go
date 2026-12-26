package markdown

import (
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/render"
)

var updateGolden = flag.Bool("update", false, "rewrite golden HTML fixtures")

func assertRenderEq(t *testing.T, cases map[string]string) {
	t.Helper()
	for in, want := range cases {
		if got := string(RenderHTML(in)); got != want {
			t.Errorf("RenderHTML(%q):\n got: %q\nwant: %q", in, got, want)
		}
	}
}

func assertRenderP(t *testing.T, cases map[string]string) {
	t.Helper()
	for in, want := range cases {
		if got := string(RenderHTML(in)); got != "<p>"+want+"</p>\n" {
			t.Errorf("RenderHTML(%q) = %q, want %q", in, got, "<p>"+want+"</p>\n")
		}
	}
}

func TestHeadingsEmitIDs(t *testing.T) {
	got := string(RenderHTML("# Hello World\n\n## Sub Section\n"))
	if !strings.Contains(got, `<h1 id="hello-world">Hello World</h1>`) || !strings.Contains(got, `<h2 id="sub-section">Sub Section</h2>`) {
		t.Errorf("headings mismatch: %s", got)
	}
}

func TestRepeatedHeadingIDsAreUniqueWithinDocument(t *testing.T) {
	src := "# Setup\n\n# Setup\n\n> ## Setup\n\n# Other\n\n# Setup\n"
	want := "<h1 id=\"setup\">Setup</h1>\n<h1 id=\"setup-2\">Setup</h1>\n<blockquote>\n<h2 id=\"setup-3\">Setup</h2>\n</blockquote>\n<h1 id=\"other\">Other</h1>\n<h1 id=\"setup-4\">Setup</h1>\n"
	if got := string(RenderHTML(src)); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestHeadingIDCountsResetForEachDocument(t *testing.T) {
	if got := string(RenderHTML("# Setup\n\n# Setup\n")); strings.Count(got, `id="setup"`) != 1 || !strings.Contains(got, `id="setup-2"`) {
		t.Fatalf("first doc IDs: %s", got)
	}
	if got := string(RenderHTML("# Setup\n")); !strings.Contains(got, `<h1 id="setup">Setup</h1>`) || strings.Contains(got, `id="setup-2"`) {
		t.Fatalf("IDs leaked across docs: %s", got)
	}
}

func TestHeadingIDsAvoidCrossSlugCollisions(t *testing.T) {
	want := "<h1 id=\"setup-2\">Setup-2</h1>\n<h1 id=\"setup\">Setup</h1>\n<h1 id=\"setup-3\">Setup</h1>\n"
	if got := string(RenderHTML("# Setup-2\n\n# Setup\n\n# Setup\n")); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestParagraphAndInline(t *testing.T) {
	if got, want := string(RenderHTML("This is **bold** and *italic* and `code`.\n")), "<p>This is <strong>bold</strong> and <em>italic</em> and <code>code</code>.</p>\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestCodeSpanBacktickRuns(t *testing.T) {
	assertRenderEq(t, map[string]string{
		"``a``b":                             "<p><code>a</code>b</p>\n",
		"a ``code with `inside` span`` b":    "<p>a <code>code with `inside` span</code> b</p>\n",
		"x ```y`` z":                         "<p>x ```y`` z</p>\n",
		"a `` unclosed":                      "<p>a `` unclosed</p>\n",
	})
}

func TestFencedCodeEscapesHTML(t *testing.T) {
	got := string(RenderHTML("```go\nfmt.Println(\"<hi>\")\n```\n"))
	if !strings.Contains(got, `<pre tabindex="0"><code class="language-go">`) || !strings.Contains(got, "&lt;hi&gt;") {
		t.Errorf("fenced code mismatch: %s", got)
	}
}

func TestUnorderedAndOrderedLists(t *testing.T) {
	if ul := string(RenderHTML("- one\n- two\n- three\n")); !strings.Contains(ul, "<ul>") || strings.Count(ul, "<li>") != 3 {
		t.Errorf("ul: %s", ul)
	}
	if ol := string(RenderHTML("1. first\n2. second\n")); !strings.Contains(ol, "<ol>") || strings.Count(ol, "<li>") != 2 {
		t.Errorf("ol: %s", ol)
	}
}

func TestBlockquoteRecursesIntoBlock(t *testing.T) {
	if got := string(RenderHTML("> quoted **strong**\n> still quoted\n")); !strings.Contains(got, "<blockquote>") || !strings.Contains(got, "<strong>strong</strong>") {
		t.Errorf("blockquote: %s", got)
	}
}

func TestHorizontalRule(t *testing.T) {
	if got := string(RenderHTML("before\n\n---\n\nafter\n")); !strings.Contains(got, "<hr>") {
		t.Errorf("hr missing: %s", got)
	}
}

func TestLinkAndImage(t *testing.T) {
	got := string(RenderHTML("[GoFastr](https://example.com) and ![logo](/img.png)\n"))
	if !strings.Contains(got, `<a href="https://example.com">GoFastr</a>`) || !strings.Contains(got, `<img src="/img.png" alt="logo">`) {
		t.Errorf("link/image: %s", got)
	}
}

func TestTableWithAlignment(t *testing.T) {
	got := string(RenderHTML("| Name | Score |\n|:-----|------:|\n| A    |    10 |\n| B    |    20 |\n"))
	for _, want := range []string{"<table>", "<thead>", "<tbody>", `class="md-align-left"`, `class="md-align-right"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	if strings.Count(got, "<tr>") != 3 {
		t.Errorf("rows wrong: %s", got)
	}
}

func TestFrontmatterParsing(t *testing.T) {
	doc := Render("---\ntitle: Hello\nauthor: \"Don\"\n---\n\n# Body\n")
	if doc.Frontmatter["title"] != "Hello" || doc.Frontmatter["author"] != "Don" || !strings.Contains(string(doc.HTML), "Body") || doc.Title != "Body" {
		t.Errorf("frontmatter mismatch: %#v title=%q html=%s", doc.Frontmatter, doc.Title, doc.HTML)
	}
}

func TestFrontmatterTitleFallback(t *testing.T) {
	if doc := Render("---\ntitle: Hello\n---\n\nNo heading here.\n"); doc.Title != "Hello" {
		t.Errorf("title = %q, want Hello", doc.Title)
	}
}

func TestRawHTMLIsEscaped(t *testing.T) {
	got := string(RenderHTML("inline <script>alert(1)</script>\n"))
	if strings.Contains(got, "<script>") || !strings.Contains(got, "&lt;script&gt;") {
		t.Errorf("raw HTML: %s", got)
	}
}

func TestEscapedPunctuationLiterals(t *testing.T) {
	got := string(RenderHTML(`literal \*not italic\*` + "\n"))
	if !strings.Contains(got, "*not italic*") || strings.Contains(got, "<em>") {
		t.Errorf("escaped punctuation: %s", got)
	}
}

func TestMixedDocument(t *testing.T) {
	got := string(RenderHTML("# Title\n\nA paragraph with **bold**.\n\n- one\n- two\n\n```\ncode block\n```\n\n> a quote\n"))
	for _, want := range []string{"<h1", "<p>", "<strong>bold</strong>", "<ul>", `<pre tabindex="0"><code>`, "<blockquote>"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestIntrawordUnderscoreIsText(t *testing.T) {
	for in, want := range map[string]string{
		"XDG_DATA_HOME": "XDG_DATA_HOME", "many_to_many and more": "many_to_many and more",
		"a__b__c": "a__b__c", "set _x_ and y_": "set <em>x</em> and y_",
		"_em_ ok": "<em>em</em> ok", "__strong__.": "<strong>strong</strong>.",
		"snake_case_": "snake_case_", "_foo_bar_": "<em>foo_bar</em>",
	} {
		if got := renderInline(in); got != want {
			t.Errorf("renderInline(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEmphasisCloserSkipsLinks(t *testing.T) {
	if got, want := renderInline("*see [docs](http://x/a*) here*"), `<em>see <a href="http://x/a*">docs</a> here</em>`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestLeadingRuleWithProseIsNotFrontmatter(t *testing.T) {
	doc := Render("---\n\nintro text that matters\n\n---\n\nafter divider\n")
	got := string(doc.HTML)
	if !strings.Contains(got, "intro text that matters") || !strings.Contains(got, "after divider") || len(doc.Frontmatter) != 0 {
		t.Errorf("prose/frontmatter mismatch: %#v %q", doc.Frontmatter, got)
	}
}

func TestFrontmatterKeepsYAMLComments(t *testing.T) {
	doc := Render("---\n# generated\ntitle: Hello\n---\n\nbody\n")
	if doc.Frontmatter["title"] != "Hello" || strings.Contains(string(doc.HTML), "generated") {
		t.Errorf("commented frontmatter: %#v %q", doc.Frontmatter, doc.HTML)
	}
}

func TestFrontmatterListStaysOffPage(t *testing.T) {
	for _, in := range []string{
		"---\ntitle: Post\ntags:\n  - go\n  - web\n---\nBody text\n",
		"---\ntitle: Post\ntags:\n- go\n---\nBody text\n",
		"---\ntitle: Post\nsummary: >\n  folded line\n---\nBody text\n",
	} {
		doc := Render(in)
		got := string(doc.HTML)
		if doc.Frontmatter["title"] != "Post" || strings.Contains(got, "title:") || strings.Contains(got, "<hr") || !strings.Contains(got, "Body text") {
			t.Errorf("%q: %#v %q", in, doc.Frontmatter, got)
		}
	}
}

func TestTenDigitOrdinalIsNotAList(t *testing.T) {
	if got := string(RenderHTML("1000000000. item\n1000000001. item2\n")); strings.Contains(got, "<ol") || !strings.Contains(got, "1000000000. item") {
		t.Errorf("10-digit ordinal: %q", got)
	}
	if got := string(RenderHTML("123456789. item\n")); !strings.Contains(got, `<ol start="123456789">`) {
		t.Errorf("9-digit ordinal: %q", got)
	}
	if got := string(RenderHTML("1. a\n1000000000. b\n")); strings.Count(got, "<li>") != 1 {
		t.Errorf("10-digit item: %q", got)
	}
}

func TestFrontmatterBlankKeyIsBody(t *testing.T) {
	for _, in := range []string{"---\n : kept text\n---\nbody\n", "---\n# note\n\t: kept text\n---\nbody\n"} {
		doc := Render(in)
		if got := string(doc.HTML); len(doc.Frontmatter) != 0 || !strings.Contains(got, "kept text") || !strings.Contains(got, "body") {
			t.Errorf("%q: %#v %q", in, doc.Frontmatter, got)
		}
	}
}

func TestParseFenceInfo(t *testing.T) {
	for _, c := range []struct{ in, lang, meta string }{
		{"", "", ""},
		{"go", "go", ""},
		{"  go  ", "go", ""},
		{`go title="main.go"`, "go", `title="main.go"`},
		{"go {1,3-5} showLineNumbers", "go", "{1,3-5} showLineNumbers"},
		{"go\ttitle=x", "go", "title=x"},
		{`title="no language"`, "", `title="no language"`},
	} {
		if got := ParseFenceInfo(c.in); got.Lang != c.lang || got.Meta != c.meta {
			t.Errorf("ParseFenceInfo(%q) = %+v, want {%q, %q}", c.in, got, c.lang, c.meta)
		}
	}
}

func TestFenceOptionsKeepTheLanguageClass(t *testing.T) {
	got := string(RenderHTML("```go title=\"main.go\" showLineNumbers\nx := 1\n```\n"))
	if !strings.Contains(got, `<code class="language-go"`) || !strings.Contains(got, `data-meta="title=&quot;main.go&quot; showLineNumbers"`) {
		t.Errorf("fence options: %s", got)
	}
}

func TestPlainFenceOutputUnchanged(t *testing.T) {
	assertRenderEq(t, map[string]string{
		"```\nx\n```\n":     "<pre tabindex=\"0\"><code>x\n</code></pre>\n",
		"```go\nx\n```\n":   "<pre tabindex=\"0\"><code class=\"language-go\">x\n</code></pre>\n",
		"~~~go\nx\n~~~\n":   "<pre tabindex=\"0\"><code class=\"language-go\">x\n</code></pre>\n",
		"```go\nx\n":        "<pre tabindex=\"0\"><code class=\"language-go\">x\n\n</code></pre>\n",
		"  ```go\nx\n  ```": "<pre tabindex=\"0\"><code class=\"language-go\">x\n</code></pre>\n",
	})
}

func TestLongFenceHoldsAnInnerFence(t *testing.T) {
	got := string(RenderHTML("````md\n```go\nx := 1\n```\n````\n"))
	if strings.Count(got, "<pre") != 1 || !strings.Contains(got, `class="language-md"`) || !strings.Contains(got, "```go") || !strings.Contains(got, "x := 1") {
		t.Fatalf("long fence: %s", got)
	}
}

func TestFenceClosesOnlyOnALongEnoughRun(t *testing.T) {
	if got := string(RenderHTML("`````\n```\n`````\n")); strings.Count(got, "<pre") != 1 || !strings.Contains(got, "```") {
		t.Errorf("short inner run: %s", got)
	}
	if longer := string(RenderHTML("```\nx\n`````\n")); strings.Count(longer, "<pre") != 1 || strings.Contains(longer, "`") {
		t.Errorf("longer close run: %s", longer)
	}
}

func TestInnerOpeningFenceDoesNotClose(t *testing.T) {
	if got := string(RenderHTML("```\n```go\nx\n```\n")); strings.Count(got, "<pre") != 1 {
		t.Errorf("info-carrying run closed block: %s", got)
	}
}

func TestFenceCharsDoNotCross(t *testing.T) {
	if got := string(RenderHTML("~~~\n```\nx\n~~~\n")); strings.Count(got, "<pre") != 1 || !strings.Contains(got, "```") {
		t.Errorf("backtick closed tilde fence: %s", got)
	}
}

func TestFenceMetaAttrEscaped(t *testing.T) {
	for _, info := range []string{`go "><img src=x onerror=alert(1)>`, `go x" onmouseover="alert(1)`} {
		if html := string(RenderHTML("```" + info + "\nbody\n```")); strings.Contains(html, "<img") || strings.Contains(html, `onmouseover="alert`) {
			t.Errorf("SECURITY: [markdown] fence meta broke out: %s", html)
		}
	}
}

func TestShortRunsAreNotFences(t *testing.T) {
	for name, line := range map[string]string{
		"one backtick": "`not a fence", "two backticks": "``not a fence",
		"one tilde": "~not a fence", "two tildes": "~~not a fence",
	} {
		t.Run(name, func(t *testing.T) {
			if _, ok := openFence(line); ok {
				t.Fatalf("openFence(%q) opened", line)
			}
		})
	}
	for _, line := range []string{"```", "~~~", "```go"} {
		if _, ok := openFence(line); !ok {
			t.Fatalf("openFence(%q) did not open", line)
		}
	}
}

func TestTwoBackticksStayInline(t *testing.T) {
	if out := string(Render("``code`` in a sentence\n").HTML); strings.Contains(out, "<pre") {
		t.Fatalf("two-backtick run opened code block: %s", out)
	}
}

func TestOptionOnlyFenceInfo(t *testing.T) {
	for _, info := range []string{`title="notes.txt"`, `title="release notes.txt" showLineNumbers`, `{1,3-5}`} {
		if got := ParseFenceInfo(info); got.Lang != "" || got.Meta != info {
			t.Errorf("ParseFenceInfo(%q) = %+v", info, got)
		}
	}
}

func normalizeGoldenNewlines(value string) string { return strings.ReplaceAll(value, "\r\n", "\n") }

func serializeFrontmatter(fm map[string]string, title string) string {
	keys := make([]string, 0, len(fm))
	for k := range fm {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var sb strings.Builder
	sb.WriteString("Title: " + title + "\n")
	for _, k := range keys {
		sb.WriteString(k + " = " + fm[k] + "\n")
	}
	return sb.String()
}

func TestKitchenSinkGolden(t *testing.T) {
	mdPath := filepath.Join("testdata", "kitchen-sink.md")
	htmlPath := filepath.Join("testdata", "kitchen-sink.html")
	jsonPath := filepath.Join("testdata", "kitchen-sink.frontmatter")
	src, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatalf("read input: %v", err)
	}
	doc := Render(string(src))
	if *updateGolden {
		if err := os.WriteFile(htmlPath, []byte(doc.HTML), 0o644); err != nil {
			t.Fatalf("write golden html: %v", err)
		}
		if err := os.WriteFile(jsonPath, []byte(serializeFrontmatter(doc.Frontmatter, doc.Title)), 0o644); err != nil {
			t.Fatalf("write golden frontmatter: %v", err)
		}
		return
	}
	assertGoldenFile(t, htmlPath, string(doc.HTML))
	assertGoldenFile(t, jsonPath, serializeFrontmatter(doc.Frontmatter, doc.Title))
}

func assertGoldenFile(t *testing.T, path, got string) {
	t.Helper()
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v", path, err)
	}
	if normalizeGoldenNewlines(got) != normalizeGoldenNewlines(string(want)) {
		t.Errorf("golden mismatch for %s", path)
	}
}

func TestNormalizeGoldenNewlines(t *testing.T) {
	if got := normalizeGoldenNewlines("first\r\nsecond\r\n"); got != "first\nsecond\n" {
		t.Fatalf("got %q", got)
	}
}

//gofastr:test-reads docs/
func TestRendersProjectDocs(t *testing.T) {
	docsDir := filepath.Join("..", "..", "docs")
	entries, err := os.ReadDir(docsDir)
	if err != nil {
		t.Skipf("docs dir not available: %v", err)
	}
	checked := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		name := entry.Name()
		t.Run(name, func(t *testing.T) { checkProjectDoc(t, filepath.Join(docsDir, name), name) })
		checked++
	}
	if checked == 0 {
		t.Fatal("no markdown files were rendered")
	}
}

func checkProjectDoc(t *testing.T, path, name string) {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	html := string(Render(string(src)).HTML)
	if html == "" || strings.Contains(html, "<script>") || strings.Contains(html, "<iframe") || (!strings.Contains(html, "<h") && !strings.Contains(html, "<p>")) {
		t.Errorf("%s rendered invalid output", name)
	}
}

func TestMarkdownEscapesLikeRender(t *testing.T) {
	for _, in := range []string{`a&b`, `x<y>z`, `say "hi"`, `it's`, `&amp;`, `'"<>&`} {
		want := render.Escape(in)
		for _, c := range []struct{ src, hold string }{
			{"p " + in, "<p>p " + want + "</p>"},
			{"`" + in + "`", "<code>" + want + "</code>"},
			{"![" + in + "](/i.png)", `alt="` + want + `"`},
		} {
			if got := string(RenderHTML(c.src)); !strings.Contains(got, c.hold) {
				t.Errorf("%q rendered %q, want %q", c.src, got, c.hold)
			}
		}
	}
}

func TestSoftBreakRendersAsNewline(t *testing.T) {
	if got, want := string(RenderHTML("first line\nsecond line\n")), "<p>first line\nsecond line</p>\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestHardBreaksRenderAsBr(t *testing.T) {
	for name, tc := range map[string]struct{ src, want string }{
		"two spaces":   {"first  \nsecond\n", "<p>first<br>\nsecond</p>\n"},
		"many spaces":  {"first     \nsecond\n", "<p>first<br>\nsecond</p>\n"},
		"backslash":    {"first\\\nsecond\n", "<p>first<br>\nsecond</p>\n"},
		"one space":    {"first \nsecond\n", "<p>first\nsecond</p>\n"},
		"list item":    {"- one  \n  two\n", "<ul>\n  <li>one<br>\ntwo</li>\n</ul>\n"},
		"list soft":    {"- one\n  two\n", "<ul>\n  <li>one\ntwo</li>\n</ul>\n"},
		"blockquote":   {"> one\n> two\n", "<blockquote>\n<p>one\ntwo</p>\n</blockquote>\n"},
		"code kept":    {"`a  `\nb\n", "<p><code>a  </code>\nb</p>\n"},
		"trailing end": {"last  \n", "<p>last</p>\n"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := string(RenderHTML(tc.src)); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLinkTitleStaysOutOfTheAddress(t *testing.T) {
	assertRenderP(t, map[string]string{
		`[a](https://x.y "title")`:      `<a href="https://x.y" title="title">a</a>`,
		`[a](https://x.y 'title') b`:    `<a href="https://x.y" title="title">a</a> b`,
		`[a](https://x.y (title))`:      `<a href="https://x.y" title="title">a</a>`,
		`![a](/i.png "title")`:          `<img src="/i.png" alt="a" title="title">`,
		`[![a](/i.png "in")](/l "out")`: `<a href="/l" title="out"><img src="/i.png" alt="a" title="in"></a>`,
		"[a]( /x\n  \"two\nlines\" )":   "<a href=\"/x\" title=\"two\nlines\">a</a>",
		`[a](/x_(y) "t (z)")`:           `<a href="/x_(y)" title="t (z)">a</a>`,
		`*[a](/x "2 * 3*") b*`:          `<em><a href="/x" title="2 * 3*">a</a> b</em>`,
		`[a](/x "say \"hi\" \n")`:       `<a href="/x" title="say &quot;hi&quot; \n">a</a>`,
		`[a](/x "it's <b> & c")`:        `<a href="/x" title="it&#39;s &lt;b&gt; &amp; c">a</a>`,
		`[a](my file.png "t")`:          `<a href="my file.png" title="t">a</a>`,
		`[a](/x "")`:                    `<a href="/x">a</a>`,
	})
}

func TestLinkWithoutATitleKeepsItsAddress(t *testing.T) {
	assertRenderP(t, map[string]string{
		`[a](/x"t")`:           `<a href="/x&quot;t&quot;">a</a>`,
		`[a](/x "a) b")`:       `<a href="/x &quot;a">a</a> b&quot;)`,
		`[a]("t")`:             `<a href="&quot;t&quot;">a</a>`,
		`[a](/x "t)`:           `<a href="/x &quot;t">a</a>`,
		`[a](/x "t" y)`:        `<a href="/x &quot;t&quot; y">a</a>`,
		`[a](/x (t(u)))`:       `<a href="/x (t(u))">a</a>`,
		`[a](my file (1))`:     `<a href="my file (1)">a</a>`,
		`[a](b) and "c" (d)`:   `<a href="b">a</a> and &quot;c&quot; (d)`,
		`[[a](/x "t](b) c")`:   `<a href="b">[a](/x &quot;t</a> c&quot;)`,
		`[[a](/x "t)](/o "u")`: `<a href="/o" title="u"><a href="/x &quot;t">a</a></a>`,
	})
}

func TestMarkdown_LinkTitleKeepsTheURLPolicy(t *testing.T) {
	for in, want := range map[string]string{
		`[a](javascript:alert(1) "t")`:           `<a href="#" title="t">a</a>`,
		"[a](java\tscript:alert(1) 't')":         `<a href="#" title="t">a</a>`,
		`[a](javascript:alert(1) (t))`:           `<a href="#" title="t">a</a>`,
		`![a](javascript:alert(1) "t")`:          `<img src="#" alt="a" title="t">`,
		`![a](data:text/html,x "t")`:             `<img src="#" alt="a" title="t">`,
		`[a](/x '" onmouseover="alert(1)')`:      `<a href="/x" title="&quot; onmouseover=&quot;alert(1)">a</a>`,
		`[a](/x "\"><script>alert(1)</script>")`: `<a href="/x" title="&quot;&gt;&lt;script&gt;alert(1)&lt;/script&gt;">a</a>`,
	} {
		got := string(RenderHTML(in))
		if got != "<p>"+want+"</p>\n" {
			t.Errorf("RenderHTML(%q) = %q, want %q", in, got, want)
		}
		checkRenderedSafe(t, in, got)
	}
}

func TestMarkdown_LinkTitleScanIsLinear(t *testing.T) {
	const n = 100000
	for name, attack := range map[string]string{
		"unclosed double-quoted titles": strings.Repeat(`[a](u ")`, n),
		"unclosed titles, no paren":     strings.Repeat(`[a](u "`, n),
		"escaped quotes":                strings.Repeat(`[a](u "\"\")`, n),
		"alternating quotes":            strings.Repeat(`[a](u ")[b](u ')`, n),
		"paren titles":                  strings.Repeat(`[a](u (`, n) + strings.Repeat(")", n),
		"title then no paren":           strings.Repeat(`[a](u "t" `, n) + ")",
		"words in the address":          "[a](" + strings.Repeat("x ( ", n) + ")",
		"long blank run":                strings.Repeat(`[a](u "t"`+strings.Repeat(" ", 100)+")", n/10),
	} {
		renderWithin(t, name, attack, 5*time.Second)
	}
}

func TestSweepMarkdownLeadingBOMIsDropped(t *testing.T) {
	if doc := Render("\ufeff---\ntitle: T\n---\n# H"); doc.Frontmatter["title"] != "T" || strings.Contains(string(doc.HTML), "\ufeff") {
		t.Fatalf("BOM kept: %q %q", doc.Frontmatter, doc.HTML)
	}
}

func TestSweepMarkdownCRLFIsOneLineBreak(t *testing.T) {
	if got := string(RenderHTML("a\r\nb\r\n\r\nc")); got != "<p>a\nb</p>\n<p>c</p>\n" {
		t.Fatalf("CRLF = %q", got)
	}
}

func TestSweepMarkdownLinkURLNestsParens(t *testing.T) {
	if got := string(RenderHTML("[x](https://e.test/a_(b_(c)))")); !strings.Contains(got, `href="https://e.test/a_(b_(c))"`) {
		t.Fatalf("nested parens = %q", got)
	}
}

func TestSweepMarkdownImagePolicyIsImageSource(t *testing.T) {
	if got := string(RenderHTML("![x](data:image/png;base64,AAAA)")); !strings.Contains(got, `src="data:image/png;base64,AAAA"`) {
		t.Fatalf("raster data image refused: %q", got)
	}
	if got := string(RenderHTML("![x](mailto:a@b.test)")); !strings.Contains(got, `src="#"`) {
		t.Fatalf("mailto image kept: %q", got)
	}
}

func TestSweepMarkdownLinkURLDropsControlBytes(t *testing.T) {
	if got := string(RenderHTML("[a](https://e.test/a\tb)")); !strings.Contains(got, `href="https://e.test/ab"`) {
		t.Fatalf("tab inside URL = %q", got)
	}
}

func TestSweepMarkdownLinkParenPastWindowIsNoLink(t *testing.T) {
	if got := string(RenderHTML("[x [a](b](c)")); got != "<p><a href=\"c\">x [a](b</a></p>\n" {
		t.Fatalf("paren past window = %q", got)
	}
}

func TestSweepMarkdownIndentedCommentOpenerIsText(t *testing.T) {
	if got := string(RenderHTML("    <!-- note -->")); !strings.Contains(got, "&lt;!-- note --&gt;") {
		t.Fatalf("indented comment = %q", got)
	}
}

func TestSweepMarkdownListCommentMaySpanUnindentedLines(t *testing.T) {
	if got := string(RenderHTML("- a\n  <!--\nnote\n-->\n- b\n")); strings.Contains(got, "note") || !strings.Contains(got, "<li>b</li>") {
		t.Fatalf("list comment = %q", got)
	}
}

func TestBackticksInFenceInfo(t *testing.T) {
	if _, ok := openFence("```example `literal`"); ok {
		t.Fatal("backtick fence accepted backticks in info")
	}
	if _, ok := openFence("~~~example `literal`"); !ok {
		t.Fatal("tilde fence rejected backticks in info")
	}
}

func TestFrontmatterIgnoresNestedFields(t *testing.T) {
	if fields, _ := splitFrontmatter("---\nmetadata:\n  title: nested\ntitle: top level\n---\n"); fields["title"] != "top level" {
		t.Fatalf("title = %q", fields["title"])
	}
}

func TestHeadingKeepsLiteralLeadingHash(t *testing.T) {
	if got := Render("# #hashtag").Title; got != "#hashtag" {
		t.Fatalf("title = %q", got)
	}
}

func TestOrderedListKeepsStartingNumber(t *testing.T) {
	if got := string(Render("7. Seven\n8. Eight").HTML); !strings.Contains(got, `<ol start="7">`) {
		t.Fatalf("ordered list = %s", got)
	}
}

func TestClosedHeadingOmitsClosingHashes(t *testing.T) {
	if got := string(Render("## Installation ###\n\n## C#").HTML); !strings.Contains(got, ">Installation</h2>") || !strings.Contains(got, ">C#</h2>") {
		t.Fatalf("headings = %s", got)
	}
}

func TestBlockquoteMarkerCanTouchContent(t *testing.T) {
	if got := string(Render(">Quoted\n\nordinary > comparison").HTML); !strings.Contains(got, "<blockquote>\n<p>Quoted</p>") {
		t.Fatalf("blockquote = %s", got)
	}
}

func TestTablePreservesEscapedPipeInCell(t *testing.T) {
	if got := string(Render("| Value |\n| --- |\n| a\\|b |").HTML); !strings.Contains(got, "<td>a|b</td>") {
		t.Fatalf("escaped pipe = %s", got)
	}
}

func TestTableNeedsOneSeparatorPerHeader(t *testing.T) {
	if got := string(Render("| A | B |\n| --- |\n| x | y |").HTML); strings.Contains(got, "<table>") {
		t.Fatalf("mismatched table = %s", got)
	}
}

func TestIndentedFenceRemovesItsOwnIndent(t *testing.T) {
	if got := string(Render("  ```\n  first\n    second\n  ```").HTML); !strings.Contains(got, "<code>first\n  second\n</code>") {
		t.Fatalf("indented fence = %s", got)
	}
}
