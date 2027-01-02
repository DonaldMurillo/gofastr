package html

import (
	"fmt"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
	xhtml "golang.org/x/net/html"
)

func assertContains(t *testing.T, got render.HTML, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(string(got), s) {
			t.Errorf("expected HTML to contain %q, got %q", s, got)
		}
	}
}

func assertNotContains(t *testing.T, got render.HTML, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if strings.Contains(string(got), s) {
			t.Errorf("expected HTML NOT to contain %q, got %q", s, got)
		}
	}
}

func mustPanic(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected panic (%q)", want)
		}
		if want != "" && !strings.Contains(fmt.Sprint(r), want) {
			t.Fatalf("panic %q does not contain %q", r, want)
		}
	}()
	fn()
}

func assertAttrsEqual(t *testing.T, got, want Attrs) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("key %q: got %q, want %q", k, got[k], v)
		}
	}
}

func TestMergeAttrs(t *testing.T) {
	for _, tt := range []struct {
		name   string
		inputs []Attrs
		want   Attrs
	}{
		{"nil input", nil, nil},
		{"single map", []Attrs{{"a": "1"}}, Attrs{"a": "1"}},
		{"merge two", []Attrs{{"a": "1"}, {"b": "2"}}, Attrs{"a": "1", "b": "2"}},
		{"overwrite", []Attrs{{"a": "1"}, {"a": "2"}}, Attrs{"a": "2"}},
		{"nil in list", []Attrs{nil, {"a": "1"}}, Attrs{"a": "1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := MergeAttrs(tt.inputs...)
			if tt.want == nil {
				if got != nil {
					t.Fatalf("expected nil, got %v", got)
				}
				return
			}
			assertAttrsEqual(t, got, tt.want)
		})
	}
}

func TestClasses(t *testing.T) {
	for _, tt := range []struct {
		name  string
		input map[string]bool
		want  string
	}{
		{"empty", map[string]bool{}, ""},
		{"all false", map[string]bool{"a": false, "b": false}, ""},
		{"single true", map[string]bool{"active": true}, "active"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := Classes(tt.input)
			if tt.want == "" {
				if got != nil {
					t.Errorf("expected nil, got %v", got)
				}
				return
			}
			if got == nil || got["class"] != tt.want {
				t.Errorf("Classes() = %v, want class=%q", got, tt.want)
			}
		})
	}
	got := Classes(map[string]bool{"active": true, "big": true, "skip": false})
	if got == nil || !strings.Contains(got["class"], "active") || !strings.Contains(got["class"], "big") || strings.Contains(got["class"], "skip") {
		t.Fatalf("unexpected Classes: %v", got)
	}
}

func TestDataAttrs(t *testing.T) {
	assertAttrsEqual(t, DataAttrs(map[string]string{"id": "123", "role": "admin"}), Attrs{"data-id": "123", "data-role": "admin"})
	if got := DataAttrs(nil); got != nil {
		t.Errorf("expected nil, got %v", got)
	}
}

func TestID(t *testing.T) {
	if got := ID("my-element"); got["id"] != "my-element" {
		t.Errorf("ID() = %v", got)
	}
}

func TestAria(t *testing.T) {
	if got := Aria("label", "Close dialog"); got["aria-label"] != "Close dialog" {
		t.Errorf("Aria() = %v", got)
	}
}

func TestHeading(t *testing.T) {
	t.Run("h1 through h6", func(t *testing.T) {
		for level := 1; level <= 6; level++ {
			h := Heading(HeadingConfig{Level: level}, render.Text("Title"))
			if got, want := string(h)[1:3], string([]byte{'h', byte('0' + level)}); got != want {
				t.Errorf("Heading(%d) tag %q, want %q", level, got, want)
			}
			assertContains(t, h, "Title", "</h")
		}
	})
	t.Run("auto-generates id", func(t *testing.T) {
		assertContains(t, Heading(HeadingConfig{Level: 2}, render.Text("Hello World")), `id="heading-hello-world"`)
	})
	t.Run("slug strips HTML entities from escaped text", func(t *testing.T) {
		h := Heading(HeadingConfig{Level: 2}, render.Text("Hi, I'm Donald"))
		assertNotContains(t, h, "-39-")
		assertContains(t, h, `id="heading-hi-i-m-donald"`)
	})
	t.Run("slug handles ampersands and quotes", func(t *testing.T) {
		assertContains(t, Heading(HeadingConfig{Level: 2}, render.Text(`Tom & Jerry "the best"`)), `id="heading-tom-jerry-the-best"`)
	})
	t.Run("preserves explicit id", func(t *testing.T) {
		h := Heading(HeadingConfig{Level: 1, ID: "custom-id"}, render.Text("Title"))
		assertContains(t, h, `id="custom-id"`)
		assertNotContains(t, h, `id="heading-`)
	})
	t.Run("panics on invalid level", func(t *testing.T) { mustPanic(t, "", func() { Heading(HeadingConfig{Level: 0}, render.Text("Low")) }) })
	t.Run("panics on level > 6", func(t *testing.T) {
		mustPanic(t, "", func() { Heading(HeadingConfig{Level: 10}, render.Text("High")) })
	})
	t.Run("nil children", func(t *testing.T) { assertContains(t, Heading(HeadingConfig{Level: 3}), "<h3", "</h3>") })
}

