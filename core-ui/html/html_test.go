package html

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

// ============================================================================
// Helper: assert that HTML contains a substring.
// ============================================================================
func assertContains(t *testing.T, got render.HTML, substr string) {
	t.Helper()
	if !strings.Contains(string(got), substr) {
		t.Errorf("expected HTML to contain %q, got %q", substr, got)
	}
}

func assertNotContains(t *testing.T, got render.HTML, substr string) {
	t.Helper()
	if strings.Contains(string(got), substr) {
		t.Errorf("expected HTML NOT to contain %q, got %q", substr, got)
	}
}

// ============================================================================
// attrs.go: Helper functions
// ============================================================================

func TestMergeAttrs(t *testing.T) {
	tests := []struct {
		name   string
		inputs []Attrs
		want   Attrs
	}{
		{"nil input", nil, nil},
		{"single map", []Attrs{{"a": "1"}}, Attrs{"a": "1"}},
		{"merge two", []Attrs{{"a": "1"}, {"b": "2"}}, Attrs{"a": "1", "b": "2"}},
		{"overwrite", []Attrs{{"a": "1"}, {"a": "2"}}, Attrs{"a": "2"}},
		{"nil in list", []Attrs{nil, {"a": "1"}}, Attrs{"a": "1"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := MergeAttrs(tt.inputs...)
			if tt.want == nil && got != nil {
				t.Fatalf("expected nil, got %v", got)
			}
			if tt.want != nil {
				for k, v := range tt.want {
					if got[k] != v {
						t.Errorf("MergeAttrs()[%q] = %q, want %q", k, got[k], v)
					}
				}
			}
		})
	}
}

