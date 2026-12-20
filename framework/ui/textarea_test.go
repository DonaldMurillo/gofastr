package ui

import (
	"context"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestTextAreaRequiresName(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("TextArea without Name should panic")
		}
	}()
	TextArea(TextAreaConfig{Label: "x"})
}

func TestTextAreaRequiresLabel(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("TextArea without Label should panic")
		}
	}()
	TextArea(TextAreaConfig{Name: "x"})
}

func TestTextAreaEmitsTextareaWithName(t *testing.T) {
	h := string(TextArea(TextAreaConfig{Name: "bio", Label: "Bio", Value: "hello"}))
	if !strings.Contains(h, `<textarea`) {
		t.Errorf("expected <textarea> tag:\n%s", h)
	}
	if !strings.Contains(h, `name="bio"`) {
		t.Errorf("expected name=bio:\n%s", h)
	}
	if !strings.Contains(h, ">hello<") {
		t.Errorf("expected initial Value in element body:\n%s", h)
	}
}

// The control carries the component's own marker, so its sheet loads
// wherever a TextArea renders — inside a Form or alone — beside the
// field marker that fetches the field sheet.
func TestTextAreaControlCarriesItsOwnMarker(t *testing.T) {
	h := string(TextArea(TextAreaConfig{Name: "bio", Label: "Bio"}))
	ta := extraAttrsOpeningTag(t, h, "textarea")
	if !strings.Contains(ta, `data-cui-comp="ui-textarea"`) {
		t.Errorf("the textarea should carry the ui-textarea marker:\n%s", ta)
	}
	if !strings.Contains(ta, `class="fui-textarea"`) {
		t.Errorf("the textarea should wear the control class:\n%s", ta)
	}
}

func TestTextAreaAutogrowAddsMarker(t *testing.T) {
	on := string(TextArea(TextAreaConfig{Name: "x", Label: "x", Autogrow: true}))
	if !strings.Contains(on, "data-cui-autogrow") {
		t.Errorf("Autogrow=true should emit data-cui-autogrow:\n%s", on)
	}
	off := string(TextArea(TextAreaConfig{Name: "x", Label: "x"}))
	if strings.Contains(off, "data-cui-autogrow") {
		t.Errorf("default Autogrow=false should NOT emit marker:\n%s", off)
	}
}

func TestTextAreaDictateAddsMarker(t *testing.T) {
	on := string(TextArea(TextAreaConfig{Name: "x", Label: "x", Dictate: true}))
	if !strings.Contains(on, "data-cui-dictate") {
		t.Errorf("Dictate=true should emit data-cui-dictate:\n%s", on)
	}
	off := string(TextArea(TextAreaConfig{Name: "x", Label: "x"}))
	if strings.Contains(off, "data-cui-dictate") {
		t.Errorf("default Dictate=false should NOT emit marker:\n%s", off)
	}
}

// The field owns the message: the error renders as a paragraph wired
// into the control's aria-describedby (no alert of its own: the runtime
// reads a refusal from one polite region), and the control carries the
// invalid state.
func TestTextAreaErrorState(t *testing.T) {
	h := string(TextArea(TextAreaConfig{Name: "x", Label: "x", Error: "Too short"}))
	if !strings.Contains(h, `aria-invalid="true"`) {
		t.Errorf("Error should mark textarea aria-invalid:\n%s", h)
	}
	if !strings.Contains(h, `id="x-error">Too short</p>`) || strings.Contains(h, `role="alert"`) {
		t.Errorf("Error should render a plain paragraph, not an alert:\n%s", h)
	}
	if !strings.Contains(h, `aria-describedby="x-error"`) {
		t.Errorf("Error should be wired into the control's described-by:\n%s", h)
	}
}

func TestTextAreaHelpWiresDescribedBy(t *testing.T) {
	h := string(TextArea(TextAreaConfig{Name: "x", Label: "x", Help: "Plain text"}))
	if !strings.Contains(h, `aria-describedby="x-hint"`) {
		t.Errorf("Help should be wired into the control's described-by:\n%s", h)
	}
	if !strings.Contains(h, "Plain text") {
		t.Errorf("Help text missing:\n%s", h)
	}
}

func TestTextAreaLabelForMatchesID(t *testing.T) {
	h := string(TextArea(TextAreaConfig{Name: "feedback", Label: "Feedback"}))
	if !strings.Contains(h, `for="feedback"`) {
		t.Errorf("label[for] should default to Name:\n%s", h)
	}
	if !strings.Contains(h, `id="feedback"`) {
		t.Errorf("textarea[id] should default to Name:\n%s", h)
	}
}