func TestParagraph(t *testing.T) {
	assertContains(t, Paragraph(TextConfig{}, render.Text("Hello")), "<p>", "Hello", "</p>")
	assertContains(t, Paragraph(TextConfig{Class: "lead"}, render.Text("Intro")), `class="lead"`)
}
func TestSpan(t *testing.T) {
	assertContains(t, Span(TextConfig{}, render.Text("inline")), "<span>", "inline")
}
func TestStrong(t *testing.T) {
	assertContains(t, Strong(TextConfig{}, render.Text("bold")), "<strong>", "bold")
}
func TestEm(t *testing.T) {
	assertContains(t, Em(TextConfig{}, render.Text("italic")), "<em>", "italic")
}
func TestCode(t *testing.T) {
	assertContains(t, Code(TextConfig{}, render.Text("x := 1")), "<code>", "x := 1")
}
func TestPre(t *testing.T) {
	assertContains(t, Pre(TextConfig{}, render.Text("  indented  ")), "<pre>", "  indented  ")
}
func TestKbd(t *testing.T) { assertContains(t, Kbd(TextConfig{}, render.Text("Esc")), "<kbd>", "Esc") }
func TestKbdWithClass(t *testing.T) {
	assertContains(t, Kbd(TextConfig{Class: "ui-shortcut-key"}, render.Text("⌘")), `class="ui-shortcut-key"`, "⌘")
}
func TestBlockquote(t *testing.T) {
	assertContains(t, Blockquote(TextConfig{ExtraAttrs: Attrs{"cite": "https://example.com"}}, render.Text("Quote")), "<blockquote", "Quote", `cite="https://example.com"`)
}
func TestCite(t *testing.T) {
	assertContains(t, Cite(TextConfig{}, render.Text("Work Title")), "<cite>", "Work Title")
}
func TestSmall(t *testing.T) {
	assertContains(t, Small(TextConfig{}, render.Text("fine print")), "<small>")
}
func TestMark(t *testing.T) {
	assertContains(t, Mark(TextConfig{}, render.Text("highlighted")), "<mark>")
}
func TestAbbr(t *testing.T) {
	assertContains(t, Abbr(AbbrConfig{Title: "HyperText Markup Language"}, render.Text("HTML")), "<abbr", `title="HyperText Markup Language"`, "HTML")
}
func TestTime(t *testing.T) {
	assertContains(t, Time(TimeConfig{Datetime: "2024-01-15"}, render.Text("Jan 15")), "<time", `datetime="2024-01-15"`, "Jan 15")
}

func TestDiv(t *testing.T) {
	assertContains(t, Div(DivConfig{}, render.Text("content")), "<div>", "content")
}
func TestTemplate(t *testing.T) {
	assertContains(t, Template(TemplateConfig{ID: "row-tpl"}, render.Text("row")), `<template id="row-tpl">`, "row", "</template>")
}
func TestArticle(t *testing.T) {
	assertContains(t, Article(ArticleConfig{}, render.Text("post")), "<article>")
}

func TestSection(t *testing.T) {
	t.Run("requires Label or LabelledBy", func(t *testing.T) { mustPanic(t, "", func() { Section(SectionConfig{}) }) })
	t.Run("with Label adds role=region", func(t *testing.T) {
		assertContains(t, Section(SectionConfig{Label: "Features"}, render.Text("content")), "<section", `role="region"`, `aria-label="Features"`)
	})
	t.Run("with LabelledBy adds role=region", func(t *testing.T) {
		assertContains(t, Section(SectionConfig{LabelledBy: "heading-1"}, render.Text("content")), `role="region"`, `aria-labelledby="heading-1"`)
	})
}

func TestMain(t *testing.T) {
	assertContains(t, Main(MainConfig{}, render.Text("main content")), "<main", `role="main"`, `id="main-content"`)
	t.Run("preserves explicit id", func(t *testing.T) { assertContains(t, Main(MainConfig{ID: "content"}), `id="content"`) })
}
func TestHeader(t *testing.T) {
	h := Header(HeaderConfig{}, render.Text("header"))
	assertContains(t, h, "<header")
	assertNotContains(t, h, `role="banner"`)
}
func TestHeaderBanner(t *testing.T) {
	assertContains(t, Header(HeaderConfig{Banner: true}, render.Text("header")), "<header", `role="banner"`)
}
func TestFooter(t *testing.T) {
	f := Footer(FooterConfig{}, render.Text("footer"))
	assertContains(t, f, "<footer")
	assertNotContains(t, f, `role="contentinfo"`)
}
func TestFooterContentInfo(t *testing.T) {
	assertContains(t, Footer(FooterConfig{ContentInfo: true}, render.Text("footer")), "<footer", `role="contentinfo"`)
}
func TestNav(t *testing.T) {
	assertContains(t, Nav(NavConfig{Label: "Main nav"}, render.Text("links")), "<nav", `role="navigation"`, `aria-label="Main nav"`)
}
func TestAside(t *testing.T) {
	assertContains(t, Aside(AsideConfig{Label: "Sidebar"}, render.Text("sidebar")), "<aside", `role="complementary"`)
}
func TestFigure(t *testing.T) {
	assertContains(t, Figure(FigureConfig{}, render.Text("fig content")), "<figure>")
}
func TestFigCaption(t *testing.T) {
	assertContains(t, FigCaption(FigCaptionConfig{}, render.Text("caption")), "<figcaption>")
}
func TestDetails(t *testing.T) {
	assertContains(t, Details(DetailsConfig{}, render.Text("disclosed content")), "<details>")
}
func TestSummary(t *testing.T) {
	assertContains(t, Summary(SummaryConfig{}, render.Text("click to expand")), "<summary>")
}

func TestButton(t *testing.T) {
	t.Run("with label", func(t *testing.T) {
		assertContains(t, Button(ButtonConfig{Label: "Submit"}), "<button", `type="button"`, `aria-label="Submit"`, "Submit")
	})
	t.Run("empty label no aria-label panics", func(t *testing.T) { mustPanic(t, "", func() { Button(ButtonConfig{Class: "icon-btn"}) }) })
	t.Run("respects explicit type", func(t *testing.T) {
		assertContains(t, Button(ButtonConfig{Label: "Go", Type: "submit"}), `type="submit"`)
	})
	t.Run("AriaLabel alone satisfies the icon-only accessible-name guard", func(t *testing.T) {
		assertContains(t, Button(ButtonConfig{AriaLabel: "Close", Class: "icon-btn"}), `aria-label="Close"`)
	})
	t.Run("AriaLabel overrides the Label-derived accessible name", func(t *testing.T) {
		b := Button(ButtonConfig{Label: "Revoke", AriaLabel: "Revoke admin from Alice"})
		assertContains(t, b, `aria-label="Revoke admin from Alice"`, ">Revoke</button>")
		assertNotContains(t, b, `aria-label="Revoke"`)
	})
}