func TestClasses(t *testing.T) {
	tests := []struct {
		name  string
		input map[string]bool
		want  string
	}{
		{"empty", map[string]bool{}, ""},
		{"all false", map[string]bool{"a": false, "b": false}, ""},
		{"single true", map[string]bool{"active": true}, "active"},
	}
	for _, tt := range tests {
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
	if got == nil {
		t.Fatal("expected non-nil result")
	}
	cls := got["class"]
	if !strings.Contains(cls, "active") || !strings.Contains(cls, "big") {
		t.Errorf("expected class to contain 'active' and 'big', got %q", cls)
	}
	if strings.Contains(cls, "skip") {
		t.Errorf("expected class NOT to contain 'skip', got %q", cls)
	}
}

func TestDataAttrs(t *testing.T) {
	got := DataAttrs(map[string]string{"id": "123", "role": "admin"})
	if got["data-id"] != "123" {
		t.Errorf("data-id = %q, want %q", got["data-id"], "123")
	}
	if got["data-role"] != "admin" {
		t.Errorf("data-role = %q, want %q", got["data-role"], "admin")
	}

	got2 := DataAttrs(nil)
	if got2 != nil {
		t.Errorf("expected nil for nil input, got %v", got2)
	}
}

func TestID(t *testing.T) {
	got := ID("my-element")
	if got["id"] != "my-element" {
		t.Errorf("ID() = %v, want id=my-element", got)
	}
}

func TestAria(t *testing.T) {
	got := Aria("label", "Close dialog")
	if got["aria-label"] != "Close dialog" {
		t.Errorf("Aria() = %v, want aria-label=Close dialog", got)
	}
}

// ============================================================================
// text.go: Text elements
// ============================================================================

func TestHeading(t *testing.T) {
	t.Run("h1 through h6", func(t *testing.T) {
		for level := 1; level <= 6; level++ {
			h := Heading(HeadingConfig{Level: level}, render.Text("Title"))
			tag := string(h)[1:3]
			expected := []byte{'h', byte('0' + level)}
			if tag != string(expected) {
				t.Errorf("Heading(%d) produced tag %q, want <h%d>", level, tag, level)
			}
			assertContains(t, h, "Title")
			assertContains(t, h, "</h")
		}
	})

	t.Run("auto-generates id", func(t *testing.T) {
		h := Heading(HeadingConfig{Level: 2}, render.Text("Hello World"))
		if !strings.Contains(string(h), `id="heading-hello-world"`) {
			t.Errorf("expected auto-generated id, got %q", h)
		}
	})

	t.Run("slug strips HTML entities from escaped text", func(t *testing.T) {
		// render.Text escapes apostrophe to &#39;, slug must unescape
		// before slugifying so we get "hi-im-donald" not "hi-i-39-m-donald".
		h := Heading(HeadingConfig{Level: 2}, render.Text("Hi, I'm Donald"))
		if strings.Contains(string(h), "-39-") {
			t.Errorf("slug should not contain -39- from HTML entity escaping, got %q", h)
		}
		if !strings.Contains(string(h), `id="heading-hi-i-m-donald"`) {
			t.Errorf("expected id heading-hi-i-m-donald, got %q", h)
		}
	})

	t.Run("slug handles ampersands and quotes", func(t *testing.T) {
		h := Heading(HeadingConfig{Level: 2}, render.Text("Tom & Jerry \"the best\""))
		if !strings.Contains(string(h), `id="heading-tom-jerry-the-best"`) {
			t.Errorf("expected id heading-tom-jerry-the-best, got %q", h)
		}
	})

	t.Run("preserves explicit id", func(t *testing.T) {
		h := Heading(HeadingConfig{Level: 1, ID: "custom-id"}, render.Text("Title"))
		assertContains(t, h, `id="custom-id"`)
		assertNotContains(t, h, `id="heading-`)
	})

	t.Run("panics on invalid level", func(t *testing.T) {
		defer func() {
			r := recover()
			if r == nil {
				t.Error("expected panic for Heading with Level=0")
			}
		}()
		Heading(HeadingConfig{Level: 0}, render.Text("Low"))
	})

	t.Run("panics on level > 6", func(t *testing.T) {
		defer func() {
			r := recover()
			if r == nil {
				t.Error("expected panic for Heading with Level=10")
			}
		}()
		Heading(HeadingConfig{Level: 10}, render.Text("High"))
	})

	t.Run("nil children", func(t *testing.T) {
		h := Heading(HeadingConfig{Level: 3})
		assertContains(t, h, "<h3")
		assertContains(t, h, "</h3>")
	})
}

func TestParagraph(t *testing.T) {
	p := Paragraph(TextConfig{}, render.Text("Hello"))
	assertContains(t, p, "<p>")
	assertContains(t, p, "Hello")
	assertContains(t, p, "</p>")

	p2 := Paragraph(TextConfig{Class: "lead"}, render.Text("Intro"))
	assertContains(t, p2, `class="lead"`)
}

func TestSpan(t *testing.T) {
	s := Span(TextConfig{}, render.Text("inline"))
	assertContains(t, s, "<span>")
	assertContains(t, s, "inline")
}

func TestStrong(t *testing.T) {
	s := Strong(TextConfig{}, render.Text("bold"))
	assertContains(t, s, "<strong>")
	assertContains(t, s, "bold")
}

func TestEm(t *testing.T) {
	e := Em(TextConfig{}, render.Text("italic"))
	assertContains(t, e, "<em>")
	assertContains(t, e, "italic")
}

func TestCode(t *testing.T) {
	c := Code(TextConfig{}, render.Text("x := 1"))
	assertContains(t, c, "<code>")
	assertContains(t, c, "x := 1")
}

func TestPre(t *testing.T) {
	p := Pre(TextConfig{}, render.Text("  indented  "))
	assertContains(t, p, "<pre>")
	assertContains(t, p, "  indented  ")
}

func TestKbd(t *testing.T) {
	k := Kbd(TextConfig{}, render.Text("Esc"))
	assertContains(t, k, "<kbd>")
	assertContains(t, k, "Esc")
}

func TestKbdWithClass(t *testing.T) {
	k := Kbd(TextConfig{Class: "ui-shortcut-key"}, render.Text("⌘"))
	assertContains(t, k, `class="ui-shortcut-key"`)
	assertContains(t, k, "⌘")
}

func TestBlockquote(t *testing.T) {
	b := Blockquote(TextConfig{ExtraAttrs: Attrs{"cite": "https://example.com"}}, render.Text("Quote"))
	assertContains(t, b, "<blockquote")
	assertContains(t, b, "Quote")
	assertContains(t, b, `cite="https://example.com"`)
}

func TestCite(t *testing.T) {
	c := Cite(TextConfig{}, render.Text("Work Title"))
	assertContains(t, c, "<cite>")
	assertContains(t, c, "Work Title")
}

func TestSmall(t *testing.T) {
	s := Small(TextConfig{}, render.Text("fine print"))
	assertContains(t, s, "<small>")
}

func TestMark(t *testing.T) {
	m := Mark(TextConfig{}, render.Text("highlighted"))
	assertContains(t, m, "<mark>")
}

func TestAbbr(t *testing.T) {
	a := Abbr(AbbrConfig{Title: "HyperText Markup Language"}, render.Text("HTML"))
	assertContains(t, a, "<abbr")
	assertContains(t, a, `title="HyperText Markup Language"`)
	assertContains(t, a, "HTML")
}

func TestTime(t *testing.T) {
	tm := Time(TimeConfig{Datetime: "2024-01-15"}, render.Text("Jan 15"))
	assertContains(t, tm, "<time")
	assertContains(t, tm, `datetime="2024-01-15"`)
	assertContains(t, tm, "Jan 15")
}

// ============================================================================
// structure.go: Structural elements
// ============================================================================

func TestDiv(t *testing.T) {
	d := Div(DivConfig{}, render.Text("content"))
	assertContains(t, d, "<div>")
	assertContains(t, d, "content")
}

func TestTemplate(t *testing.T) {
	tpl := Template(TemplateConfig{ID: "row-tpl"}, render.Text("row"))
	assertContains(t, tpl, `<template id="row-tpl">`)
	assertContains(t, tpl, "row")
	assertContains(t, tpl, "</template>")
}

func TestArticle(t *testing.T) {
	a := Article(ArticleConfig{}, render.Text("post"))
	assertContains(t, a, "<article>")
}

func TestSection(t *testing.T) {
	t.Run("requires Label or LabelledBy", func(t *testing.T) {
		defer func() {
			r := recover()
			if r == nil {
				t.Error("expected panic for Section without Label/LabelledBy")
			}
		}()
		Section(SectionConfig{})
	})

	t.Run("with Label adds role=region", func(t *testing.T) {
		s := Section(SectionConfig{Label: "Features"}, render.Text("content"))
		assertContains(t, s, "<section")
		assertContains(t, s, `role="region"`)
		assertContains(t, s, `aria-label="Features"`)
	})

	t.Run("with LabelledBy adds role=region", func(t *testing.T) {
		s := Section(SectionConfig{LabelledBy: "heading-1"}, render.Text("content"))
		assertContains(t, s, `role="region"`)
		assertContains(t, s, `aria-labelledby="heading-1"`)
	})
}

func TestMain(t *testing.T) {
	m := Main(MainConfig{}, render.Text("main content"))
	assertContains(t, m, "<main")
	assertContains(t, m, `role="main"`)
	assertContains(t, m, `id="main-content"`)

	t.Run("preserves explicit id", func(t *testing.T) {
		m := Main(MainConfig{ID: "content"})
		assertContains(t, m, `id="content"`)
	})
}

func TestHeader(t *testing.T) {
	// Default: bare <header>, no role (multiple <header>s per page is
	// valid; only one should carry the banner role).
	h := Header(HeaderConfig{}, render.Text("header"))
	assertContains(t, h, "<header")
	if strings.Contains(string(h), `role="banner"`) {
		t.Errorf("Header should NOT default to role=banner; got: %s", h)
	}
}

func TestHeaderBanner(t *testing.T) {
	// Banner=true opts in to the landmark role (the page-wide banner).
	h := Header(HeaderConfig{Banner: true}, render.Text("header"))
	assertContains(t, h, "<header")
	assertContains(t, h, `role="banner"`)
}

func TestFooter(t *testing.T) {
	// Default: bare <footer>, no role.
	f := Footer(FooterConfig{}, render.Text("footer"))
	assertContains(t, f, "<footer")
	if strings.Contains(string(f), `role="contentinfo"`) {
		t.Errorf("Footer should NOT default to role=contentinfo; got: %s", f)
	}
}

func TestFooterContentInfo(t *testing.T) {
	f := Footer(FooterConfig{ContentInfo: true}, render.Text("footer"))
	assertContains(t, f, "<footer")
	assertContains(t, f, `role="contentinfo"`)
}

func TestNav(t *testing.T) {
	n := Nav(NavConfig{Label: "Main nav"}, render.Text("links"))
	assertContains(t, n, "<nav")
	assertContains(t, n, `role="navigation"`)
	assertContains(t, n, `aria-label="Main nav"`)
}

func TestAside(t *testing.T) {
	a := Aside(AsideConfig{Label: "Sidebar"}, render.Text("sidebar"))
	assertContains(t, a, "<aside")
	assertContains(t, a, `role="complementary"`)
}

func TestFigure(t *testing.T) {
	f := Figure(FigureConfig{}, render.Text("fig content"))
	assertContains(t, f, "<figure>")
}

func TestFigCaption(t *testing.T) {
	f := FigCaption(FigCaptionConfig{}, render.Text("caption"))
	assertContains(t, f, "<figcaption>")
}

func TestDetails(t *testing.T) {
	d := Details(DetailsConfig{}, render.Text("disclosed content"))
	assertContains(t, d, "<details>")
}

func TestSummary(t *testing.T) {
	s := Summary(SummaryConfig{}, render.Text("click to expand"))
	assertContains(t, s, "<summary>")
}

// ============================================================================
// interactive.go: Interactive elements
// ============================================================================

func TestButton(t *testing.T) {
	t.Run("with label", func(t *testing.T) {
		b := Button(ButtonConfig{Label: "Submit"})
		assertContains(t, b, "<button")
		assertContains(t, b, `type="button"`)
		assertContains(t, b, `aria-label="Submit"`)
		assertContains(t, b, "Submit")
	})

	t.Run("empty label no aria-label panics", func(t *testing.T) {
		// Contract: a button with no visible text and no accessible
		// name is always a bug, icon-only buttons must supply an
		// aria-label via ExtraAttrs.
		defer func() {
			if recover() == nil {
				t.Fatal("Button with empty Label and no aria-label must panic")
			}
		}()
		Button(ButtonConfig{Label: "", Class: "icon-btn"})
	})

	t.Run("respects explicit type", func(t *testing.T) {
		b := Button(ButtonConfig{Label: "Go", Type: "submit"})
		assertContains(t, b, `type="submit"`)
	})

	t.Run("AriaLabel alone satisfies the icon-only accessible-name guard", func(t *testing.T) {
		// An icon-only button with no Label but an AriaLabel has an
		// accessible name and must not panic.
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("AriaLabel should satisfy the accessible-name guard, got panic: %v", r)
			}
		}()
		b := string(Button(ButtonConfig{AriaLabel: "Close", Class: "icon-btn"}))
		assertContains(t, render.HTML(b), `aria-label="Close"`)
	})

	t.Run("AriaLabel overrides the Label-derived accessible name", func(t *testing.T) {
		b := string(Button(ButtonConfig{Label: "Revoke", AriaLabel: "Revoke admin from Alice"}))
		assertContains(t, render.HTML(b), `aria-label="Revoke admin from Alice"`)
		if strings.Contains(b, `aria-label="Revoke"`) {
			t.Errorf("Label-derived aria-label should have been overridden:\n%s", b)
		}
		assertContains(t, render.HTML(b), ">Revoke</button>") // visible text stays Label
	})
}

