package html

import (
	"strings"
	"testing"

	xhtml "golang.org/x/net/html"

	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestSafeExtraAttrsDropsProtectedKeys(t *testing.T) {
	got := SafeExtraAttrs(Attrs{
		"class": "evil", "Class": "evil-case-variant", "id": "evil", "ID": "evil-case-variant",
		"Type": "hidden", "data-test": "hook", "aria-label": "override",
		"data-cui-on": "spoof", "DATA-CUI-X": "spoof-case-variant",
	}, "type")
	assertAttrsEqual(t, got, Attrs{"data-test": "hook", "aria-label": "override"})
}

func TestSafeCarrierAttrsKeepsWiring(t *testing.T) {
	got := SafeCarrierAttrs(Attrs{
		"class": "evil", "ID": "evil-case-variant", "Type": "hidden",
		"data-cui-comp": "spoofed-style-scope", "data-test": "hook",
		"data-cui-rpc": "/api/items/42", "data-cui-confirm": "Delete?",
	}, "type")
	assertAttrsEqual(t, got, Attrs{"data-test": "hook", "data-cui-rpc": "/api/items/42", "data-cui-confirm": "Delete?"})
}

func TestSafeCarrierAttrsNilOnEmptyResult(t *testing.T) {
	if got := SafeCarrierAttrs(nil); got != nil {
		t.Errorf("nil input: got %v", got)
	}
	if got := SafeCarrierAttrs(Attrs{"class": "x", "Name": "y"}, "name"); got != nil {
		t.Errorf("all-dropped: got %v", got)
	}
}

func TestSafeExtraAttrsNilOnEmptyResult(t *testing.T) {
	if got := SafeExtraAttrs(nil); got != nil {
		t.Errorf("nil input: got %v", got)
	}
	if got := SafeExtraAttrs(Attrs{"class": "x"}); got != nil {
		t.Errorf("all-dropped: got %v", got)
	}
}

func TestClassesSortedAndStable(t *testing.T) {
	in := map[string]bool{"zeta": true, "alpha": true, "mid": true, "off": false, "beta": true}
	for range 50 {
		if got := Classes(in)["class"]; got != "alpha beta mid zeta" {
			t.Fatalf("class = %q, want sorted", got)
		}
	}
}

func TestNodeBuildersMatchHTMLBuilders(t *testing.T) {
	for _, tc := range []struct {
		name      string
		got, want render.HTML
	}{
		{"DivNode", render.Render(DivNode(DivConfig{ID: "d", Class: "box", Role: "region", AriaLabel: "Main"}, render.TextNode("hi"))), Div(DivConfig{ID: "d", Class: "box", Role: "region", AriaLabel: "Main"}, render.Text("hi"))},
		{"HeaderNode", render.Render(HeaderNode(HeaderConfig{ID: "h", Class: "top", Banner: true}, render.TextNode("hdr"))), Header(HeaderConfig{ID: "h", Class: "top", Banner: true}, render.Text("hdr"))},
		{"NavNode", render.Render(NavNode(NavConfig{ID: "n", Class: "nav", Label: "Primary", LabelledBy: "hdr"}, render.TextNode("links"))), Nav(NavConfig{ID: "n", Class: "nav", Label: "Primary", LabelledBy: "hdr"}, render.Text("links"))},
		{"SpanNode", render.Render(SpanNode(TextConfig{ID: "s", Class: "t"}, render.TextNode("sp"))), Span(TextConfig{ID: "s", Class: "t"}, render.Text("sp"))},
		{"ParagraphNode", render.Render(ParagraphNode(TextConfig{ID: "p", Class: "body"}, render.TextNode("para"))), Paragraph(TextConfig{ID: "p", Class: "body"}, render.Text("para"))},
		{"HeadingNode", render.Render(HeadingNode(HeadingConfig{Level: 2, Class: "ttl"}, "Hello World")), Heading(HeadingConfig{Level: 2, Class: "ttl"}, "Hello World")},
		{"HeadingNode entity", render.Render(HeadingNode(HeadingConfig{Level: 2}, "A &amp; B")), Heading(HeadingConfig{Level: 2}, render.Text("A &amp; B"))},
		{"LinkNode fast", render.Render(LinkNode(LinkConfig{Href: "/docs", Text: "Docs"})), Link(LinkConfig{Href: "/docs", Text: "Docs"})},
		{"LinkNode attrs", render.Render(LinkNode(LinkConfig{Href: "/docs", Text: "Docs", ID: "l1", Class: "lnk", ExtraAttrs: Attrs{"data-x": "1"}})), Link(LinkConfig{Href: "/docs", Text: "Docs", ID: "l1", Class: "lnk", ExtraAttrs: Attrs{"data-x": "1"}})},
		{"LinkNode unsafe", render.Render(LinkNode(LinkConfig{Href: "javascript:alert(1)", Text: "Bad"})), Link(LinkConfig{Href: "javascript:alert(1)", Text: "Bad"})},
	} {
		if tc.got != tc.want {
			t.Errorf("%s mismatch:\ngot:  %s\nwant: %s", tc.name, tc.got, tc.want)
		}
	}
}

func TestNodeBuildersPanicOnMissingRequiredFields(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func()
	}{
		{"NavNode missing label", func() { NavNode(NavConfig{}) }},
		{"HeadingNode bad level", func() { HeadingNode(HeadingConfig{Level: 0}, "x") }},
		{"LinkNode missing href", func() { LinkNode(LinkConfig{Text: "x"}) }},
		{"LinkNode missing text", func() { LinkNode(LinkConfig{Href: "/x"}) }},
	} {
		t.Run(tc.name, func(t *testing.T) { mustPanic(t, "", tc.fn) })
	}
}