func TestLink(t *testing.T) {
	assertContains(t, Link(LinkConfig{Href: "/about", Text: "About Us"}), "<a", `href="/about"`, "About Us")
}
func TestForm(t *testing.T) {
	assertContains(t, Form(FormConfig{Method: "POST", Action: "/submit"}, render.Text("form content")), "<form", `method="POST"`, `action="/submit"`)
}
func TestFormEmptyAction(t *testing.T) {
	f := Form(FormConfig{Method: "GET"})
	assertContains(t, f, `method="GET"`)
	assertNotContains(t, f, "action=")
}
func TestInput(t *testing.T) {
	inp := Input(InputConfig{Type: "text", Name: "email", ID: "email-field"})
	assertContains(t, inp, "<input", `type="text"`, `name="email"`, `id="email-field"`)
	assertNotContains(t, inp, "</input>")
}
func TestInputValueAndPlaceholder(t *testing.T) {
	assertContains(t, Input(InputConfig{Type: "text", Name: "q", Value: "hello", Placeholder: "search…"}), `value="hello"`, `placeholder="search…"`)
}
func TestInputOmitsEmptyValue(t *testing.T) {
	assertNotContains(t, Input(InputConfig{Type: "text", Name: "q"}), "value=", "placeholder=")
}
func TestInputConfig_TypedFieldOverridesAttrs(t *testing.T) {
	inp := Input(InputConfig{Type: "text", Name: "q", Value: "typed-wins", ExtraAttrs: Attrs{"value": "attrs-loses"}})
	assertContains(t, inp, `value="typed-wins"`)
	assertNotContains(t, inp, `value="attrs-loses"`)
}
func TestLabel(t *testing.T) {
	assertContains(t, Label(LabelConfig{For: "email-field", Text: "Email Address"}), "<label", `for="email-field"`, "Email Address")
}
func TestSelect(t *testing.T) {
	s := Select(SelectConfig{Name: "country", Options: []SelectOption{{Value: "us", Text: "United States"}, {Value: "ca", Text: "Canada", Selected: true}}})
	assertContains(t, s, "<select", `name="country"`, `value="us"`, "United States", `value="ca"`, "Canada", `selected="selected"`)
}
func TestOption(t *testing.T) {
	assertContains(t, Option("val", "Label", true), "<option", `value="val"`, `selected="selected"`, "Label")
	assertNotContains(t, Option("val2", "Label2", false), "selected")
}
func TestTextArea(t *testing.T) {
	assertContains(t, TextArea(TextAreaConfig{Name: "description", Rows: 5}), "<textarea", `name="description"`, `rows="5"`, "</textarea>")
}
func TestTextAreaContent(t *testing.T) {
	ta := TextArea(TextAreaConfig{Name: "bio", Content: "Hello <world>"})
	assertContains(t, ta, "<textarea", "Hello &lt;world&gt;")
	assertNotContains(t, ta, "<world>")
}
func TestTextAreaPlaceholder(t *testing.T) {
	assertContains(t, TextArea(TextAreaConfig{Name: "bio", Placeholder: "tell us…"}), `placeholder="tell us…"`)
}
func TestTextAreaCols(t *testing.T) {
	assertContains(t, TextArea(TextAreaConfig{Name: "bio", Cols: 80}), `cols="80"`)
}
func TestTextAreaContentAndAttrsCoexist(t *testing.T) {
	assertContains(t, TextArea(TextAreaConfig{Name: "bio", Content: "hello", ExtraAttrs: Attrs{"data-extra": "x", "aria-label": "Bio"}}), ">hello</textarea>", `data-extra="x"`, `aria-label="Bio"`)
}
func TestFieldSet(t *testing.T) {
	assertContains(t, FieldSet(FieldSetConfig{Legend: "Personal Info"}, render.Text("fields here")), "<fieldset", "<legend>", "Personal Info", "fields here")
}
func TestLegend(t *testing.T) {
	assertContains(t, Legend(TextConfig{}, render.Text("Group Label")), "<legend>", "Group Label")
}

func TestOrderedList(t *testing.T) {
	assertContains(t, OrderedList(ListConfig{}, render.Text("item")), "<ol", `role="list"`)
}
func TestUnorderedList(t *testing.T) {
	assertContains(t, UnorderedList(ListConfig{}, render.Text("item")), "<ul", `role="list"`)
}
func TestListItem(t *testing.T) {
	li := ListItem(ListItemConfig{}, render.Text("first"))
	assertContains(t, li, "<li")
	assertNotContains(t, li, "role=")
}
func TestDescriptionList(t *testing.T) {
	assertContains(t, DescriptionList(TextConfig{}, render.Text("content")), "<dl>")
}
func TestDescriptionTerm(t *testing.T) {
	assertContains(t, DescriptionTerm(TextConfig{}, render.Text("Term")), "<dt>")
}
func TestDescriptionDetail(t *testing.T) {
	assertContains(t, DescriptionDetail(TextConfig{}, render.Text("Definition")), "<dd>")
}

