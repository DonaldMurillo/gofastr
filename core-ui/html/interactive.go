package html

import (
	"strconv"
	"strings"
	"unicode"

	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// SelectOption represents a single <option> within a <select> element.
type SelectOption struct {
	Value    string
	Text     string
	Selected bool
}

// ButtonConfig configures a <button> element.
type ButtonConfig struct {
	Label      string // visible text; also the accessible name unless AriaLabel is set
	AriaLabel  string
	Type       string // defaults to "button"
	Class      string
	ID         string
	ExtraAttrs Attrs
}

// ButtonHTMLConfig configures a <button> element with raw HTML content (e.g., icon + text/badge/<kbd>).
// Required: Content, plus an accessible name via visible text in Content, AriaLabel, or
// aria-label / aria-labelledby in ExtraAttrs.
type ButtonHTMLConfig struct {
	Content    render.HTML // required (raw HTML content)
	AriaLabel  string      // optional explicit accessible name (required when Content has no visible text)
	Type       string      // defaults to "button"
	Class      string
	ID         string
	ExtraAttrs Attrs
}

// LinkConfig configures an <a> element. Required: Href and Text.
type LinkConfig struct {
	Href       string // required
	Text       string // required (visible text content)
	Class      string
	ID         string
	ExtraAttrs Attrs
}

// LinkHTMLConfig configures an <a> element with raw HTML content. Required: Href and Content.
type LinkHTMLConfig struct {
	Href       string      // required
	Content    render.HTML // required (raw HTML content)
	Class      string
	ID         string
	ExtraAttrs Attrs
}

// FormConfig configures a <form> element. Required: Method.
type FormConfig struct {
	Method     string // required: "GET" or "POST"
	Action     string // optional: form action URL
	Class      string
	ID         string
	ExtraAttrs Attrs
}

// InputConfig configures a void <input> element. Required: Type and Name.
type InputConfig struct {
	Type        string // required: "text", "email", "password", etc.
	Name        string // required: form field name
	Value       string // optional: initial value (typed equivalent of Attrs{"value": ...})
	Placeholder string // optional: placeholder text
	Class       string
	ID          string
	ExtraAttrs  Attrs // escape hatch for attributes not covered by typed fields
}

// LabelConfig configures a <label> element. Required: For (the ID of the form control) and Text.
type LabelConfig struct {
	For        string // required: ID of the associated form control
	Text       string // required: label text
	Class      string
	ID         string
	ExtraAttrs Attrs
}

// SelectConfig configures a <select> element. Required: Name and Options.
type SelectConfig struct {
	Name       string         // required: form field name
	Options    []SelectOption // required: at least one option
	Class      string
	ID         string
	ExtraAttrs Attrs
}

// TextAreaConfig configures a <textarea> element. Required: Name.
type TextAreaConfig struct {
	Name        string // required: form field name
	Content     string // optional: initial text content (HTML-escaped on render)
	Placeholder string // optional: placeholder text
	Rows        int    // optional: rows attribute (>0 only)
	Cols        int    // optional: cols attribute (>0 only)
	Class       string
	ID          string
	ExtraAttrs  Attrs // escape hatch for attributes not covered by typed fields
}

// FieldSetConfig configures a <fieldset> element. Required: Legend.
type FieldSetConfig struct {
	Legend     string // required: becomes <legend> text
	Class      string
	ID         string
	ExtraAttrs Attrs
}

// ButtonGroupConfig configures a <div> with role="group" containing buttons.
type ButtonGroupConfig struct {
	AriaLabel  string
	Class      string
	ID         string
	ExtraAttrs Attrs
}

// Button produces a <button> element. Required: Label (used as both visible text and aria-label).
func Button(cfg ButtonConfig) render.HTML {
	if cfg.Label == "" && cfg.AriaLabel == "" && cfg.ExtraAttrs["aria-label"] == "" {
		panic("html: Button requires Label (or AriaLabel / an aria-label in ExtraAttrs for icon-only buttons)")
	}
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	btnType := cfg.Type
	if btnType == "" {
		btnType = "button"
	}
	setAttr(attrs, "type", btnType)
	if cfg.AriaLabel != "" {
		setAttr(attrs, "aria-label", cfg.AriaLabel)
	} else if cfg.Label != "" {
		setAttr(attrs, "aria-label", cfg.Label)
	}
	return render.Tag("button", attrs, render.Text(cfg.Label))
}

// ButtonHTML produces a <button> element with raw HTML content (not escaped),
// mirroring LinkHTML for composite buttons (icon + text, badges, <kbd> shortcuts).
// Required: Content, plus an accessible name via visible text in Content, AriaLabel,
// or aria-label / aria-labelledby in ExtraAttrs.
func ButtonHTML(cfg ButtonHTMLConfig) render.HTML {
	if cfg.Content == "" {
		panic("html: ButtonHTML requires Content")
	}
	if !buttonHTMLHasAccessibleName(cfg) {
		panic("html: ButtonHTML requires visible text in Content, AriaLabel, or aria-label/aria-labelledby in ExtraAttrs")
	}
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	btnType := cfg.Type
	if btnType == "" {
		btnType = "button"
	}
	setAttr(attrs, "type", btnType)
	if strings.TrimSpace(cfg.AriaLabel) != "" {
		setAttr(attrs, "aria-label", cfg.AriaLabel)
	} else {
		normalizeNonEmptyAttr(attrs, "aria-label")
	}
	normalizeNonEmptyAttr(attrs, "aria-labelledby")
	return render.Tag("button", attrs, cfg.Content)
}

func buttonHTMLHasAccessibleName(cfg ButtonHTMLConfig) bool {
	if strings.TrimSpace(cfg.AriaLabel) != "" {
		return true
	}
	if hasNonEmptyAttr(cfg.ExtraAttrs, "aria-label") || hasNonEmptyAttr(cfg.ExtraAttrs, "aria-labelledby") {
		return true
	}
	return hasVisibleHTMLText(string(cfg.Content))
}

func hasVisibleHTMLText(s string) bool {
	ctx := &xhtml.Node{Type: xhtml.ElementNode, DataAtom: atom.Button, Data: "button"}
	nodes, err := xhtml.ParseFragment(strings.NewReader(s), ctx)
	if err != nil {
		return false
	}
	for _, n := range nodes {
		if nodeHasVisibleText(n) {
			return true
		}
	}
	return false
}

func nodeHasVisibleText(n *xhtml.Node) bool {
	if n.Type == xhtml.TextNode {
		return strings.TrimFunc(n.Data, isBlankAccessibleRune) != ""
	}
	if n.Type == xhtml.ElementNode && isHiddenElement(n) {
		return false
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if nodeHasVisibleText(c) {
			return true
		}
	}
	return false
}

func isHiddenElement(n *xhtml.Node) bool {
	switch strings.ToLower(n.Data) {
	case "script", "style", "template", "noscript":
		return true
	}
	for _, a := range n.Attr {
		key := strings.ToLower(a.Key)
		if key == "hidden" {
			return true
		}
		if key == "aria-hidden" && strings.EqualFold(strings.TrimSpace(a.Val), "true") {
			return true
		}
	}
	return false
}

func isBlankAccessibleRune(r rune) bool {
	return unicode.IsSpace(r) || r == '\u200b' || r == '\ufeff'
}

// Link produces an <a> element with the given href and text content. Required: Href and Text.
func Link(cfg LinkConfig) render.HTML {
	if cfg.Href == "" {
		panic("html: Link requires Href")
	}
	if cfg.Text == "" {
		panic("html: Link requires Text")
	}
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	attrs = setURLAttr(attrs, "href", cfg.Href, urlsafe.Anchor)
	return render.Tag("a", attrs, render.Text(cfg.Text))
}

// LinkHTML produces an <a> element with raw HTML content (not escaped). Required: Href and Content.
func LinkHTML(cfg LinkHTMLConfig) render.HTML {
	if cfg.Href == "" {
		panic("html: LinkHTML requires Href")
	}
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	attrs = setURLAttr(attrs, "href", cfg.Href, urlsafe.Anchor)
	return render.Tag("a", attrs, cfg.Content)
}

// Form produces a <form> element. Required: Method.
func Form(cfg FormConfig, children ...render.HTML) render.HTML {
	if cfg.Method == "" {
		panic("html: Form requires Method")
	}
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	setAttr(attrs, "method", cfg.Method)
	if cfg.Action != "" {
		attrs = setURLAttr(attrs, "action", cfg.Action, urlsafe.Anchor)
	}
	return render.Tag("form", attrs, children...)
}

// Input produces a void <input> element. Required: Type and Name.
func Input(cfg InputConfig) render.HTML {
	if cfg.Type == "" {
		panic("html: Input requires Type")
	}
	if cfg.Name == "" {
		panic("html: Input requires Name")
	}
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	setAttr(attrs, "type", cfg.Type)
	setAttr(attrs, "name", cfg.Name)
	if cfg.Value != "" {
		setAttr(attrs, "value", cfg.Value)
	}
	if cfg.Placeholder != "" {
		setAttr(attrs, "placeholder", cfg.Placeholder)
	}
	return render.VoidTag("input", attrs)
}

// Label produces a <label> element with a for attribute linking it to the form control with the
// given ID. Required: For and Text.
func Label(cfg LabelConfig) render.HTML {
	if cfg.For == "" {
		panic("html: Label requires For")
	}
	if cfg.Text == "" {
		panic("html: Label requires Text")
	}
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	setAttr(attrs, "for", cfg.For)
	return render.Tag("label", attrs, render.Text(cfg.Text))
}

// Select produces a <select> element containing the given options. Required: Name.
func Select(cfg SelectConfig) render.HTML {
	if cfg.Name == "" {
		panic("html: Select requires Name")
	}
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	setAttr(attrs, "name", cfg.Name)

	children := make([]render.HTML, len(cfg.Options))
	for i, opt := range cfg.Options {
		children[i] = Option(opt.Value, opt.Text, opt.Selected)
	}
	return render.Tag("select", attrs, children...)
}

// Option produces an <option> element with value and selected state.
func Option(value, text string, selected bool) render.HTML {
	attrs := Attrs{"value": value}
	if selected {
		attrs["selected"] = "selected"
	}
	return render.Tag("option", attrs, render.Text(text))
}

// TextArea produces a <textarea> element. Required: Name.
func TextArea(cfg TextAreaConfig) render.HTML {
	if cfg.Name == "" {
		panic("html: TextArea requires Name")
	}
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	setAttr(attrs, "name", cfg.Name)
	if cfg.Placeholder != "" {
		setAttr(attrs, "placeholder", cfg.Placeholder)
	}
	if cfg.Rows > 0 {
		setAttr(attrs, "rows", strconv.Itoa(cfg.Rows))
	}
	if cfg.Cols > 0 {
		setAttr(attrs, "cols", strconv.Itoa(cfg.Cols))
	}
	if cfg.Content == "" {
		return render.Tag("textarea", attrs)
	}
	return render.Tag("textarea", attrs, render.Text(TextAreaContent(cfg.Content)))
}

// TextAreaContent adds one LF before content that opens on a line break, for the parser to drop.
func TextAreaContent(content string) string {
	if strings.HasPrefix(content, "\n") || strings.HasPrefix(content, "\r") {
		return "\n" + content
	}
	return content
}

// ButtonGroup produces a <div> with role="group" containing buttons.
func ButtonGroup(cfg ButtonGroupConfig, children ...render.HTML) render.HTML {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	setAttr(attrs, "role", "group")
	if cfg.AriaLabel != "" {
		setAttr(attrs, "aria-label", cfg.AriaLabel)
	}
	return render.Tag("div", attrs, children...)
}

// FieldSet produces a <fieldset> element with a <legend> derived from cfg.Legend. Required: Legend.
func FieldSet(cfg FieldSetConfig, children ...render.HTML) render.HTML {
	if cfg.Legend == "" {
		panic("html: FieldSet requires Legend")
	}
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	legendHTML := Legend(TextConfig{}, render.Text(cfg.Legend))
	all := append([]render.HTML{legendHTML}, children...)
	return render.Tag("fieldset", attrs, all...)
}

// Legend produces a <legend> element.
func Legend(cfg TextConfig, children ...render.HTML) render.HTML {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	return render.Tag("legend", attrs, children...)
}

// CheckboxConfig configures a void <input type="checkbox"> element. Required: Name.
type CheckboxConfig struct {
	Name       string // required
	Value      string // optional
	ID         string // optional (but strongly recommended for label association)
	Checked    bool   // optional
	Class      string
	ExtraAttrs Attrs
}

// Checkbox produces an <input type="checkbox"> element. Required: Name.
func Checkbox(cfg CheckboxConfig) render.HTML {
	if cfg.Name == "" {
		panic("html: Checkbox requires Name")
	}
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	setAttr(attrs, "type", "checkbox")
	setAttr(attrs, "name", cfg.Name)
	if cfg.Value != "" {
		setAttr(attrs, "value", cfg.Value)
	}
	if cfg.Checked {
		setAttr(attrs, "checked", "checked")
	}
	return render.VoidTag("input", attrs)
}

// RadioConfig configures a void <input type="radio"> element. Required: Name and Value.
type RadioConfig struct {
	Name       string // required
	Value      string // required
	ID         string // optional (but strongly recommended)
	Checked    bool   // optional
	Class      string
	ExtraAttrs Attrs
}

// Radio produces an <input type="radio"> element. Required: Name and Value.
func Radio(cfg RadioConfig) render.HTML {
	if cfg.Name == "" {
		panic("html: Radio requires Name")
	}
	if cfg.Value == "" {
		panic("html: Radio requires Value")
	}
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	setAttr(attrs, "type", "radio")
	setAttr(attrs, "name", cfg.Name)
	setAttr(attrs, "value", cfg.Value)
	if cfg.Checked {
		setAttr(attrs, "checked", "checked")
	}
	return render.VoidTag("input", attrs)
}
