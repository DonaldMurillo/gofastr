package markdown

import (
	"strings"
	"testing"
)

func TestCommentBlockRendersNothing(t *testing.T) {
	cases := map[string]string{
		"one line":  "Before.\n\n<!-- a note -->\n\nAfter.\n",
		"multiline": "Before.\n\n<!-- gofastr:compile\nimport \"net/http\"\n-->\n```go\nx := 1\n```\n\nAfter.\n",
		"indented":  "Before.\n\n   <!-- a note -->\n\nAfter.\n",
		"no blank":  "Before.\n<!-- a note -->\n\nAfter.\n",
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			got := string(RenderHTML(src))
			if strings.Contains(got, "&lt;!--") || strings.Contains(got, "note") || strings.Contains(got, "gofastr:compile") {
				t.Errorf("comment leaked into output: %s", got)
			}
			if !strings.Contains(got, "<p>Before.</p>") || !strings.Contains(got, "<p>After.</p>") {
				t.Errorf("surrounding paragraphs lost: %s", got)
			}
		})
	}
}

func TestCommentBlockKeepsFollowingFence(t *testing.T) {
	src := "<!-- gofastr:compile\nimport \"net/http\"\n-->\n```go\nx := 1\n```\n"
	got := string(RenderHTML(src))
	if !strings.Contains(got, `<code class="language-go">x := 1`) {
		t.Errorf("fence after a comment did not render: %s", got)
	}
}

func TestUnclosedCommentStaysEscaped(t *testing.T) {
	got := string(RenderHTML("<!-- never closed\n\nStill here.\n"))
	if !strings.Contains(got, "&lt;!-- never closed") || !strings.Contains(got, "Still here.") {
		t.Errorf("unclosed comment should render as escaped text, not swallow the rest: %s", got)
	}
}

func TestCommentWithTrailingTextStaysEscaped(t *testing.T) {
	for _, src := range []string{"<!-- note --> visible\n", "<!-- a --> visible -->\n", "<!-- a\nb --> visible\n"} {
		if got := string(RenderHTML(src)); !strings.Contains(got, "visible") {
			t.Errorf("text after the comment's close was dropped from %q: %s", src, got)
		}
	}
}

// A comment block under a list item hides like one at the top level; the
// item keeps its text on either side of it.
func TestCommentInListItemRendersNothing(t *testing.T) {
	cases := map[string]string{
		"one line":  "- first\n  <!-- a note -->\n- second\n",
		"multiline": "- first\n  <!-- a note\n  more -->\n- second\n",
		"mid item":  "- first\n  <!-- a note -->\n  still first\n- second\n",
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			got := string(RenderHTML(src))
			if strings.Contains(got, "&lt;!--") || strings.Contains(got, "note") {
				t.Errorf("comment leaked into the list: %s", got)
			}
			if !strings.Contains(got, "first") || !strings.Contains(got, "<li>second</li>") {
				t.Errorf("list items lost: %s", got)
			}
		})
	}
	if got := string(RenderHTML("- first\n  <!-- a note -->\n  still first\n")); !strings.Contains(got, "still first") {
		t.Errorf("item text after the comment lost: %s", got)
	}
	if got := string(RenderHTML("- first\n  <!-- never closed\n- second\n")); !strings.Contains(got, "&lt;!-- never closed") {
		t.Errorf("an unclosed comment in an item should stay escaped text: %s", got)
	}
}

// Inside a fence a comment is code, in a list item as anywhere else.
func TestCommentInAListItemsFenceStaysCode(t *testing.T) {
	const note = "&lt;!-- note"
	cases := map[string]struct{ src, code string }{
		"one line":             {"- a\n  ```html\n  <!-- note -->\n  <p>\n  ```\n- b\n", note + " --&gt;\n&lt;p&gt;\n"},
		"several lines":        {"- a\n  ```html\n  <!-- note\n  more\n  -->\n  <p>\n  ```\n- b\n", note + "\nmore\n--&gt;\n&lt;p&gt;\n"},
		"on the first line":    {"- ```html\n  <!-- note -->\n  <p>\n  ```\n- b\n", note + " --&gt;\n&lt;p&gt;\n"},
		"unclosed":             {"- a\n  ~~~\n  <!-- note -->\n  <p>\n- b\n", note + " --&gt;\n&lt;p&gt;\n"},
		"after a blank line":   {"1. a\n\n   ```html\n\n   <!-- note -->\n   ```\n2. b\n", "\n" + note + " --&gt;\n"},
		"in a nested item":     {"- a\n  - c\n    ```\n    <!-- note -->\n    ```\n- b\n", note + " --&gt;\n"},
		"nested, first line":   {"- - ```html\n    <!-- note -->\n    ```\n- b\n", note + " --&gt;\n"},
		"nested on one marker": {"- a\n  1. ```html\n     <!-- note -->\n     ```\n- b\n", note + " --&gt;\n"},
		"a longer fence":       {"- a\n  ````\n  ```\n  <!-- note -->\n  ````\n- b\n", "```\n" + note + " --&gt;\n"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got := string(RenderHTML(c.src))
			if !strings.Contains(got, ">"+c.code+"</code></pre>") || !strings.Contains(got, "<li>b</li>") {
				t.Errorf("RenderHTML(%q) = %s\nwant the code block %q", c.src, got, c.code)
			}
		})
	}
}

// A fence that has ended, by its closing run or with the nested item that
// holds it, hides comments again, also one with unindented lines.
func TestCommentAfterAListItemsFenceRendersNothing(t *testing.T) {
	for _, src := range []string{
		"- a\n  ```html\n  <p>\n  ```\n  <!-- one\nnote -->\n- b\n",
		"- a\n  - c\n    ```html\n    <p>\n  <!-- one\nnote -->\n- b\n",
		"- - ```html\n    <p>\n  <!-- one\nnote -->\n- b\n",
		"- a\n  - - -\n  ```\n  <p>\n  ```\n  <!-- one\nnote -->\n- b\n",
	} {
		got := string(RenderHTML(src))
		if strings.Contains(got, "note") || !strings.Contains(got, "&lt;p&gt;\n</code></pre>") || !strings.Contains(got, "<li>b</li>") {
			t.Errorf("RenderHTML(%q) = %s", src, got)
		}
	}
}

// The comment that ends a nested item ends the fence the item left open, so
// the next comment is no longer code.
func TestCommentEndingAnItemEndsItsFence(t *testing.T) {
	for _, src := range []string{
		"- a\n  - c\n    ```\n    <p>\n  <!-- one -->\n    <!-- note -->\n    ```\n- b\n",
		"- a\n  - c\n    ```\n    <p>\n  <!-- one\n  two -->\n    <!-- note -->\n- b\n",
		"- - - ```\n      <p>\n    <!-- one -->\n      <!-- note -->\n- b\n",
	} {
		got := string(RenderHTML(src))
		if strings.Contains(got, "note") || !strings.Contains(got, "&lt;p&gt;\n") || !strings.Contains(got, "<li>b</li>") {
			t.Errorf("RenderHTML(%q) = %s", src, got)
		}
	}
}