func TestTable(t *testing.T) {
	assertContains(t, Table(TableConfig{}, render.Text("table content")), "<table", `role="table"`)
}
func TestCaption(t *testing.T) {
	assertContains(t, Caption(CaptionConfig{}, render.Text("Q1 Sales")), "<caption>", "Q1 Sales")
}
func TestThead(t *testing.T) {
	assertContains(t, Thead(TableSectionConfig{}, render.Text("head")), "<thead", `role="rowgroup"`)
}
func TestTbody(t *testing.T) {
	assertContains(t, Tbody(TableSectionConfig{}, render.Text("body")), "<tbody", `role="rowgroup"`)
}
func TestTfoot(t *testing.T) {
	assertContains(t, Tfoot(TableSectionConfig{}, render.Text("foot")), "<tfoot", `role="rowgroup"`)
}
func TestTableRow(t *testing.T) {
	assertContains(t, TableRow(TableRowConfig{}, render.Text("row")), "<tr", `role="row"`)
}
func TestTH(t *testing.T) {
	t.Run("default scope=col", func(t *testing.T) {
		assertContains(t, TH(THConfig{}, render.Text("Name")), "<th", `scope="col"`, `role="columnheader"`)
	})
	t.Run("scope=row", func(t *testing.T) {
		assertContains(t, TH(THConfig{Scope: "row"}, render.Text("Total")), `scope="row"`, `role="rowheader"`)
	})
	for _, c := range []struct{ scope, scopeOut, role string }{
		{"rowgroup", "rowgroup", "rowheader"}, {"RowGroup", "rowgroup", "rowheader"}, {"ROW", "row", "rowheader"},
		{"colgroup", "colgroup", "columnheader"}, {"COLGROUP", "colgroup", "columnheader"},
	} {
		assertContains(t, TH(THConfig{Scope: c.scope}, render.Text("Q1")), `scope="`+c.scopeOut+`"`, `role="`+c.role+`"`)
	}
}
func TestTD(t *testing.T) {
	assertContains(t, TD(TDConfig{}, render.Text("data")), "<td", `role="cell"`)
}

func TestImage(t *testing.T) {
	t.Run("with alt text", func(t *testing.T) {
		img := Image(ImageConfig{Src: "/photo.jpg", Alt: "A sunset"})
		assertContains(t, img, "<img", `src="/photo.jpg"`, `alt="A sunset"`)
		assertNotContains(t, img, "role=", "</img>")
	})
	t.Run("decorative (empty alt)", func(t *testing.T) {
		assertContains(t, Image(ImageConfig{Src: "/decor.png"}), `alt=""`, `role="presentation"`)
	})
	t.Run("requires Src", func(t *testing.T) { mustPanic(t, "", func() { Image(ImageConfig{Alt: "no src"}) }) })
}

func TestIFrame(t *testing.T) {
	t.Run("sandboxed by default", func(t *testing.T) {
		assertContains(t, IFrame(IFrameConfig{Src: "/preview", Title: "Preview"}), "<iframe", `src="/preview"`, `title="Preview"`, `sandbox=""`, "</iframe>")
	})
	t.Run("sandbox tokens", func(t *testing.T) {
		assertContains(t, IFrame(IFrameConfig{Src: "/p", Title: "P", Sandbox: "allow-popups"}), `sandbox="allow-popups"`)
	})
	t.Run("unsandboxed opt-out", func(t *testing.T) {
		assertNotContains(t, IFrame(IFrameConfig{Src: "/p", Title: "P", Unsandboxed: true}), "sandbox")
	})
	t.Run("extra attrs cannot lift sandbox", func(t *testing.T) {
		f := IFrame(IFrameConfig{Src: "/p", Title: "P", ExtraAttrs: Attrs{"SANDBOX": "allow-scripts allow-same-origin", "Src": "https://evil.example/", "srcdoc": "<script>alert(1)</script>", "Title": "x", "loading": "lazy"}})
		assertNotContains(t, f, "allow-scripts", "evil.example", "srcdoc")
		assertContains(t, f, `loading="lazy"`)
	})
	t.Run("refused scheme omits src", func(t *testing.T) {
		assertNotContains(t, IFrame(IFrameConfig{Src: "javascript:alert(1)", Title: "P"}), "src=")
	})
	for name, cfg := range map[string]IFrameConfig{"requires Src": {Title: "P"}, "requires Title": {Src: "/p"}} {
		t.Run(name, func(t *testing.T) { mustPanic(t, "", func() { IFrame(cfg) }) })
	}
}

func TestAudio(t *testing.T) {
	assertContains(t, Audio(AudioConfig{ExtraAttrs: Attrs{"controls": "controls"}}, render.Text("fallback")), "<audio", `controls="controls"`, "fallback")
}
func TestVideo(t *testing.T) {
	assertContains(t, Video(VideoConfig{ExtraAttrs: Attrs{"controls": "controls"}}, render.Text("fallback")), "<video", `controls="controls"`)
}
func TestSource(t *testing.T) {
	s := Source(SourceConfig{Src: "movie.mp4", Type: "video/mp4"})
	assertContains(t, s, "<source", `src="movie.mp4"`, `type="video/mp4"`)
	assertNotContains(t, s, "</source>")
}
func TestHR(t *testing.T) {
	h := HR(TextConfig{})
	assertContains(t, h, "<hr>")
	assertNotContains(t, h, "</hr>")
}
func TestBR(t *testing.T) { b := BR(); assertContains(t, b, "<br>"); assertNotContains(t, b, "</br>") }
func TestMeta(t *testing.T) {
	assertContains(t, Meta("description", "A great site"), "<meta", `name="description"`, `content="A great site"`)
}
func TestStyleSheet(t *testing.T) {
	assertContains(t, StyleSheet("/css/app.css"), "<link", `rel="stylesheet"`, `href="/css/app.css"`)
}
func TestScript(t *testing.T) {
	assertContains(t, Script("/js/app.js"), "<script", `src="/js/app.js"`, "</script>")
}