func TestLink(t *testing.T) {
	a := Link(LinkConfig{Href: "/about", Text: "About Us"})
	assertContains(t, a, "<a")
	assertContains(t, a, `href="/about"`)
	assertContains(t, a, "About Us")
}

func TestForm(t *testing.T) {
	f := Form(FormConfig{Method: "POST", Action: "/submit"}, render.Text("form content"))
	assertContains(t, f, "<form")
	assertContains(t, f, `method="POST"`)
	assertContains(t, f, `action="/submit"`)
}

func TestFormEmptyAction(t *testing.T) {
	f := Form(FormConfig{Method: "GET"})
	assertContains(t, f, `method="GET"`)
	assertNotContains(t, f, "action=")
}

func TestInput(t *testing.T) {
	inp := Input(InputConfig{Type: "text", Name: "email", ID: "email-field"})
	assertContains(t, inp, "<input")
	assertContains(t, inp, `type="text"`)
	assertContains(t, inp, `name="email"`)
	assertContains(t, inp, `id="email-field"`)
	assertNotContains(t, inp, "</input>")
}

func TestInputValueAndPlaceholder(t *testing.T) {
	inp := Input(InputConfig{
		Type:        "text",
		Name:        "q",
		Value:       "hello",
		Placeholder: "search…",
	})
	assertContains(t, inp, `value="hello"`)
	assertContains(t, inp, `placeholder="search…"`)
}

