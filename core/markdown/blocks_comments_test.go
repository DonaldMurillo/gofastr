//gofastr:test-reads docs/

package markdown

import (
	"flag"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
	"golang.org/x/net/html"
)

func TestNestedListRendersAsList(t *testing.T) {
	got := string(RenderHTML("- item\n  - nested\n    wrapped\n  - nested2\n- two"))
	want := "<ul>\n  <li>item\n<ul>\n  <li>nested\nwrapped</li>\n  <li>nested2</li>\n</ul>\n</li>\n  <li>two</li>\n</ul>\n"
	if got != want {
		t.Fatalf("nested list:\n got %q\nwant %q", got, want)
	}
	if ordered := string(RenderHTML("1. one\n   - a\n   - b\n2. two")); strings.Count(ordered, "<ol>") != 1 || strings.Count(ordered, "<ul>") != 1 || strings.Contains(ordered, "- a") {
		t.Fatalf("bullets under numbered step: %q", ordered)
	}
}

func TestFenceUnderListItem(t *testing.T) {
	got := string(RenderHTML("- **Type**: the shape:\n  ```go\n  type T struct {\n      A int\n  }\n  ```\n- next"))
	want := "<ul>\n  <li><strong>Type</strong>: the shape:\n<pre tabindex=\"0\"><code class=\"language-go\">type T struct {\n    A int\n}\n</code></pre>\n</li>\n  <li>next</li>\n</ul>\n"
	if got != want {
		t.Fatalf("fence in item:\n got %q\nwant %q", got, want)
	}
	steps := string(RenderHTML("1. Install:\n\n   ```sh\n   go install x\n   ```\n\n2. Run it.\n"))
	if strings.Count(steps, "<ol") != 1 || strings.Count(steps, "<li>") != 2 || !strings.Contains(steps, "<code class=\"language-sh\">go install x\n</code>") {
		t.Fatalf("fence under step 1: %q", steps)
	}
}

func TestBlockOnAnItemsFirstLine(t *testing.T) {
	const code = "<pre tabindex=\"0\"><code class=\"language-go\">x := 1\n\n  y()\n</code></pre>\n"
	assertRenderEq(t, map[string]string{
		"- ```go\n  x := 1\n\n    y()\n  ```\n- two":      "<ul>\n  <li>" + code + "</li>\n  <li>two</li>\n</ul>\n",
		"1. ```go\n   x := 1\n\n     y()\n   ```\n2. two": "<ol>\n  <li>" + code + "</li>\n  <li>two</li>\n</ol>\n",
		"* ~~~go\n  x := 1\n\n    y()\n  ~~~\n  after":    "<ul>\n  <li>" + code + "<p>after</p>\n</li>\n</ul>\n",
		"- ```\n  a\n- two":                               "<ul>\n  <li><pre tabindex=\"0\"><code>a\n</code></pre>\n</li>\n  <li>two</li>\n</ul>\n",
		"- ```":                                           "<ul>\n  <li><pre tabindex=\"0\"><code></code></pre>\n</li>\n</ul>\n",
		"- # Setup\n  text":                               "<ul>\n  <li><h1 id=\"setup\">Setup</h1>\n<p>text</p>\n</li>\n</ul>\n",
		"- > quoted\n  > more":                            "<ul>\n  <li><blockquote>\n<p>quoted\nmore</p>\n</blockquote>\n</li>\n</ul>\n",
		"- - a\n  - b\n- c":                               "<ul>\n  <li><ul>\n  <li>a</li>\n  <li>b</li>\n</ul>\n</li>\n  <li>c</li>\n</ul>\n",
		"1. - a\n   - b":                                  "<ol>\n  <li><ul>\n  <li>a</li>\n  <li>b</li>\n</ul>\n</li>\n</ol>\n",
		"- 3. a\n  4. b":                                  "<ul>\n  <li><ol start=\"3\">\n  <li>a</li>\n  <li>b</li>\n</ol>\n</li>\n</ul>\n",
		"- | a | b |\n  |--|--|\n  | 1 | 2 |":             "<ul>\n  <li><table>\n<thead>\n<tr><th>a</th><th>b</th></tr>\n</thead>\n<tbody>\n<tr><td>1</td><td>2</td></tr>\n</tbody>\n</table>\n</li>\n</ul>\n",
		"- * * *":                                         "<ul>\n  <li><hr>\n</li>\n</ul>\n",
		"- <!-- note -->\n  text":                         "<ul>\n  <li><p>text</p>\n</li>\n</ul>\n",
		"- `x` and\n  more\n- #1\n- 3.5\n- -1\n- [ ] todo\n- a | b": "<ul>\n  <li><code>x</code> and\nmore</li>\n  <li>#1</li>\n  <li>3.5</li>\n  <li>-1</li>\n  <li>[ ] todo</li>\n  <li>a | b</li>\n</ul>\n",
	})
}