func TestAutoEscaping(t *testing.T) {
	const xss = "<script>alert('xss')</script>"
	t.Run("Paragraph escapes content", func(t *testing.T) {
		p := Paragraph(TextConfig{}, render.Text(xss))
		assertNotContains(t, p, "<script>")
		assertContains(t, p, "&lt;script&gt;")
	})
	t.Run("Span escapes content", func(t *testing.T) { assertNotContains(t, Span(TextConfig{}, render.Text(xss)), "<script>") })
	t.Run("Link escapes text", func(t *testing.T) { assertNotContains(t, Link(LinkConfig{Href: "/page", Text: xss}), "<script>") })
	t.Run("Label escapes text", func(t *testing.T) { assertNotContains(t, Label(LabelConfig{For: "field", Text: xss}), "<script>") })
}

func TestZeroConfigNoPanic(t *testing.T) {
	for _, el := range []struct {
		name string
		html render.HTML
	}{
		{"Div", Div(DivConfig{})}, {"Template", Template(TemplateConfig{})}, {"Article", Article(ArticleConfig{})},
		{"Paragraph", Paragraph(TextConfig{})}, {"Span", Span(TextConfig{})}, {"Strong", Strong(TextConfig{})},
		{"Em", Em(TextConfig{})}, {"Code", Code(TextConfig{})}, {"Pre", Pre(TextConfig{})},
		{"Blockquote", Blockquote(TextConfig{})}, {"Cite", Cite(TextConfig{})}, {"Small", Small(TextConfig{})},
		{"Mark", Mark(TextConfig{})}, {"Figure", Figure(FigureConfig{})}, {"FigCaption", FigCaption(FigCaptionConfig{})},
		{"Details", Details(DetailsConfig{})}, {"Summary", Summary(SummaryConfig{})}, {"Legend", Legend(TextConfig{})},
		{"Caption", Caption(CaptionConfig{})}, {"DescriptionList", DescriptionList(TextConfig{})},
		{"DescriptionTerm", DescriptionTerm(TextConfig{})}, {"DescriptionDetail", DescriptionDetail(TextConfig{})},
	} {
		t.Run(el.name, func(t *testing.T) {
			if el.html == "" {
				t.Errorf("%s produced empty HTML", el.name)
			}
		})
	}
}

func TestFullTable(t *testing.T) {
	tbl := Table(TableConfig{Class: "data-table"},
		Caption(CaptionConfig{}, render.Text("Sales Report")),
		Thead(TableSectionConfig{}, TableRow(TableRowConfig{}, TH(THConfig{}, render.Text("Product")), TH(THConfig{}, render.Text("Revenue")))),
		Tbody(TableSectionConfig{}, TableRow(TableRowConfig{}, TD(TDConfig{}, render.Text("Widget A")), TD(TDConfig{}, render.Text("$1,200")))),
	)
	assertContains(t, tbl, `<table`, `<caption>Sales Report</caption>`, "<thead", "<tbody", "<th", "<td", "</table>")
}

func TestFullForm(t *testing.T) {
	f := Form(FormConfig{Method: "POST", Action: "/register", Class: "form"},
		FieldSet(FieldSetConfig{Legend: "Account"},
			Label(LabelConfig{For: "email", Text: "Email"}),
			Input(InputConfig{Type: "email", Name: "email", ID: "email", ExtraAttrs: Attrs{"required": "required"}}),
		),
	)
	assertContains(t, f, `method="POST"`, `action="/register"`, "<fieldset", "<legend>Account</legend>", `<label for="email">Email</label>`, `<input`)
}

func TestGroup(t *testing.T) {
	assertContains(t, Group(GroupConfig{Role: RoleStatus, AriaLabel: "3 items"}, render.Text("3 items")), `role="status"`, "3 items")
}
func TestButtonGroup(t *testing.T) {
	assertContains(t, ButtonGroup(ButtonGroupConfig{}, Button(ButtonConfig{Label: "Yes"}), Button(ButtonConfig{Label: "No"})), `role="group"`, "Yes", "No")
}

func TestOnClick(t *testing.T) { assertAttrsEqual(t, OnClick("save"), Attrs{"data-action": "save"}) }
func TestOnSubmit(t *testing.T) {
	assertAttrsEqual(t, OnSubmit("submit-form"), Attrs{"data-action": "submit-form", "data-action-type": "submit"})
}
func TestOnInput(t *testing.T) {
	assertAttrsEqual(t, OnInput("search"), Attrs{"data-action": "search", "data-action-type": "input"})
}
func TestOnChange(t *testing.T) {
	assertAttrsEqual(t, OnChange("category"), Attrs{"data-action": "category", "data-action-type": "change"})
}
func TestOnClickInButton(t *testing.T) {
	assertContains(t, Button(ButtonConfig{Label: "Save", ExtraAttrs: OnClick("save")}), `data-action="save"`, "Save")
}

func TestHeadingAutoIDDeterministic(t *testing.T) {
	a, b := Heading(HeadingConfig{Level: 2}, render.Text("Overview")), Heading(HeadingConfig{Level: 2}, render.Text("Overview"))
	if a != b {
		t.Errorf("equal headings diverged:\n%s\n%s", a, b)
	}
	assertContains(t, a, `id="heading-overview"`)
}

func TestTHRowGroupHasRowHeaderRole(t *testing.T) {
	assertContains(t, TH(THConfig{Scope: "rowgroup"}, render.Text("Total")), `role="rowheader"`)
}