func TestInputOmitsEmptyValue(t *testing.T) {
	inp := Input(InputConfig{Type: "text", Name: "q"})
	assertNotContains(t, inp, "value=")
	assertNotContains(t, inp, "placeholder=")
}

// When both InputConfig.Value (typed) and Attrs["value"] (escape hatch)
// are set, the typed field wins. Attrs is the escape hatch for things
// the typed surface doesn't cover; the typed surface is canonical.
func TestInputConfig_TypedFieldOverridesAttrs(t *testing.T) {
	inp := Input(InputConfig{
		Type:       "text",
		Name:       "q",
		Value:      "typed-wins",
		ExtraAttrs: Attrs{"value": "attrs-loses"},
	})
	assertContains(t, inp, `value="typed-wins"`)
	assertNotContains(t, inp, `value="attrs-loses"`)
}

func TestLabel(t *testing.T) {
	l := Label(LabelConfig{For: "email-field", Text: "Email Address"})
	assertContains(t, l, "<label")
	assertContains(t, l, `for="email-field"`)
	assertContains(t, l, "Email Address")
}

func TestSelect(t *testing.T) {
	opts := []SelectOption{
		{Value: "us", Text: "United States", Selected: false},
		{Value: "ca", Text: "Canada", Selected: true},
	}
	s := Select(SelectConfig{Name: "country", Options: opts})
	assertContains(t, s, "<select")
	assertContains(t, s, `name="country"`)
	assertContains(t, s, `value="us"`)
	assertContains(t, s, "United States")
	assertContains(t, s, `value="ca"`)
	assertContains(t, s, "Canada")
	assertContains(t, s, `selected="selected"`)
}

func TestOption(t *testing.T) {
	o := Option("val", "Label", true)
	assertContains(t, o, "<option")
	assertContains(t, o, `value="val"`)
	assertContains(t, o, `selected="selected"`)
	assertContains(t, o, "Label")

	o2 := Option("val2", "Label2", false)
	assertNotContains(t, o2, "selected")
}

func TestTextArea(t *testing.T) {
	ta := TextArea(TextAreaConfig{Name: "description", Rows: 5})
	assertContains(t, ta, "<textarea")
	assertContains(t, ta, `name="description"`)
	assertContains(t, ta, `rows="5"`)
	assertContains(t, ta, "</textarea>")
}

func TestTextAreaContent(t *testing.T) {
	ta := TextArea(TextAreaConfig{Name: "bio", Content: "Hello <world>"})
	assertContains(t, ta, "<textarea")
	assertContains(t, ta, "Hello &lt;world&gt;")
	assertNotContains(t, ta, "<world>")
}

func TestTextAreaPlaceholder(t *testing.T) {
	ta := TextArea(TextAreaConfig{Name: "bio", Placeholder: "tell us…"})
	assertContains(t, ta, `placeholder="tell us…"`)
}

func TestTextAreaCols(t *testing.T) {
	ta := TextArea(TextAreaConfig{Name: "bio", Cols: 80})
	assertContains(t, ta, `cols="80"`)
}

// TextArea content lives as a child text node, while Attrs sets element
// attributes. The two can coexist without conflict, this test pins that
// behaviour so a regression that accidentally turns Content into an attr
// (or has Attrs override the child text) gets caught.
func TestTextAreaContentAndAttrsCoexist(t *testing.T) {
	ta := TextArea(TextAreaConfig{
		Name:       "bio",
		Content:    "hello",
		ExtraAttrs: Attrs{"data-extra": "x", "aria-label": "Bio"},
	})
	assertContains(t, ta, ">hello</textarea>")
	assertContains(t, ta, `data-extra="x"`)
	assertContains(t, ta, `aria-label="Bio"`)
}

func TestFieldSet(t *testing.T) {
	fs := FieldSet(FieldSetConfig{Legend: "Personal Info"}, render.Text("fields here"))
	assertContains(t, fs, "<fieldset")
	assertContains(t, fs, "<legend>")
	assertContains(t, fs, "Personal Info")
	assertContains(t, fs, "fields here")
}

func TestLegend(t *testing.T) {
	l := Legend(TextConfig{}, render.Text("Group Label"))
	assertContains(t, l, "<legend>")
	assertContains(t, l, "Group Label")
}