func TestMarkersOnOneLineAreBounded(t *testing.T) {
	renderWithin(t, "markers on one line", strings.Repeat("- ", 50000)+"x", 5*time.Second)
	if n := strings.Count(string(RenderHTML(strings.Repeat("- ", 50)+"x")), "<ul>"); n != maxBlockquoteDepth {
		t.Errorf("rendered %d lists, want %d", n, maxBlockquoteDepth)
	}
}

func TestBlankLineBetweenItemsKeepsOneList(t *testing.T) {
	for _, src := range []string{"1. a\n\n2. b\n", "- a\n\n- b\n"} {
		if got := string(RenderHTML(src)); strings.Count(got, "<li>") != 2 || strings.Count(got, "</ol>")+strings.Count(got, "</ul>") != 1 {
			t.Errorf("%q = %q", src, got)
		}
	}
	if got := string(RenderHTML("- a\n\ntext\n")); got != "<ul>\n  <li>a</li>\n</ul>\n<p>text</p>\n" {
		t.Errorf("paragraph after list: %q", got)
	}
}

func TestOrderedListStart(t *testing.T) {
	if got := string(RenderHTML("1. a\n\ntext between\n\n2. b\n3. c\n")); !strings.Contains(got, "<ol>\n  <li>a</li>") || !strings.Contains(got, "<ol start=\"2\">\n  <li>b</li>\n  <li>c</li>") {
		t.Fatalf("resumed list: %q", got)
	}
}

func TestIndentedListSiblings(t *testing.T) {
	if got := string(RenderHTML("  - a\n  - b\n")); got != "<ul>\n  <li>a</li>\n  <li>b</li>\n</ul>\n" {
		t.Fatalf("indented list: %q", got)
	}
}

func TestListNestingIsBounded(t *testing.T) {
	var b strings.Builder
	for i := range 2000 {
		b.WriteString(strings.Repeat(" ", 2*i))
		b.WriteString("- x\n")
	}
	renderWithin(t, "deeply nested lists", b.String(), 5*time.Second)
}

func TestTableEscapedPipe(t *testing.T) {
	got := string(RenderHTML("| attr | meaning |\n|---|---|\n| `mode=\"text\\|number\"` | a \\| b |\n"))
	if !strings.Contains(got, "<tr><td><code>mode=&quot;text|number&quot;</code></td><td>a | b</td></tr>") {
		t.Fatalf("escaped pipes: %q", got)
	}
}

func TestHeadingKeepsLeadingHashInText(t *testing.T) {
	assertRenderEq(t, map[string]string{
		"## #1 priority": "<h2 id=\"1-priority\">#1 priority</h2>\n",
		"## Setup ##":    "<h2 id=\"setup\">Setup</h2>\n",
		"# C#":           "<h1 id=\"c\">C#</h1>\n",
		"# Title #hash":  "<h1 id=\"title-hash\">Title #hash</h1>\n",
	})
}

func TestEmphasisNeedsFlankingText(t *testing.T) {
	assertRenderP(t, map[string]string{
		"2 * 3 * 4": "2 * 3 * 4", "a ** b ** c": "a ** b ** c",
		"data-* and aria-*": "data-* and aria-*", "*a * b*": "<em>a * b</em>",
		"*a* and **b**": "<em>a</em> and <strong>b</strong>", "foo*bar*baz": "foo<em>bar</em>baz",
	})
}