func TestButtonHTML(t *testing.T) {
	assertContains(t, ButtonHTML(ButtonHTMLConfig{Content: render.Raw(`<svg aria-hidden="true"></svg><span>Search</span><kbd>⌘K</kbd>`), Class: "search-trigger", ID: "search-btn"}),
		`<button`, `type="button"`, `class="search-trigger"`, `id="search-btn"`, `<span>Search</span><kbd>⌘K</kbd>`)
	assertContains(t, ButtonHTML(ButtonHTMLConfig{Content: render.Raw(`<svg viewBox="0 0 24 24"><path d="M0 0"/></svg>`), AriaLabel: "Toggle theme", Type: "submit"}),
		`type="submit"`, `aria-label="Toggle theme"`)
	assertContains(t, ButtonHTML(ButtonHTMLConfig{Content: render.Raw(`<svg></svg>`), ExtraAttrs: Attrs{"aria-labelledby": "label-id"}}), `aria-labelledby="label-id"`)
	dedup := ButtonHTML(ButtonHTMLConfig{Content: render.Raw(`<svg></svg>`), AriaLabel: "Search", ExtraAttrs: Attrs{"ARIA-LABEL": "", "TYPE": "submit"}})
	assertContains(t, dedup, `aria-label="Search"`, `type="button"`)
	assertNotContains(t, dedup, `ARIA-LABEL`, `TYPE=`)
	assertContains(t, ButtonHTML(ButtonHTMLConfig{Content: render.Raw(`<svg></svg>`), AriaLabel: "   ", ExtraAttrs: Attrs{"aria-label": "Keep me"}}), `aria-label="Keep me"`)
}

func TestButtonHTMLPanicsWithoutContentOrAccessibleName(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  ButtonHTMLConfig
	}{
		{"empty content", ButtonHTMLConfig{AriaLabel: "Search"}},
		{"blank aria-label without visible text", ButtonHTMLConfig{Content: render.Raw(`<svg></svg>`), AriaLabel: "   "}},
		{"icon-only without accessible name", ButtonHTMLConfig{Content: render.Raw(`<svg viewBox="0 0 24 24"><path d="M0 0"/></svg>`)}},
		{"whitespace-only text without accessible name", ButtonHTMLConfig{Content: render.Raw(`<span>   </span>`)}},
		{"aria-hidden svg text without accessible name", ButtonHTMLConfig{Content: render.Raw(`<svg aria-hidden="true"><text>Search</text></svg>`)}},
		{"nbsp entity only without accessible name", ButtonHTMLConfig{Content: render.Raw(`<span>&nbsp;</span>`)}},
		{"hidden attribute text without accessible name", ButtonHTMLConfig{Content: render.Raw(`<span hidden>Hidden</span>`)}},
		{"style content only without accessible name", ButtonHTMLConfig{Content: render.Raw(`<style>.x{color:red}</style>`)}},
		{"html comment only without accessible name", ButtonHTMLConfig{Content: render.Raw(`<!-- Search -->`)}},
	} {
		t.Run(tc.name, func(t *testing.T) { mustPanic(t, "", func() { ButtonHTML(tc.cfg) }) })
	}
}

func TestNavRespectsExplicitRoleInExtraAttrs(t *testing.T) {
	menu := Nav(NavConfig{Label: "Mobile navigation", ExtraAttrs: Attrs{"role": "menu"}}, render.Text("links"))
	assertContains(t, menu, `role="menu"`)
	assertNotContains(t, menu, `role="navigation"`)
	assertContains(t, Nav(NavConfig{Label: "Primary", ExtraAttrs: Attrs{"role": ""}}, render.Text("links")), `role="navigation"`)
	if got := render.Render(NavNode(NavConfig{Label: "Mobile navigation", ExtraAttrs: Attrs{"role": "menu"}}, render.TextNode("links"))); got != menu {
		t.Errorf("NavNode mismatch:\ngot:  %s\nwant: %s", got, menu)
	}
}

func TestHeadingPreservesCaseVariantExtraAttrID(t *testing.T) {
	for _, h := range []render.HTML{
		Heading(HeadingConfig{Level: 2, ExtraAttrs: Attrs{"ID": "custom"}}, render.Text("Hi")),
		render.Render(HeadingNode(HeadingConfig{Level: 2, ExtraAttrs: Attrs{"ID": "custom"}}, "Hi")),
	} {
		assertContains(t, h, `ID="custom"`)
		assertNotContains(t, h, `id="heading-hi"`)
	}
}

func TestButtonHTMLNormalizesDuplicateCaseExtraAttrsAriaLabel(t *testing.T) {
	got := ButtonHTML(ButtonHTMLConfig{Content: render.Raw(`<svg></svg>`), ExtraAttrs: Attrs{"ARIA-LABEL": "", "aria-label": "Search"}})
	assertContains(t, got, `aria-label="Search"`)
	assertNotContains(t, got, `ARIA-LABEL`)
}

func TestCheckbox(t *testing.T) {
	t.Run("renders type checkbox with name, value, id", func(t *testing.T) {
		h := Checkbox(CheckboxConfig{Name: "accept", Value: "yes", ID: "accept-terms"})
		assertContains(t, h, `<input`, `type="checkbox"`, `name="accept"`, `value="yes"`, `id="accept-terms"`)
		assertNotContains(t, h, `checked`, `</input>`)
	})
	t.Run("renders checked attribute", func(t *testing.T) {
		assertContains(t, Checkbox(CheckboxConfig{Name: "newsletter", Checked: true}), `type="checkbox"`, `checked="checked"`)
	})
	t.Run("omits value when empty", func(t *testing.T) {
		h := Checkbox(CheckboxConfig{Name: "flag"})
		assertContains(t, h, `name="flag"`)
		assertNotContains(t, h, `value=`)
	})
	t.Run("applies class", func(t *testing.T) {
		assertContains(t, Checkbox(CheckboxConfig{Name: "opt", Class: "form-check"}), `class="form-check"`)
	})
	t.Run("panics without Name", func(t *testing.T) { mustPanic(t, "Checkbox requires Name", func() { Checkbox(CheckboxConfig{}) }) })
}