// ============================================================================
// lists.go: List elements
// ============================================================================

func TestOrderedList(t *testing.T) {
	ol := OrderedList(ListConfig{}, render.Text("item"))
	assertContains(t, ol, "<ol")
	assertContains(t, ol, `role="list"`)
}

func TestUnorderedList(t *testing.T) {
	ul := UnorderedList(ListConfig{}, render.Text("item"))
	assertContains(t, ul, "<ul")
	assertContains(t, ul, `role="list"`)
}

func TestListItem(t *testing.T) {
	li := ListItem(ListItemConfig{}, render.Text("first"))
	assertContains(t, li, "<li")
	if strings.Contains(string(li), "role=") {
		t.Errorf("ListItem writes a redundant role: %s", li)
	}
}

func TestDescriptionList(t *testing.T) {
	dl := DescriptionList(TextConfig{}, render.Text("content"))
	assertContains(t, dl, "<dl>")
}

func TestDescriptionTerm(t *testing.T) {
	dt := DescriptionTerm(TextConfig{}, render.Text("Term"))
	assertContains(t, dt, "<dt>")
}

func TestDescriptionDetail(t *testing.T) {
	dd := DescriptionDetail(TextConfig{}, render.Text("Definition"))
	assertContains(t, dd, "<dd>")
}

// ============================================================================
// table.go: Table elements
// ============================================================================

func TestTable(t *testing.T) {
	tbl := Table(TableConfig{}, render.Text("table content"))
	assertContains(t, tbl, "<table")
	assertContains(t, tbl, `role="table"`)
}

func TestCaption(t *testing.T) {
	c := Caption(CaptionConfig{}, render.Text("Q1 Sales"))
	assertContains(t, c, "<caption>")
	assertContains(t, c, "Q1 Sales")
}

func TestThead(t *testing.T) {
	th := Thead(TableSectionConfig{}, render.Text("head"))
	assertContains(t, th, "<thead")
	assertContains(t, th, `role="rowgroup"`)
}

func TestTbody(t *testing.T) {
	tb := Tbody(TableSectionConfig{}, render.Text("body"))
	assertContains(t, tb, "<tbody")
	assertContains(t, tb, `role="rowgroup"`)
}

func TestTfoot(t *testing.T) {
	tf := Tfoot(TableSectionConfig{}, render.Text("foot"))
	assertContains(t, tf, "<tfoot")
	assertContains(t, tf, `role="rowgroup"`)
}

func TestTableRow(t *testing.T) {
	tr := TableRow(TableRowConfig{}, render.Text("row"))
	assertContains(t, tr, "<tr")
	assertContains(t, tr, `role="row"`)
}

func TestTH(t *testing.T) {
	t.Run("default scope=col", func(t *testing.T) {
		th := TH(THConfig{}, render.Text("Name"))
		assertContains(t, th, "<th")
		assertContains(t, th, `scope="col"`)
		assertContains(t, th, `role="columnheader"`)
	})

	t.Run("scope=row", func(t *testing.T) {
		th := TH(THConfig{Scope: "row"}, render.Text("Total"))
		assertContains(t, th, `scope="row"`)
		assertContains(t, th, `role="rowheader"`)
	})

	// A row-group header heads rows; the scope keyword is ASCII
	// case-insensitive, as HTML reads it.
	for _, c := range []struct{ scope, scopeOut, role string }{
		{"rowgroup", "rowgroup", "rowheader"},
		{"RowGroup", "rowgroup", "rowheader"},
		{"ROW", "row", "rowheader"},
		{"colgroup", "colgroup", "columnheader"},
		{"COLGROUP", "colgroup", "columnheader"},
	} {
		th := TH(THConfig{Scope: c.scope}, render.Text("Q1"))
		assertContains(t, th, `scope="`+c.scopeOut+`"`)
		assertContains(t, th, `role="`+c.role+`"`)
	}
}

func TestTD(t *testing.T) {
	td := TD(TDConfig{}, render.Text("data"))
	assertContains(t, td, "<td")
	assertContains(t, td, `role="cell"`)
}

// ============================================================================
// media.go: Media and void elements
// ============================================================================

func TestImage(t *testing.T) {
	t.Run("with alt text", func(t *testing.T) {
		img := Image(ImageConfig{Src: "/photo.jpg", Alt: "A sunset"})
		assertContains(t, img, "<img")
		assertContains(t, img, `src="/photo.jpg"`)
		assertContains(t, img, `alt="A sunset"`)
		assertNotContains(t, img, "role=")
		assertNotContains(t, img, "</img>")
	})

	t.Run("decorative (empty alt)", func(t *testing.T) {
		img := Image(ImageConfig{Src: "/decor.png", Alt: ""})
		assertContains(t, img, `alt=""`)
		assertContains(t, img, `role="presentation"`)
	})

	t.Run("requires Src", func(t *testing.T) {
		defer func() {
			r := recover()
			if r == nil {
				t.Error("expected panic for Image without Src")
			}
		}()
		Image(ImageConfig{Alt: "no src"})
	})
}