// ExtraAttrs land on the <textarea> but never override what the
// component owns (#262): rows keeps its framework value; the
// data-cui-autogrow wiring cannot be spoofed.
func TestTextAreaExtraAttrsCannotOverrideOwned(t *testing.T) {
	h := string(TextArea(TextAreaConfig{
		Name: "bio", Label: "Bio", Class: "mine", Placeholder: "Tell us",
		ExtraAttrs: map[string]string{
			"data-test": "hook", "rows": "evil", "Class": "evil", "data-cui-autogrow": "spoof",
		},
	}))
	ta := extraAttrsOpeningTag(t, h, "textarea")
	for _, banned := range []string{"evil", "spoof"} {
		if strings.Contains(ta, banned) {
			t.Errorf("owned attr overridden by ExtraAttrs (%q):\n%s", banned, ta)
		}
	}
	for _, want := range []string{
		`data-test="hook"`, `name="bio"`, `rows="3"`, `placeholder="Tell us"`,
	} {
		if !strings.Contains(ta, want) {
			t.Errorf("textarea missing %q:\n%s", want, ta)
		}
	}
}

// Monospace marks the field root, and the sheet reaches the control as a
// descendant: JSON and code fields draw in the mono token without any
// app-side CSS or knowledge of the component's classes.
func TestTextAreaMonoVariant(t *testing.T) {
	ta := TextArea(TextAreaConfig{Name: "cfg", Label: "Config", Rows: 6, Monospace: true, Class: "app-cfg"})
	if !strings.Contains(string(ta), `class="fui-field fui-textarea--mono app-cfg"`) {
		t.Fatalf("variant class missing on the field root:\n%s", ta)
	}
	if plain := TextArea(TextAreaConfig{Name: "cfg", Label: "Config"}); strings.Contains(string(plain), "--mono") {
		t.Fatalf("a plain TextArea drew the mono variant:\n%s", plain)
	}
	if !strings.Contains(textAreaCSS(style.Theme{}), `.fui-textarea--mono .fui-textarea {`) {
		t.Fatal("the sheet must scope the mono family through the field root")
	}
}

func TestTextAreaScopedIDsWithCtx(t *testing.T) {
	ctx := render.WithIDScope(context.Background())
	first := string(TextArea(TextAreaConfig{Ctx: ctx, Name: "notes", Label: "First notes", Help: "First"}))
	second := string(TextArea(TextAreaConfig{Ctx: ctx, Name: "notes", Label: "Second notes", Help: "Second"}))
	for _, want := range []string{`for="notes"`, `id="notes"`, `aria-describedby="notes-hint"`} {
		if !strings.Contains(first, want) {
			t.Errorf("first TextArea missing %q:\n%s", want, first)
		}
	}
	for _, want := range []string{`for="notes-2"`, `id="notes-2"`, `aria-describedby="notes-2-hint"`} {
		if !strings.Contains(second, want) {
			t.Errorf("second TextArea missing %q:\n%s", want, second)
		}
	}
}

func TestTextAreaLabelHidden(t *testing.T) {
	h := string(TextArea(TextAreaConfig{Name: "reply", Label: "Reply", LabelHidden: true}))
	if !strings.Contains(h, `fui-field--label-hidden`) {
		t.Errorf("LabelHidden=true should add fui-field--label-hidden:\n%s", h)
	}
	if !strings.Contains(h, `>Reply</label>`) {
		t.Errorf("LabelHidden=true must retain label text for assistive tech:\n%s", h)
	}
}

func TestTextAreaCSSSizingAndDisabled(t *testing.T) {
	css := textAreaCSS(style.Theme{})
	for _, want := range []string{
		"width: 100%;",
		"box-sizing: border-box;",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("textAreaCSS missing %q:\n%s", want, css)
		}
	}
	_, disabledBlock, found := strings.Cut(css, ".fui-textarea:disabled {")
	if !found {
		t.Fatalf("textAreaCSS missing .fui-textarea:disabled rule:\n%s", css)
	}
	disabledRule, _, _ := strings.Cut(disabledBlock, "}")
	for _, want := range []string{
		"background: var(--color-surface-soft, #F4F4F5);",
		"color: var(--color-text-muted, #52525B);",
		"opacity: var(--opacity-muted, 0.6);",
		"cursor: not-allowed;",
		"resize: none;",
	} {
		if !strings.Contains(disabledRule, want) {
			t.Errorf(".fui-textarea:disabled missing %q:\n%s", want, disabledRule)
		}
	}
}