func TestRadio(t *testing.T) {
	t.Run("renders type radio with name, value, id", func(t *testing.T) {
		h := Radio(RadioConfig{Name: "color", Value: "red", ID: "color-red"})
		assertContains(t, h, `<input`, `type="radio"`, `name="color"`, `value="red"`, `id="color-red"`)
		assertNotContains(t, h, `checked`, `</input>`)
	})
	t.Run("renders checked attribute", func(t *testing.T) {
		assertContains(t, Radio(RadioConfig{Name: "size", Value: "lg", Checked: true}), `type="radio"`, `checked="checked"`)
	})
	t.Run("applies class", func(t *testing.T) {
		assertContains(t, Radio(RadioConfig{Name: "plan", Value: "pro", Class: "radio-btn"}), `class="radio-btn"`)
	})
	t.Run("panics without Name", func(t *testing.T) { mustPanic(t, "Radio requires Name", func() { Radio(RadioConfig{Value: "val"}) }) })
	t.Run("panics without Value", func(t *testing.T) { mustPanic(t, "Radio requires Value", func() { Radio(RadioConfig{Name: "color"}) }) })
}

func TestButtonIconOnlyWithAriaLabelAllowed(t *testing.T) {
	assertContains(t, Button(ButtonConfig{ExtraAttrs: Attrs{"aria-label": "Close"}}), `aria-label="Close"`)
}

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
	list := ListConfig{ID: "l", Class: "menu", ExtraAttrs: Attrs{"Role": "none", "data-x": "1"}}
	item := ListItemConfig{ID: "i", Class: "row", ExtraAttrs: Attrs{"data-x": "1"}}
	if got, want := render.Render(UnorderedListNode(list, ListItem(item, render.Text("a&b")))),
		UnorderedList(list, ListItem(item, render.Text("a&b"))); got != want {
		t.Errorf("UnorderedListNode mismatch:\ngot:  %s\nwant: %s", got, want)
	}
}

func TestBuildersNameTheMissingRequiredField(t *testing.T) {
	for want, fn := range map[string]func(){
		"html: Link requires Href":       func() { Link(LinkConfig{Text: "x"}) },
		"html: Link requires Text":       func() { Link(LinkConfig{Href: "/x"}) },
		"html: LinkHTML requires Href":   func() { LinkHTML(LinkHTMLConfig{Content: "<b>x</b>"}) },
		"html: Form requires Method":     func() { Form(FormConfig{Action: "/x"}) },
		"html: Input requires Type":      func() { Input(InputConfig{Name: "q"}) },
		"html: Input requires Name":      func() { Input(InputConfig{Type: "text"}) },
		"html: Label requires For":       func() { Label(LabelConfig{Text: "Name"}) },
		"html: Label requires Text":      func() { Label(LabelConfig{For: "name"}) },
		"html: Select requires Name":     func() { Select(SelectConfig{}) },
		"html: TextArea requires Name":   func() { TextArea(TextAreaConfig{}) },
		"html: FieldSet requires Legend": func() { FieldSet(FieldSetConfig{}) },
		"html: Source requires Src":      func() { Source(SourceConfig{Type: "video/mp4"}) },
		"html: Source requires Type":     func() { Source(SourceConfig{Src: "/v.mp4"}) },
		"html: Group requires Role":      func() { Group(GroupConfig{AriaLabel: "x"}) },
		"html: Abbr requires Title":      func() { Abbr(AbbrConfig{}) },
		"html: Time requires Datetime":   func() { Time(TimeConfig{}) },
		"html: ButtonHTML requires visible": func() {
			ButtonHTML(ButtonHTMLConfig{Content: `<svg aria-hidden="true"></svg>`, ExtraAttrs: Attrs{"ARIA-LABEL": " "}})
		},
	} {
		t.Run(want, func(t *testing.T) { mustPanic(t, want, fn) })
	}
}

