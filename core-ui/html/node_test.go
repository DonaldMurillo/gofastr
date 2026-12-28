package html

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestNodeBuildersMatchHTMLBuilders(t *testing.T) {
	if got, want := render.Render(DivNode(DivConfig{ID: "d", Class: "box", Role: "region", AriaLabel: "Main"}, render.TextNode("hi"))),
		Div(DivConfig{ID: "d", Class: "box", Role: "region", AriaLabel: "Main"}, render.Text("hi")); got != want {
		t.Errorf("DivNode mismatch:\ngot:  %s\nwant: %s", got, want)
	}
	if got, want := render.Render(HeaderNode(HeaderConfig{ID: "h", Class: "top", Banner: true}, render.TextNode("hdr"))),
		Header(HeaderConfig{ID: "h", Class: "top", Banner: true}, render.Text("hdr")); got != want {
		t.Errorf("HeaderNode mismatch:\ngot:  %s\nwant: %s", got, want)
	}
	if got, want := render.Render(NavNode(NavConfig{ID: "n", Class: "nav", Label: "Primary", LabelledBy: "hdr"}, render.TextNode("links"))),
		Nav(NavConfig{ID: "n", Class: "nav", Label: "Primary", LabelledBy: "hdr"}, render.Text("links")); got != want {
		t.Errorf("NavNode mismatch:\ngot:  %s\nwant: %s", got, want)
	}
	list := ListConfig{ID: "l", Class: "menu", ExtraAttrs: Attrs{"Role": "none", "data-x": "1"}}
	item := ListItemConfig{ID: "i", Class: "row", ExtraAttrs: Attrs{"data-x": "1"}}
	if got, want := render.Render(UnorderedListNode(list, ListItem(item, render.Text("a&b")))),
		UnorderedList(list, ListItem(item, render.Text("a&b"))); got != want {
		t.Errorf("UnorderedListNode mismatch:\ngot:  %s\nwant: %s", got, want)
	}
	if got, want := render.Render(SpanNode(TextConfig{ID: "s", Class: "t"}, render.TextNode("sp"))),
		Span(TextConfig{ID: "s", Class: "t"}, render.Text("sp")); got != want {
		t.Errorf("SpanNode mismatch:\ngot:  %s\nwant: %s", got, want)
	}
	if got, want := render.Render(ParagraphNode(TextConfig{ID: "p", Class: "body"}, render.TextNode("para"))),
		Paragraph(TextConfig{ID: "p", Class: "body"}, render.Text("para")); got != want {
		t.Errorf("ParagraphNode mismatch:\ngot:  %s\nwant: %s", got, want)
	}
	if got, want := render.Render(HeadingNode(HeadingConfig{Level: 2, Class: "ttl"}, "Hello World")),
		Heading(HeadingConfig{Level: 2, Class: "ttl"}, "Hello World"); got != want {
		t.Errorf("HeadingNode mismatch:\ngot:  %s\nwant: %s", got, want)
	}
	if got, want := render.Render(HeadingNode(HeadingConfig{Level: 2}, "A &amp; B")),
		Heading(HeadingConfig{Level: 2}, render.Text("A &amp; B")); got != want {
		t.Errorf("HeadingNode literal entity mismatch:\ngot:  %s\nwant: %s", got, want)
	}
	if got, want := render.Render(LinkNode(LinkConfig{Href: "/docs", Text: "Docs"})),
		Link(LinkConfig{Href: "/docs", Text: "Docs"}); got != want {
		t.Errorf("LinkNode fast path mismatch:\ngot:  %s\nwant: %s", got, want)
	}
	if got, want := render.Render(LinkNode(LinkConfig{Href: "/docs", Text: "Docs", ID: "l1", Class: "lnk", ExtraAttrs: Attrs{"data-x": "1"}})),
		Link(LinkConfig{Href: "/docs", Text: "Docs", ID: "l1", Class: "lnk", ExtraAttrs: Attrs{"data-x": "1"}}); got != want {
		t.Errorf("LinkNode attrs path mismatch:\ngot:  %s\nwant: %s", got, want)
	}
	if got, want := render.Render(LinkNode(LinkConfig{Href: "javascript:alert(1)", Text: "Bad"})),
		Link(LinkConfig{Href: "javascript:alert(1)", Text: "Bad"}); got != want {
		t.Errorf("LinkNode unsafe href mismatch:\ngot:  %s\nwant: %s", got, want)
	}
}

func TestNodeBuildersPanicOnMissingRequiredFields(t *testing.T) {
	cases := []struct {
		name string
		fn   func()
	}{
		{"NavNode missing label", func() { NavNode(NavConfig{}) }},
		{"HeadingNode bad level", func() { HeadingNode(HeadingConfig{Level: 0}, "x") }},
		{"LinkNode missing href", func() { LinkNode(LinkConfig{Text: "x"}) }},
		{"LinkNode missing text", func() { LinkNode(LinkConfig{Href: "/x"}) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("expected panic for %s", tc.name)
				}
			}()
			tc.fn()
		})
	}
}

func TestLinkAndLinkNodeStripCaseInsensitiveExtraHref(t *testing.T) {
	badCases := []LinkConfig{
		{Href: "javascript:alert(1)", Text: "Bad", ExtraAttrs: Attrs{"href": "https://evil.example"}},
		{Href: "javascript:alert(1)", Text: "Bad", ExtraAttrs: Attrs{"HREF": "javascript:alert(2)"}},
	}
	for _, cfg := range badCases {
		want := Link(cfg)
		got := render.Render(LinkNode(cfg))
		if got != want {
			t.Errorf("LinkNode(%+v) = %s, want %s", cfg, got, want)
		}
		if got != `<a>Bad</a>` {
			t.Errorf("refused Href leaked extra href attr: %s", got)
		}
	}

	validCfg := LinkConfig{Href: "/safe", Text: "Safe", ExtraAttrs: Attrs{"HREF": "javascript:alert(1)", "data-k": "1"}}
	want := Link(validCfg)
	got := render.Render(LinkNode(validCfg))
	if got != want {
		t.Errorf("LinkNode valid Href mismatch: got %s, want %s", got, want)
	}
	if got != `<a data-k="1" href="/safe">Safe</a>` {
		t.Errorf("uppercase HREF survived alongside valid Href: %s", got)
	}
}
