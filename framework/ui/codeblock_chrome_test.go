package ui

import (
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

// Default (no chrome) stays a bare <pre> so existing consumers + CSS are
// unaffected.
func TestCodeBlockDefaultStaysBarePre(t *testing.T) {
	t.Parallel()
	h := string(CodeBlock(CodeBlockConfig{Code: "x := 1"}))
	if !strings.HasPrefix(strings.TrimSpace(h), "<pre") {
		t.Errorf("default CodeBlock should still be a bare <pre>:\n%s", h)
	}
	if classTokenPresent(h, "fui-code-block__head") {
		t.Errorf("default CodeBlock should not render chrome:\n%s", h)
	}
}

func TestCodeBlockFilenameRendersHead(t *testing.T) {
	t.Parallel()
	h := string(CodeBlock(CodeBlockConfig{Filename: "main.go", Code: "x"}))
	for _, want := range []string{
		`data-cui-comp="ui-code-block"`,
		"fui-code-block--framed",
		"fui-code-block__head",
		"fui-code-block__file",
		"main.go",
		"fui-code-block__body",
	} {
		if !strings.Contains(h, want) {
			t.Errorf("framed CodeBlock missing %q\n%s", want, h)
		}
	}
}

func TestCodeBlockShowCopyTargetsItsOwnBody(t *testing.T) {
	t.Parallel()
	h := string(CodeBlock(CodeBlockConfig{Filename: "main.go", Code: "x", ShowCopy: true}))
	// The copy button (composed ui.CopyButton) must point at the body pre's id.
	if !strings.Contains(h, "data-hui-copy-target") {
		t.Fatalf("ShowCopy should emit a copy button:\n%s", h)
	}
	target := regexp.MustCompile(`data-hui-copy-target="([^"]+)"`).FindStringSubmatch(h)
	if target == nil {
		t.Fatalf("could not find copy target:\n%s", h)
	}
	if !strings.Contains(h, `id="`+target[1]+`"`) {
		t.Errorf("copy target #%s has no matching element id\n%s", target[1], h)
	}
}

func TestCodeBlockLineNumbersWrapLines(t *testing.T) {
	t.Parallel()
	h := string(CodeBlock(CodeBlockConfig{
		Filename:    "main.go",
		LineNumbers: true,
		Lines: []render.HTML{
			render.Text("line one"),
			render.Text("line two"),
		},
	}))
	if !classTokenPresent(h, "fui-code-block--numbered") {
		t.Errorf("LineNumbers should add the numbered modifier:\n%s", h)
	}
	if n := classTokenCount(h, "fui-code-block__line"); n < 2 {
		t.Errorf("each line should be wrapped (want >=2, got %d):\n%s", n, h)
	}
	for _, want := range []string{"line one", "line two"} {
		if !strings.Contains(h, want) {
			t.Errorf("missing line content %q\n%s", want, h)
		}
	}
}

// Lines precedence: when Lines is set, Code is ignored.
func TestCodeBlockLinesOverrideCode(t *testing.T) {
	t.Parallel()
	h := string(CodeBlock(CodeBlockConfig{
		Filename: "f",
		Code:     "RAWCODE",
		Lines:    []render.HTML{render.Text("LINE")},
	}))
	if strings.Contains(h, "RAWCODE") {
		t.Errorf("Lines should take precedence over Code:\n%s", h)
	}
	if !strings.Contains(h, "LINE") {
		t.Errorf("Lines content missing:\n%s", h)
	}
}

// Scroll adds the scroll modifier so a long file's body is height-capped and
// scrolls vertically. It must force the framed container (the body cap only
// applies to the framed variant).
func TestCodeBlockScrollAddsModifierAndFrames(t *testing.T) {
	t.Parallel()
	h := string(CodeBlock(CodeBlockConfig{Filename: "big.yml", Code: "x", Scroll: true}))
	if !classTokenPresent(h, "fui-code-block--scroll") {
		t.Errorf("Scroll should add the scroll modifier:\n%s", h)
	}
	if !classTokenPresent(h, "fui-code-block--framed") {
		t.Errorf("Scroll should force the framed container:\n%s", h)
	}
}

// TestCodeBlockEscapesApostrophes pins the canonical 5-char escaper on
// the Code body: escapeHTML here was 3-char (no quotes at all), and
// one shared correct helper must cover both text and attribute
// contexts so a context switch can't silently drop a quote class.
func TestCodeBlockEscapesApostrophes(t *testing.T) {
	t.Parallel()
	h := string(CodeBlock(CodeBlockConfig{Code: "msg := \"it's quoted\""}))
	if !strings.Contains(h, "it&#39;s quoted") {
		t.Errorf("CodeBlock did not entity-escape the apostrophe:\n%s", h)
	}
	if strings.Contains(h, "it's quoted") {
		t.Errorf("CodeBlock leaked a raw apostrophe:\n%s", h)
	}
}

// Label replaces the default accessible name, with or without a
// language, and is escaped; left empty the default stands.
func TestCodeBlockLabelNamesTheBlock(t *testing.T) {
	t.Parallel()
	named := string(CodeBlock(CodeBlockConfig{Code: "main.go:1", Language: "go", Label: `Call "stack"`}))
	if !strings.Contains(named, `aria-label="Call &#34;stack&#34;"`) && !strings.Contains(named, `aria-label="Call &quot;stack&quot;"`) {
		t.Errorf("Label did not name the block:\n%s", named)
	}
	if strings.Count(named, "aria-label=") != 1 {
		t.Errorf("the block carries more than one name:\n%s", named)
	}
	// Its copy button says what it copies; an unnamed block's button
	// keeps its visible word as its whole name.
	withCopy := string(CodeBlock(CodeBlockConfig{Code: "a", Label: "Call stack", ShowCopy: true}))
	if !strings.Contains(withCopy, `aria-label="copy Call stack"`) {
		t.Errorf("a named block's copy button does not say what it copies:\n%s", withCopy)
	}
	if bare := string(CodeBlock(CodeBlockConfig{Code: "a", ShowCopy: true})); strings.Contains(bare, `aria-label="copy`) {
		t.Errorf("an unnamed block's copy button got a name of its own:\n%s", bare)
	}
	plain := string(CodeBlock(CodeBlockConfig{Code: "x"}))
	if !strings.Contains(plain, `aria-label="source code"`) {
		t.Errorf("with no Label the default name must stand:\n%s", plain)
	}
}
