package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func TestTagInputRequiresName(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("TagInput without Name should panic")
		}
	}()
	TagInput(TagInputConfig{Label: "x"})
}

func TestTagInputRequiresLabel(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("TagInput without Label should panic")
		}
	}()
	TagInput(TagInputConfig{Name: "x"})
}

func TestTagInputEmitsTextInputWithMarker(t *testing.T) {
	t.Parallel()
	h := string(TagInput(TagInputConfig{Name: "tags", Label: "Tags"}))
	if !strings.Contains(h, `type="text"`) {
		t.Errorf("expected <input type=text>:\n%s", h)
	}
	if !strings.Contains(h, `data-hui-tag-input="tags"`) {
		t.Errorf("expected runtime marker:\n%s", h)
	}
	if !strings.Contains(h, `autocomplete="off"`) {
		t.Errorf("text input should disable autocomplete:\n%s", h)
	}
}

func TestTagInputInitialValuesRenderAsHiddenInputs(t *testing.T) {
	t.Parallel()
	h := string(TagInput(TagInputConfig{
		Name: "tags", Label: "Tags",
		Values: []string{"go", "rust", "ts"},
	}))
	if c := strings.Count(h, `type="hidden"`); c != 3 {
		t.Errorf("expected 3 hidden inputs for 3 initial tags, got %d:\n%s", c, h)
	}
	if c := strings.Count(h, ` name="tags"`); c < 3 {
		t.Errorf("each hidden input should use the shared Name, got %d:\n%s", c, h)
	}
	if !strings.Contains(h, `value="go"`) {
		t.Errorf("expected initial Value=go:\n%s", h)
	}
}

func TestTagInputAriaLabel(t *testing.T) {
	t.Parallel()
	h := string(TagInput(TagInputConfig{Name: "tags", Label: "Tags"}))
	if !strings.Contains(h, `aria-label="Tags"`) {
		t.Errorf("text input should carry aria-label=Label:\n%s", h)
	}
}

func TestTagInputMaxLength(t *testing.T) {
	t.Parallel()
	h := string(TagInput(TagInputConfig{
		Name: "tags", Label: "Tags", MaxLength: 32,
	}))
	if !strings.Contains(h, `maxlength="32"`) {
		t.Errorf("expected maxlength attr:\n%s", h)
	}
}

func TestTagInputExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := TagInput(TagInputConfig{
		Name: "tags", Label: "Tags", ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	wantRootHook(t, string(h), "wrapper div")
}

func TestTagInputDisabledCSS(t *testing.T) {
	t.Parallel()
	css := tagInputCSS(style.Theme{})
	for _, want := range []string{
		`[data-cui-comp="ui-tag-input"].is-disabled .fui-tag-input__zone`,
		`background: var(--color-surface-soft`,
		`[data-hui-tag-input-remove] > button:disabled`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("tagInputCSS missing %q:\n%s", want, css)
		}
	}
}

func TestTagInputAnchorsAddButtonAndShrinksField(t *testing.T) {
	t.Parallel()
	css := tagInputCSS(style.Theme{})
	for _, want := range []string{
		`position: relative;`,
		`min-inline-size: 0;`,
		`position: absolute;`,
		`inset-inline-end: var(--spacing-sm, 4px);`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("tagInputCSS missing %q:\n%s", want, css)
		}
	}
}