func TestOptionalAttributesAreWrittenOnlyWhenSet(t *testing.T) {
	for _, tc := range []struct {
		name      string
		got, want render.HTML
	}{
		{"open details", Details(DetailsConfig{Open: true}, render.Text("more")), `<details open="">more</details>`},
		{"labelled button group", ButtonGroup(ButtonGroupConfig{AriaLabel: `Text "style"`}), `<div aria-label="Text &quot;style&quot;" role="group"></div>`},
		{"mixed-case aria-label", ButtonHTML(ButtonHTMLConfig{Content: "<i></i>", ExtraAttrs: Attrs{"Aria-Label": "Close", "ARIA-LABEL": "Shut"}}),
			`<button aria-label="Shut" type="button"><i></i></button>`},
		{"bound input", Input(InputConfig{Type: "text", Name: "q", ExtraAttrs: Bind("search.q")}), `<input data-bind="search.q" name="q" type="text">`},
	} {
		if tc.got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, tc.got, tc.want)
		}
	}
	long := string(Heading(HeadingConfig{Level: 2}, render.Text(strings.Repeat("abcdefg ", 9))))
	slug, _, _ := strings.Cut(strings.TrimPrefix(long, `<h2 id="heading-`), `"`)
	if want := strings.Repeat("abcdefg-", 7) + "abcdefg"; !strings.HasPrefix(slug, want) || len(slug) > 64 {
		t.Errorf("a long heading keeps a slug of at most 64 bytes, got %d: %s", len(slug), long)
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
	for text, want := range map[string]string{
		strings.Repeat("abcdefg ", 9):       strings.Repeat("abcdefg-", 7) + "abcdefg",
		strings.Repeat("a", 63) + " b":      strings.Repeat("a", 63),
		strings.Repeat("a", 62) + " bc":     strings.Repeat("a", 62) + "-b",
		strings.Repeat("a", 63) + "é" + "b": strings.Repeat("a", 63),
	} {
		assertContains(t, Heading(HeadingConfig{Level: 2}, render.Text(text)), `id="heading-`+want+`"`)
	}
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

func TestAttrListMatchesBuilders(t *testing.T) {
	const js = "javascript:alert(1)"
	cases := []struct {
		name    string
		builder func(Attrs) render.HTML
		apply   func(*AttrList)
	}{
		{"main", func(x Attrs) render.HTML { return Main(MainConfig{ExtraAttrs: x}) }, ApplyMainAttrs},
		{"nav", func(x Attrs) render.HTML { return Nav(NavConfig{Label: "L", ExtraAttrs: x}) },
			func(a *AttrList) { ApplyLandmarkAttrs(a, RoleNavigation, "L", "") }},
		{"nav", func(x Attrs) render.HTML { return Nav(NavConfig{LabelledBy: "h", ExtraAttrs: x}) },
			func(a *AttrList) { ApplyLandmarkAttrs(a, RoleNavigation, "", "h") }},
		{"button", func(x Attrs) render.HTML { return Button(ButtonConfig{Label: "L", ExtraAttrs: x}) },
			func(a *AttrList) { ApplyButtonAttrs(a, "", "L", "") }},
		{"button", func(x Attrs) render.HTML {
			return Button(ButtonConfig{Label: "L", AriaLabel: "A", Type: "submit", ExtraAttrs: x})
		}, func(a *AttrList) { ApplyButtonAttrs(a, "submit", "L", "A") }},
		{"img", func(x Attrs) render.HTML { return Image(ImageConfig{Src: "/a.png", ExtraAttrs: x}) },
			func(a *AttrList) { ApplyImageAttrs(a, "/a.png", "") }},
		{"img", func(x Attrs) render.HTML { return Image(ImageConfig{Src: js, Alt: "A", ExtraAttrs: x}) },
			func(a *AttrList) { ApplyImageAttrs(a, js, "A") }},
		{"th", func(x Attrs) render.HTML { return TH(THConfig{ExtraAttrs: x}) }, func(a *AttrList) { ApplyTHAttrs(a, "") }},
		{"th", func(x Attrs) render.HTML { return TH(THConfig{Scope: "ROW", ExtraAttrs: x}) }, func(a *AttrList) { ApplyTHAttrs(a, "ROW") }},
		{"td", func(x Attrs) render.HTML { return TD(TDConfig{ExtraAttrs: x}) }, ApplyTDAttrs},
		{"ul", func(x Attrs) render.HTML { return UnorderedList(ListConfig{ExtraAttrs: x}) }, ApplyListAttrs},
		{"table", func(x Attrs) render.HTML { return Table(TableConfig{ExtraAttrs: x}) }, ApplyTableAttrs},
		{"tbody", func(x Attrs) render.HTML { return Tbody(TableSectionConfig{ExtraAttrs: x}) }, ApplyTableSectionAttrs},
		{"tr", func(x Attrs) render.HTML { return TableRow(TableRowConfig{ExtraAttrs: x}) }, ApplyTableRowAttrs},
		{"a", func(x Attrs) render.HTML { return Link(LinkConfig{Href: "/x", Text: "T", ExtraAttrs: x}) },
			func(a *AttrList) { ApplyLinkAttrs(a, "/x") }},
		{"a", func(x Attrs) render.HTML { return Link(LinkConfig{Href: js, Text: "T", ExtraAttrs: x}) },
			func(a *AttrList) { ApplyLinkAttrs(a, js) }},
		{"form", func(x Attrs) render.HTML { return Form(FormConfig{Method: "post", Action: "/x", ExtraAttrs: x}) },
			func(a *AttrList) { ApplyFormAttrs(a, "post", "/x") }},
		{"form", func(x Attrs) render.HTML { return Form(FormConfig{Method: "post", ExtraAttrs: x}) },
			func(a *AttrList) { ApplyFormAttrs(a, "post", "") }},
	}
	extras := []Attrs{
		nil,
		{"class": "c", "data-x": `"<&`},
		{"id": "i", "tabindex": "0", "role": "x", "type": "x", "scope": "x", "alt": "x", "src": "/y", "href": "/y", "method": "x", "action": "/y", "aria-label": "x"},
		{"ID": "i", "TabIndex": "0", "ROLE": "x", "TYPE": "x", "Scope": "x", "ALT": "x", "Src": "/y", "HREF": "/y", "Method": "x", "ACTION": "/y", "Aria-Label": "x"},
		{"role": " ", "Role": "x", "href": js, "Href": js},
	}
	var list AttrList
	for _, tc := range cases {
		for _, extra := range extras {
			list.Reset()
			for k, v := range extra {
				list.Append(k, v)
			}
			tc.apply(&list)
			if got, want := openTag(tc.name, &list), string(tc.builder(extra)); !strings.HasPrefix(want, got) {
				t.Errorf("%s with %v:\n list    %s\n builder %s", tc.name, extra, got, want)
			}
		}
	}
}

func TestAttrListLookups(t *testing.T) {
	var list AttrList
	list.Reset()
	if got := openTag("p", &list); got != "<p>" {
		t.Errorf("empty list wrote %q", got)
	}
	list.SetExact("Id", "a")
	list.SetExact("Id", "b")
	if got := openTag("p", &list); got != `<p Id="b">` {
		t.Errorf("SetExact wrote %q", got)
	}
	if list.HasExact("id") || !list.HasExact("Id") || !list.HasFold("ID") || list.HasFold("x") {
		t.Error("HasExact is case-sensitive and HasFold is not")
	}
	if list.GetExact("Id") != "b" || list.GetExact("id") != "" {
		t.Error("GetExact matched another spelling")
	}
}

func openTag(tag string, list *AttrList) string {
	var b render.Buf
	b.WriteString("<" + tag)
	list.WriteTo(&b)
	b.WriteString(">")
	return string(b.Bytes())
}