func TestEmphasisClosingRun(t *testing.T) {
	assertRenderP(t, map[string]string{
		"**a *b***": "<strong>a <em>b</em></strong>", "*a **b***": "<em>a <strong>b</strong></em>",
		"__a _b___": "<strong>a <em>b</em></strong>", "**a *b*** c": "<strong>a <em>b</em></strong> c",
		"**a *b* *c***": "<strong>a <em>b</em> <em>c</em></strong>", "***a***": "<strong><em>a</em></strong>",
		"**a *b**": "<strong>a *b</strong>", "**a b***": "**a b***",
		"****a****": "****a****", "**a _b***": "**a _b***",
		`*2 \* 3*`: "<em>2 * 3</em>", `_a\_b_`: "<em>a_b</em>",
		`**\***`: "<strong>*</strong>", "**a `*` *b***x": "<strong>a <code>*</code> <em>b</em></strong>x",
	})
}

func TestLinkURLBalancedParens(t *testing.T) {
	assertRenderP(t, map[string]string{
		"[Go](https://en.wikipedia.org/wiki/Go_(game)) after": `<a href="https://en.wikipedia.org/wiki/Go_(game)">Go</a> after`,
		"[a](b) (see (c))": `<a href="b">a</a> (see (c))`,
		"[a](b(c) tail":    `<a href="b(c">a</a> tail`,
		"*[a](x_(y)) b*":   `<em><a href="x_(y)">a</a> b</em>`,
	})
}

func TestCommentBlockRendersNothing(t *testing.T) {
	for name, src := range map[string]string{
		"one line":  "Before.\n\n<!-- a note -->\n\nAfter.\n",
		"multiline": "Before.\n\n<!-- gofastr:compile\nimport \"net/http\"\n-->\n```go\nx := 1\n```\n\nAfter.\n",
		"indented":  "Before.\n\n   <!-- a note -->\n\nAfter.\n",
		"no blank":  "Before.\n<!-- a note -->\n\nAfter.\n",
	} {
		t.Run(name, func(t *testing.T) {
			got := string(RenderHTML(src))
			if strings.Contains(got, "&lt;!--") || strings.Contains(got, "note") || strings.Contains(got, "gofastr:compile") || !strings.Contains(got, "<p>Before.</p>") || !strings.Contains(got, "<p>After.</p>") {
				t.Errorf("comment block mismatch: %s", got)
			}
		})
	}
}

func TestCommentBlockKeepsFollowingFence(t *testing.T) {
	if got := string(RenderHTML("<!-- gofastr:compile\nimport \"net/http\"\n-->\n```go\nx := 1\n```\n")); !strings.Contains(got, `<code class="language-go">x := 1`) {
		t.Errorf("fence missing: %s", got)
	}
}

func TestUnclosedCommentStaysEscaped(t *testing.T) {
	if got := string(RenderHTML("<!-- never closed\n\nStill here.\n")); !strings.Contains(got, "&lt;!-- never closed") || !strings.Contains(got, "Still here.") {
		t.Errorf("unclosed comment: %s", got)
	}
}

func TestCommentWithTrailingTextStaysEscaped(t *testing.T) {
	for _, src := range []string{"<!-- note --> visible\n", "<!-- a --> visible -->\n", "<!-- a\nb --> visible\n"} {
		if got := string(RenderHTML(src)); !strings.Contains(got, "visible") {
			t.Errorf("%q dropped text: %s", src, got)
		}
	}
}

func TestCommentInListItemRendersNothing(t *testing.T) {
	for name, src := range map[string]string{
		"one line":  "- first\n  <!-- a note -->\n- second\n",
		"multiline": "- first\n  <!-- a note\n  more -->\n- second\n",
		"mid item":  "- first\n  <!-- a note -->\n  still first\n- second\n",
	} {
		t.Run(name, func(t *testing.T) {
			got := string(RenderHTML(src))
			if strings.Contains(got, "&lt;!--") || strings.Contains(got, "note") || !strings.Contains(got, "first") || !strings.Contains(got, "<li>second</li>") {
				t.Errorf("list comment mismatch: %s", got)
			}
		})
	}
	if got := string(RenderHTML("- first\n  <!-- a note -->\n  still first\n")); !strings.Contains(got, "still first") {
		t.Errorf("item text lost: %s", got)
	}
	if got := string(RenderHTML("- first\n  <!-- never closed\n- second\n")); !strings.Contains(got, "&lt;!-- never closed") {
		t.Errorf("unclosed comment in item: %s", got)
	}
}