func TestIFrame(t *testing.T) {
	t.Run("sandboxed by default", func(t *testing.T) {
		f := IFrame(IFrameConfig{Src: "/preview", Title: "Preview"})
		assertContains(t, f, "<iframe")
		assertContains(t, f, `src="/preview"`)
		assertContains(t, f, `title="Preview"`)
		assertContains(t, f, `sandbox=""`)
		assertContains(t, f, "</iframe>")
	})

	t.Run("sandbox tokens", func(t *testing.T) {
		f := IFrame(IFrameConfig{Src: "/p", Title: "P", Sandbox: "allow-popups"})
		assertContains(t, f, `sandbox="allow-popups"`)
	})

	t.Run("unsandboxed opt-out", func(t *testing.T) {
		f := IFrame(IFrameConfig{Src: "/p", Title: "P", Unsandboxed: true})
		assertNotContains(t, f, "sandbox")
	})

	t.Run("extra attrs cannot lift sandbox", func(t *testing.T) {
		f := IFrame(IFrameConfig{Src: "/p", Title: "P", ExtraAttrs: Attrs{
			"SANDBOX": "allow-scripts allow-same-origin",
			"Src":     "https://evil.example/",
			"srcdoc":  "<script>alert(1)</script>",
			"Title":   "x",
			"loading": "lazy",
		}})
		assertNotContains(t, f, "allow-scripts")
		assertNotContains(t, f, "evil.example")
		assertNotContains(t, f, "srcdoc")
		assertContains(t, f, `loading="lazy"`)
	})

	t.Run("refused scheme omits src", func(t *testing.T) {
		f := IFrame(IFrameConfig{Src: "javascript:alert(1)", Title: "P"})
		assertNotContains(t, f, "src=")
	})

	for name, cfg := range map[string]IFrameConfig{
		"requires Src":   {Title: "P"},
		"requires Title": {Src: "/p"},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Errorf("expected panic for %+v", cfg)
				}
			}()
			IFrame(cfg)
		})
	}
}

func TestAudio(t *testing.T) {
	a := Audio(AudioConfig{ExtraAttrs: Attrs{"controls": "controls"}}, render.Text("fallback"))
	assertContains(t, a, "<audio")
	assertContains(t, a, `controls="controls"`)
	assertContains(t, a, "fallback")
}

func TestVideo(t *testing.T) {
	v := Video(VideoConfig{ExtraAttrs: Attrs{"controls": "controls"}}, render.Text("fallback"))
	assertContains(t, v, "<video")
	assertContains(t, v, `controls="controls"`)
}

func TestSource(t *testing.T) {
	s := Source(SourceConfig{Src: "movie.mp4", Type: "video/mp4"})
	assertContains(t, s, "<source")
	assertContains(t, s, `src="movie.mp4"`)
	assertContains(t, s, `type="video/mp4"`)
	assertNotContains(t, s, "</source>")
}

func TestHR(t *testing.T) {
	h := HR(TextConfig{})
	assertContains(t, h, "<hr>")
	assertNotContains(t, h, "</hr>")
}

func TestBR(t *testing.T) {
	b := BR()
	assertContains(t, b, "<br>")
	assertNotContains(t, b, "</br>")
}

func TestMeta(t *testing.T) {
	m := Meta("description", "A great site")
	assertContains(t, m, "<meta")
	assertContains(t, m, `name="description"`)
	assertContains(t, m, `content="A great site"`)
}

func TestStyleSheet(t *testing.T) {
	s := StyleSheet("/css/app.css")
	assertContains(t, s, "<link")
	assertContains(t, s, `rel="stylesheet"`)
	assertContains(t, s, `href="/css/app.css"`)
}

func TestScript(t *testing.T) {
	s := Script("/js/app.js")
	assertContains(t, s, "<script")
	assertContains(t, s, `src="/js/app.js"`)
	assertContains(t, s, "</script>")
}

// ============================================================================
// Auto-escaping tests
// ============================================================================

func TestAutoEscaping(t *testing.T) {
	malicious := "<script>alert('xss')</script>"

	t.Run("Paragraph escapes content", func(t *testing.T) {
		p := Paragraph(TextConfig{}, render.Text(malicious))
		assertNotContains(t, p, "<script>")
		assertContains(t, p, "&lt;script&gt;")
	})

	t.Run("Span escapes content", func(t *testing.T) {
		s := Span(TextConfig{}, render.Text(malicious))
		assertNotContains(t, s, "<script>")
	})

	t.Run("Link escapes text", func(t *testing.T) {
		a := Link(LinkConfig{Href: "/page", Text: malicious})
		assertNotContains(t, a, "<script>")
	})

	t.Run("Label escapes text", func(t *testing.T) {
		l := Label(LabelConfig{For: "field", Text: malicious})
		assertNotContains(t, l, "<script>")
	})
}

// ============================================================================
// Nil / zero-value config edge cases
// ============================================================================