func TestLinkAndLinkNodeStripCaseInsensitiveExtraHref(t *testing.T) {
	for _, cfg := range []LinkConfig{
		{Href: "javascript:alert(1)", Text: "Bad", ExtraAttrs: Attrs{"href": "https://evil.example"}},
		{Href: "javascript:alert(1)", Text: "Bad", ExtraAttrs: Attrs{"HREF": "javascript:alert(2)"}},
	} {
		want, got := Link(cfg), render.Render(LinkNode(cfg))
		if got != want || got != `<a>Bad</a>` {
			t.Errorf("LinkNode(%+v) = %s, want %s", cfg, got, want)
		}
	}
	validCfg := LinkConfig{Href: "/safe", Text: "Safe", ExtraAttrs: Attrs{"HREF": "javascript:alert(1)", "data-k": "1"}}
	if got, want := render.Render(LinkNode(validCfg)), Link(validCfg); got != want || got != `<a data-k="1" href="/safe">Safe</a>` {
		t.Errorf("valid LinkNode = %s, want %s", got, want)
	}
}

func TestHeadingAutoIDIsCappedAndUnescaped(t *testing.T) {
	got := string(Heading(HeadingConfig{Level: 2}, render.Text(strings.Repeat("word ", 40))))
	id := got[strings.Index(got, `id="heading-`)+len(`id="heading-`):]
	id = id[:strings.Index(id, `"`)]
	if len(id) > 64 || id == "" {
		t.Fatalf("auto id %q is %d bytes, want 1..64", id, len(id))
	}
	assertContains(t, Heading(HeadingConfig{Level: 2}, render.Text("Don't panic")), `id="heading-don-t-panic"`)
}

func TestMainIsAFocusableSkipTarget(t *testing.T) {
	assertContains(t, Main(MainConfig{}), `id="main-content"`, `tabindex="-1"`)
	assertNotContains(t, Main(MainConfig{ExtraAttrs: Attrs{"tabindex": "0"}}), `tabindex="-1"`)
}

func TestSafeExtraAttrsDropsDataFui(t *testing.T) {
	assertAttrsEqual(t, SafeExtraAttrs(Attrs{"data-fui-toggle": "x", "DATA-FUI-OPEN": "y", "data-testid": "keep"}), Attrs{"data-testid": "keep"})
}

func TestImageAcceptsRasterDataButScriptDoesNot(t *testing.T) {
	const data = "data:image/png;base64,iVBORw0KGgo="
	assertContains(t, Image(ImageConfig{Src: data, Alt: "dot"}), `src="`+data+`"`)
	assertNotContains(t, Script("data:text/javascript,alert(1)"), "src=")
}

func TestTextAreaKeepsLeadingNewline(t *testing.T) {
	for value, want := range map[string]string{
		"\nafter a blank line": "\nafter a blank line", "\n\ntwo blank lines": "\n\ntwo blank lines",
		"\r\nwindows": "\nwindows", "\rold mac": "\nold mac", "plain": "plain",
	} {
		markup := string(TextArea(TextAreaConfig{Name: "body", Content: value}))
		z := xhtml.NewTokenizer(strings.NewReader(markup))
		z.Next()
		var got string
		if z.Next() == xhtml.TextToken {
			got = string(z.Text())
		}
		if got = strings.TrimPrefix(got, "\n"); got != want {
			t.Errorf("content %q: got %q, want %q (%q)", value, got, want, markup)
		}
	}
}

func checkURLSurface(t *testing.T, name string, anchor bool, renderFn func(string) render.HTML) {
	t.Helper()
	for _, u := range []string{"javascript:alert(1)", "JaVaScRiPt:alert(1)", "  javascript:alert(1)", "data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg==", "//evil.example/steal", "https://ok.example/%0d%0aX-Injected:1"} {
		got := string(renderFn(u))
		if strings.Contains(got, "javascript") || strings.Contains(got, "data:text/html") || strings.Contains(got, "//evil.example") || strings.Contains(got, "%0d") {
			t.Errorf("SECURITY: [xss] %s kept unsafe URL %q: %s", name, u, got)
		}
	}
	for _, ok := range []string{"/relative/path", "https://ok.example/x", "#frag"} {
		if got := string(renderFn(ok)); !strings.Contains(got, ok) {
			t.Errorf("%s dropped safe URL %q: %s", name, ok, got)
		}
	}
	if got := string(renderFn("mailto:a@b.example")); strings.Contains(got, "mailto:") != anchor {
		t.Errorf("SECURITY: [xss] %s mailto: mismatch (anchor=%v): %s", name, anchor, got)
	}
}

func TestHTMLBuildersDropJSSchemes(t *testing.T) {
	for _, s := range []struct {
		name   string
		anchor bool
		render func(string) render.HTML
	}{
		{"Link.Href", true, func(u string) render.HTML { return Link(LinkConfig{Href: u, Text: "x"}) }},
		{"LinkHTML.Href", true, func(u string) render.HTML { return LinkHTML(LinkHTMLConfig{Href: u, Content: render.Text("x")}) }},
		{"Form.Action", true, func(u string) render.HTML { return Form(FormConfig{Method: "post", Action: u}) }},
		{"Image.Src", false, func(u string) render.HTML { return Image(ImageConfig{Src: u, Alt: "x"}) }},
		{"Source.Src", false, func(u string) render.HTML { return Source(SourceConfig{Src: u, Type: "video/mp4"}) }},
		{"StyleSheet", false, StyleSheet},
		{"Script", false, Script},
	} {
		t.Run(s.name, func(t *testing.T) { checkURLSurface(t, s.name, s.anchor, s.render) })
	}
}