func TestCommentInAListItemsFenceStaysCode(t *testing.T) {
	const note = "&lt;!-- note"
	for name, c := range map[string]struct{ src, code string }{
		"one line":             {"- a\n  ```html\n  <!-- note -->\n  <p>\n  ```\n- b\n", note + " --&gt;\n&lt;p&gt;\n"},
		"several lines":        {"- a\n  ```html\n  <!-- note\n  more\n  -->\n  <p>\n  ```\n- b\n", note + "\nmore\n--&gt;\n&lt;p&gt;\n"},
		"on the first line":    {"- ```html\n  <!-- note -->\n  <p>\n  ```\n- b\n", note + " --&gt;\n&lt;p&gt;\n"},
		"unclosed":             {"- a\n  ~~~\n  <!-- note -->\n  <p>\n- b\n", note + " --&gt;\n&lt;p&gt;\n"},
		"after a blank line":   {"1. a\n\n   ```html\n\n   <!-- note -->\n   ```\n2. b\n", "\n" + note + " --&gt;\n"},
		"in a nested item":     {"- a\n  - c\n    ```\n    <!-- note -->\n    ```\n- b\n", note + " --&gt;\n"},
		"nested, first line":   {"- - ```html\n    <!-- note -->\n    ```\n- b\n", note + " --&gt;\n"},
		"nested on one marker": {"- a\n  1. ```html\n     <!-- note -->\n     ```\n- b\n", note + " --&gt;\n"},
		"a longer fence":       {"- a\n  ````\n  ```\n  <!-- note -->\n  ````\n- b\n", "```\n" + note + " --&gt;\n"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := string(RenderHTML(c.src)); !strings.Contains(got, ">"+c.code+"</code></pre>") || !strings.Contains(got, "<li>b</li>") {
				t.Errorf("got %s, want %q", got, c.code)
			}
		})
	}
}

func TestCommentAfterAListItemsFenceRendersNothing(t *testing.T) {
	for _, src := range []string{
		"- a\n  ```html\n  <p>\n  ```\n  <!-- one\nnote -->\n- b\n",
		"- a\n  - c\n    ```html\n    <p>\n  <!-- one\nnote -->\n- b\n",
		"- - ```html\n    <p>\n  <!-- one\nnote -->\n- b\n",
		"- a\n  - - -\n  ```\n  <p>\n  ```\n  <!-- one\nnote -->\n- b\n",
	} {
		if got := string(RenderHTML(src)); strings.Contains(got, "note") || !strings.Contains(got, "&lt;p&gt;\n</code></pre>") || !strings.Contains(got, "<li>b</li>") {
			t.Errorf("RenderHTML(%q) = %s", src, got)
		}
	}
}

func TestCommentEndingAnItemEndsItsFence(t *testing.T) {
	for _, src := range []string{
		"- a\n  - c\n    ```\n    <p>\n  <!-- one -->\n    <!-- note -->\n    ```\n- b\n",
		"- a\n  - c\n    ```\n    <p>\n  <!-- one\n  two -->\n    <!-- note -->\n- b\n",
		"- - - ```\n      <p>\n    <!-- one -->\n      <!-- note -->\n- b\n",
	} {
		if got := string(RenderHTML(src)); strings.Contains(got, "note") || !strings.Contains(got, "&lt;p&gt;\n") || !strings.Contains(got, "<li>b</li>") {
			t.Errorf("RenderHTML(%q) = %s", src, got)
		}
	}
}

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
		"``a``b":                          "<p><code>a</code>b</p>\n",
		"a ``code with `inside` span`` b": "<p>a <code>code with `inside` span</code> b</p>\n",
		"x ```y`` z":                      "<p>x ```y`` z</p>\n",
		"a `` unclosed":                   "<p>a `` unclosed</p>\n",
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
	wide := int64(1<<31 + 2)
	if wide > math.MaxInt {
		t.Skip("a string cannot be this long with a 32-bit int")
	}
	runLen := int(wide)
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
