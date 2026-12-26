package markdown

import (
	"strings"
	"testing"
	"time"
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
		"- ```go\n  x := 1\n\n    y()\n  ```\n- two":                   "<ul>\n  <li>" + code + "</li>\n  <li>two</li>\n</ul>\n",
		"1. ```go\n   x := 1\n\n     y()\n   ```\n2. two":              "<ol>\n  <li>" + code + "</li>\n  <li>two</li>\n</ol>\n",
		"* ~~~go\n  x := 1\n\n    y()\n  ~~~\n  after":                 "<ul>\n  <li>" + code + "<p>after</p>\n</li>\n</ul>\n",
		"- ```\n  a\n- two":                                            "<ul>\n  <li><pre tabindex=\"0\"><code>a\n</code></pre>\n</li>\n  <li>two</li>\n</ul>\n",
		"- ```":                                                        "<ul>\n  <li><pre tabindex=\"0\"><code></code></pre>\n</li>\n</ul>\n",
		"- # Setup\n  text":                                            "<ul>\n  <li><h1 id=\"setup\">Setup</h1>\n<p>text</p>\n</li>\n</ul>\n",
		"- > quoted\n  > more":                                         "<ul>\n  <li><blockquote>\n<p>quoted\nmore</p>\n</blockquote>\n</li>\n</ul>\n",
		"- - a\n  - b\n- c":                                            "<ul>\n  <li><ul>\n  <li>a</li>\n  <li>b</li>\n</ul>\n</li>\n  <li>c</li>\n</ul>\n",
		"1. - a\n   - b":                                               "<ol>\n  <li><ul>\n  <li>a</li>\n  <li>b</li>\n</ul>\n</li>\n</ol>\n",
		"- 3. a\n  4. b":                                               "<ul>\n  <li><ol start=\"3\">\n  <li>a</li>\n  <li>b</li>\n</ol>\n</li>\n</ul>\n",
		"- | a | b |\n  |--|--|\n  | 1 | 2 |":                          "<ul>\n  <li><table>\n<thead>\n<tr><th>a</th><th>b</th></tr>\n</thead>\n<tbody>\n<tr><td>1</td><td>2</td></tr>\n</tbody>\n</table>\n</li>\n</ul>\n",
		"- * * *":                                                      "<ul>\n  <li><hr>\n</li>\n</ul>\n",
		"- <!-- note -->\n  text":                                      "<ul>\n  <li><p>text</p>\n</li>\n</ul>\n",
		"- `x` and\n  more\n- #1\n- 3.5\n- -1\n- [ ] todo\n- a | b":    "<ul>\n  <li><code>x</code> and\nmore</li>\n  <li>#1</li>\n  <li>3.5</li>\n  <li>-1</li>\n  <li>[ ] todo</li>\n  <li>a | b</li>\n</ul>\n",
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