func TestZeroConfigNoPanic(t *testing.T) {
	// Ensure zero-value configs don't panic and produce clean HTML.
	elements := []struct {
		name string
		html render.HTML
	}{
		{"Div", Div(DivConfig{})},
		{"Template", Template(TemplateConfig{})},
		{"Article", Article(ArticleConfig{})},
		{"Paragraph", Paragraph(TextConfig{})},
		{"Span", Span(TextConfig{})},
		{"Strong", Strong(TextConfig{})},
		{"Em", Em(TextConfig{})},
		{"Code", Code(TextConfig{})},
		{"Pre", Pre(TextConfig{})},
		{"Blockquote", Blockquote(TextConfig{})},
		{"Cite", Cite(TextConfig{})},
		{"Small", Small(TextConfig{})},
		{"Mark", Mark(TextConfig{})},
		{"Figure", Figure(FigureConfig{})},
		{"FigCaption", FigCaption(FigCaptionConfig{})},
		{"Details", Details(DetailsConfig{})},
		{"Summary", Summary(SummaryConfig{})},
		{"Legend", Legend(TextConfig{})},
		{"Caption", Caption(CaptionConfig{})},
		{"DescriptionList", DescriptionList(TextConfig{})},
		{"DescriptionTerm", DescriptionTerm(TextConfig{})},
		{"DescriptionDetail", DescriptionDetail(TextConfig{})},
	}

	for _, el := range elements {
		t.Run(el.name, func(t *testing.T) {
			if el.html == "" {
				t.Errorf("%s with zero config produced empty HTML", el.name)
			}
		})
	}
}

// ============================================================================
// Integration: full table build
// ============================================================================

func TestFullTable(t *testing.T) {
	tbl := Table(TableConfig{Class: "data-table"},
		Caption(CaptionConfig{}, render.Text("Sales Report")),
		Thead(TableSectionConfig{},
			TableRow(TableRowConfig{},
				TH(THConfig{}, render.Text("Product")),
				TH(THConfig{}, render.Text("Revenue")),
			),
		),
		Tbody(TableSectionConfig{},
			TableRow(TableRowConfig{},
				TD(TDConfig{}, render.Text("Widget A")),
				TD(TDConfig{}, render.Text("$1,200")),
			),
		),
	)

	assertContains(t, tbl, `<table`)
	assertContains(t, tbl, `<caption>Sales Report</caption>`)
	assertContains(t, tbl, "<thead")
	assertContains(t, tbl, "<tbody")
	assertContains(t, tbl, "<th")
	assertContains(t, tbl, "<td")
	assertContains(t, tbl, "</table>")
}

// ============================================================================
// Integration: full form build
// ============================================================================

func TestFullForm(t *testing.T) {
	f := Form(FormConfig{Method: "POST", Action: "/register", Class: "form"},
		FieldSet(FieldSetConfig{Legend: "Account"},
			Label(LabelConfig{For: "email", Text: "Email"}),
			Input(InputConfig{Type: "email", Name: "email", ID: "email", ExtraAttrs: Attrs{"required": "required"}}),
		),
	)

	assertContains(t, f, `method="POST"`)
	assertContains(t, f, `action="/register"`)
	assertContains(t, f, "<fieldset")
	assertContains(t, f, "<legend>Account</legend>")
	assertContains(t, f, `<label for="email">Email</label>`)
	assertContains(t, f, `<input`)
}

// ============================================================================
// Group and ButtonGroup
// ============================================================================

func TestGroup(t *testing.T) {
	html := Group(GroupConfig{Role: RoleStatus, AriaLabel: "3 items"}, render.Text("3 items"))
	s := string(html)
	if !strings.Contains(s, `role="status"`) {
		t.Errorf("expected role=status, got %s", s)
	}
	if !strings.Contains(s, "3 items") {
		t.Errorf("expected content, got %s", s)
	}
}

func TestButtonGroup(t *testing.T) {
	html := ButtonGroup(ButtonGroupConfig{},
		Button(ButtonConfig{Label: "Yes"}),
		Button(ButtonConfig{Label: "No"}),
	)
	s := string(html)
	if !strings.Contains(s, `role="group"`) {
		t.Errorf("expected role=group, got %s", s)
	}
	if !strings.Contains(s, "Yes") || !strings.Contains(s, "No") {
		t.Errorf("expected both buttons, got %s", s)
	}
}

// ============================================================================
// Event helpers
// ============================================================================

func TestOnClick(t *testing.T) {
	attrs := OnClick("save")
	if attrs["data-action"] != "save" {
		t.Errorf("expected data-action=save, got %v", attrs)
	}
}

func TestOnSubmit(t *testing.T) {
	attrs := OnSubmit("submit-form")
	if attrs["data-action"] != "submit-form" {
		t.Errorf("expected data-action=submit-form, got %v", attrs)
	}
	if attrs["data-action-type"] != "submit" {
		t.Errorf("expected data-action-type=submit, got %v", attrs)
	}
}

func TestOnInput(t *testing.T) {
	attrs := OnInput("search")
	if attrs["data-action"] != "search" {
		t.Errorf("expected data-action=search, got %v", attrs)
	}
	if attrs["data-action-type"] != "input" {
		t.Errorf("expected data-action-type=input, got %v", attrs)
	}
}

func TestOnChange(t *testing.T) {
	attrs := OnChange("category")
	if attrs["data-action"] != "category" {
		t.Errorf("expected data-action=category, got %v", attrs)
	}
	if attrs["data-action-type"] != "change" {
		t.Errorf("expected data-action-type=change, got %v", attrs)
	}
}

func TestOnClickInButton(t *testing.T) {
	html := Button(ButtonConfig{Label: "Save", ExtraAttrs: OnClick("save")})
	s := string(html)
	if !strings.Contains(s, `data-action="save"`) {
		t.Errorf("expected data-action on button, got %s", s)
	}
	if !strings.Contains(s, "Save") {
		t.Errorf("expected button text, got %s", s)
	}
}

func TestHeadingAutoIDDeterministic(t *testing.T) {
	// Auto-generated heading ids are content-derived and deterministic:
	// the same text always yields the same id (anchors survive re-render
	// and SPA partial swaps). The flip side, equal heading text on one
	// page produces duplicate ids, is documented on Heading; callers
	// disambiguate via cfg.ID.
	a := string(Heading(HeadingConfig{Level: 2}, render.Text("Overview")))
	b := string(Heading(HeadingConfig{Level: 2}, render.Text("Overview")))
	if a != b {
		t.Errorf("equal heading text must render identically:\n%s\n%s", a, b)
	}
	if !strings.Contains(a, `id="heading-overview"`) {
		t.Errorf("expected id=heading-overview, got:\n%s", a)
	}
}

func TestTHRowGroupHasRowHeaderRole(t *testing.T) {
	got := string(TH(THConfig{Scope: "rowgroup"}, render.Text("Total")))
	if !strings.Contains(got, `role="rowheader"`) {
		t.Fatalf("rowgroup header has wrong role: %s", got)
	}
}

func TestButtonHTML(t *testing.T) {
	composite := ButtonHTML(ButtonHTMLConfig{
		Content: render.Raw(`<svg aria-hidden="true"></svg><span>Search</span><kbd>⌘K</kbd>`),
		Class:   "search-trigger",
		ID:      "search-btn",
	})
	assertContains(t, composite, `<button`)
	assertContains(t, composite, `type="button"`)
	assertContains(t, composite, `class="search-trigger"`)
	assertContains(t, composite, `id="search-btn"`)
	assertContains(t, composite, `<span>Search</span><kbd>⌘K</kbd>`)

	iconOnly := ButtonHTML(ButtonHTMLConfig{
		Content:   render.Raw(`<svg viewBox="0 0 24 24"><path d="M0 0"/></svg>`),
		AriaLabel: "Toggle theme",
		Type:      "submit",
	})
	assertContains(t, iconOnly, `type="submit"`)
	assertContains(t, iconOnly, `aria-label="Toggle theme"`)

	viaExtra := ButtonHTML(ButtonHTMLConfig{
		Content:    render.Raw(`<svg></svg>`),
		ExtraAttrs: Attrs{"aria-labelledby": "label-id"},
	})
	assertContains(t, viaExtra, `aria-labelledby="label-id"`)

	dedup := ButtonHTML(ButtonHTMLConfig{
		Content:    render.Raw(`<svg></svg>`),
		AriaLabel:  "Search",
		ExtraAttrs: Attrs{"ARIA-LABEL": "", "TYPE": "submit"},
	})
	assertContains(t, dedup, `aria-label="Search"`)
	assertContains(t, dedup, `type="button"`)
	assertNotContains(t, dedup, `ARIA-LABEL`)
	assertNotContains(t, dedup, `TYPE=`)

	blankPreservesExtra := ButtonHTML(ButtonHTMLConfig{
		Content:    render.Raw(`<svg></svg>`),
		AriaLabel:  "   ",
		ExtraAttrs: Attrs{"aria-label": "Keep me"},
	})
	assertContains(t, blankPreservesExtra, `aria-label="Keep me"`)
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
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Errorf("expected panic for %s", tc.name)
				}
			}()
			ButtonHTML(tc.cfg)
		})
	}
}

func TestNavRespectsExplicitRoleInExtraAttrs(t *testing.T) {
	menu := Nav(NavConfig{
		Label:      "Mobile navigation",
		ExtraAttrs: Attrs{"role": "menu"},
	}, render.Text("links"))
	assertContains(t, menu, `role="menu"`)
	if strings.Contains(string(menu), `role="navigation"`) {
		t.Errorf("explicit role should not be overwritten by navigation: %s", menu)
	}

	emptyRole := Nav(NavConfig{
		Label:      "Primary",
		ExtraAttrs: Attrs{"role": ""},
	}, render.Text("links"))
	assertContains(t, emptyRole, `role="navigation"`)

	menuNode := render.Render(NavNode(NavConfig{
		Label:      "Mobile navigation",
		ExtraAttrs: Attrs{"role": "menu"},
	}, render.TextNode("links")))
	if menuNode != menu {
		t.Errorf("NavNode mismatch:\ngot:  %s\nwant: %s", menuNode, menu)
	}
}

func TestHeadingPreservesCaseVariantExtraAttrID(t *testing.T) {
	h := Heading(HeadingConfig{
		Level:      2,
		ExtraAttrs: Attrs{"ID": "custom"},
	}, render.Text("Hi"))
	assertContains(t, h, `ID="custom"`)
	assertNotContains(t, h, `id="heading-hi"`)

	hn := render.Render(HeadingNode(HeadingConfig{
		Level:      2,
		ExtraAttrs: Attrs{"ID": "custom"},
	}, "Hi"))
	assertContains(t, hn, `ID="custom"`)
	assertNotContains(t, hn, `id="heading-hi"`)
}

func TestButtonHTMLNormalizesDuplicateCaseExtraAttrsAriaLabel(t *testing.T) {
	got := ButtonHTML(ButtonHTMLConfig{
		Content:    render.Raw(`<svg></svg>`),
		ExtraAttrs: Attrs{"ARIA-LABEL": "", "aria-label": "Search"},
	})
	assertContains(t, got, `aria-label="Search"`)
	assertNotContains(t, got, `ARIA-LABEL`)
}
