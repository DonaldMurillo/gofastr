package ui_test

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	ui "github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// ─── Link, Menu, Card, Tag, Nav & Form security ──────────────────────────────

func TestLink_DropsDangerousHrefs(t *testing.T) {
	t.Parallel()
	for _, payload := range []string{
		"javascript:alert(document.cookie)", "JAVASCRIPT:alert(1)", "data:text/html,<script>alert(1)</script>",
		"vbscript:MsgBox(1)", "file:///etc/passwd", "blob:https://evil.example/123", "//evil.example/x",
	} {
		t.Run(payload, func(t *testing.T) {
			href := extractAttr(string(ui.Link(ui.LinkConfig{Href: payload, Text: "Click me"})), "href")
			mustNotContainS(t, strings.ToLower(href), strings.ToLower(payload))
		})
	}
}

func TestLink_AllowsSafeHrefs(t *testing.T) {
	t.Parallel()
	for _, payload := range []string{"https://example.com", "/about", "#section", "mailto:user@example.com", "tel:+15551234"} {
		t.Run(payload, func(t *testing.T) {
			if href := extractAttr(string(ui.Link(ui.LinkConfig{Href: payload, Text: "Click"})), "href"); href != payload {
				t.Fatalf("safe href %q dropped (got %q)", payload, href)
			}
		})
	}
}

func TestLink_StripsEventHandlerExtraAttrs(t *testing.T) {
	t.Parallel()
	for _, attr := range []string{"onclick", "onmouseover", "onfocus", "onkeydown"} {
		t.Run(attr, func(t *testing.T) {
			h := ui.Link(ui.LinkConfig{Href: "/safe", Text: "Click", ExtraAttrs: html.Attrs{attr: "alert(1)"}})
			mustNotContainS(t, strings.ToLower(string(h)), strings.ToLower(attr)+`=`)
		})
	}
}

func TestLink_TextXSS(t *testing.T) {
	t.Parallel()
	h := ui.Link(ui.LinkConfig{Href: "/safe", Text: `<script>alert("xss")</script>`})
	mustNotContain(t, h, "<script>alert")
	mustContain(t, h, "&lt;script&gt;")
}

func TestLink_ClassInjection(t *testing.T) {
	t.Parallel()
	h := ui.Link(ui.LinkConfig{Href: "/safe", Text: "safe", Class: `my-class" onclick="alert(1)`})
	mustNotContain(t, h, `onclick="alert(1)"`)
	mustContain(t, h, "&quot;")
}

func TestLink_IDInjection(t *testing.T) {
	t.Parallel()
	h := ui.Link(ui.LinkConfig{Href: "/safe", Text: "safe", ID: `myid"><script>alert(1)</script>`})
	mustNotContain(t, h, `<script>alert(1)</script>`)
	mustContain(t, h, "&lt;script&gt;")
}

func TestLink_ExtraAttrsEventHandler(t *testing.T) {
	t.Parallel()
	mustNotContain(t, ui.Link(ui.LinkConfig{Href: "/safe", Text: "safe", ExtraAttrs: html.Attrs{"onclick": `alert(document.cookie)`}}), "onclick=")
}

func TestLink_HrefPathTraversal(t *testing.T) {
	t.Parallel()
	href := extractAttr(string(ui.Link(ui.LinkConfig{Href: "/safe/../../../../etc/passwd", Text: "traversal"})), "href")
	fatalIf(t, href != "/safe/../../../../etc/passwd", "Link changed same-origin relative path: %q", href)
}

func TestLink_EmptyHrefPanics(t *testing.T) {
	t.Parallel()
	mustPanic(t, "empty Href should panic", func() { ui.Link(ui.LinkConfig{Href: "", Text: "text"}) })
}

func TestLink_EmptyTextPanics(t *testing.T) {
	t.Parallel()
	mustPanic(t, "empty Text should panic", func() { ui.Link(ui.LinkConfig{Href: "/safe", Text: ""}) })
}

func TestLinkButtonRejectsControlByteScheme(t *testing.T) {
	t.Parallel()
	for _, payload := range []string{"javascript:alert(1)", "java\tscript:alert(1)", "java\nscript:alert(1)", "jav\x00ascript:alert(1)", "vb\rscript:MsgBox(1)"} {
		t.Run(payload, func(t *testing.T) {
			mustPanic(t, "control-byte scheme must be refused", func() { ui.LinkButton(ui.LinkButtonConfig{Label: "x", Href: payload}) })
		})
	}
}

func TestMenuNeutralisesControlByteScheme(t *testing.T) {
	t.Parallel()
	for _, payload := range []string{"java\tscript:alert(1)", "java\nscript:alert(1)", "vb\rscript:MsgBox(1)", "data\t:text/html,<x>"} {
		t.Run(payload, func(t *testing.T) {
			h := ui.Menu(ui.MenuConfig{Label: "Open", Items: []ui.MenuItem{{Label: "go", Href: payload}}})
			mustNotContain(t, render.HTML(strings.ToLower(string(h))), "javascript:", "vbscript:", "data:", "data\t")
			mustContain(t, h, `href="#"`)
		})
	}
}

func TestCardHrefRefusesUnsafeSchemes(t *testing.T) {
	t.Parallel()
	for _, payload := range []string{"javascript:alert(document.cookie)", "data:text/html,<script>alert(1)</script>", "java\tscript:alert(1)", "//evil.example/x"} {
		t.Run(payload, func(t *testing.T) {
			mustPanicSub(t, "Href", func() { ui.Card(ui.CardConfig{Heading: "T", Href: payload}, render.Text("body")) })
		})
	}
	mustContain(t, ui.Card(ui.CardConfig{Heading: "T", Href: "/items/1"}, render.Text("body")), `href="/items/1"`)
}

func TestTagHrefDropsUnsafeSchemes(t *testing.T) {
	t.Parallel()
	for _, payload := range []string{"javascript:alert(document.cookie)", "data:text/html,<script>alert(1)</script>", "java\tscript:alert(1)", "//evil.example/x"} {
		t.Run(payload, func(t *testing.T) {
			h := ui.Tag(ui.TagConfig{Label: "design", Href: payload})
			mustNotContain(t, render.HTML(strings.ToLower(string(h))), "javascript:", "data:", "//evil.example")
			mustContain(t, h, `href="#"`)
		})
	}
	mustContain(t, ui.Tag(ui.TagConfig{Label: "design", Href: "/?tag=design"}), `href="/?tag=design"`)
}

func TestNavHrefSinksDropUnsafeSchemes(t *testing.T) {
	t.Parallel()
	h := ui.SidebarBody(ui.SidebarConfig{Items: []ui.SidebarItem{{Label: "Home", Href: "javascript:alert(1)"}}})
	mustNotContain(t, render.HTML(strings.ToLower(string(h))), "javascript:")
	mustContain(t, h, `href="#"`)
}

func TestCrumbUnsafeHrefIsPlainText(t *testing.T) {
	t.Parallel()
	h := ui.Breadcrumbs(ui.BreadcrumbsConfig{}, ui.Crumb{Text: "Docs", Href: "javascript:alert(1)"}, ui.Crumb{Text: "Here"})
	mustNotContain(t, render.HTML(strings.ToLower(string(h))), "javascript:")
	mustNotContain(t, h, "<a ")
	if n := strings.Count(string(h), `aria-current="page"`); n != 1 {
		t.Fatalf("aria-current count = %d, want 1: %s", n, h)
	}
}

func TestProgressStepsHrefIsRefusedNotDegraded(t *testing.T) {
	t.Parallel()
	mustPanicSub(t, "Href", func() {
		ui.ProgressSteps(ui.ProgressStepsConfig{Steps: []ui.ProgressStep{{Label: "One", Status: ui.ProgressStepComplete, Href: "javascript:alert(1)"}}})
	})
}

func TestHrefSinksDropProtocolRelative(t *testing.T) {
	t.Parallel()
	for _, payload := range []string{"//evil.example/x", "file:///etc/passwd", "blob:https://evil.example/abc"} {
		t.Run(payload, func(t *testing.T) {
			menu := ui.Menu(ui.MenuConfig{Label: "Open", Items: []ui.MenuItem{{Label: "go", Href: payload}}})
			mustNotContain(t, menu, "evil.example")
			mustContain(t, menu, `href="#"`)

			sidebar := ui.SidebarBody(ui.SidebarConfig{Items: []ui.SidebarItem{{Label: "go", Href: payload}}})
			mustNotContain(t, sidebar, "evil.example")
			mustContain(t, sidebar, `href="#"`)
			out, _ := captureRenderRefusal(func() render.HTML {
				return ui.Notification(ui.NotificationConfig{Title: "T", DismissHref: payload, Island: headless.Island{Endpoint: "/island/n", Signal: "n"}})
			})
			mustNotContain(t, out, "evil.example")
		})
	}
}

func TestForm_ActionXSS(t *testing.T) {
	t.Parallel()
	h := ui.Form(ui.FormConfig{Action: "/save?redirect=<script>alert(1)</script>"}, render.Text("field"))
	mustNotContain(t, h, `<script>alert(1)</script>`)
	mustContain(t, h, "&lt;script&gt;")
}

func TestForm_ActionPathTraversal(t *testing.T) {
	t.Parallel()
	mustContain(t, ui.Form(ui.FormConfig{Action: "/../../../etc/passwd"}, render.Text("field")), "/../../../etc/passwd")
}

func TestForm_ActionJavaScriptScheme(t *testing.T) {
	t.Parallel()
	mustPanic(t, "unsafe action must panic at render", func() { ui.Form(ui.FormConfig{Action: "javascript:alert(1)"}, render.Text("field")) })
}

func TestForm_MethodInjection(t *testing.T) {
	t.Parallel()
	mustPanic(t, "non-GET/POST method should panic", func() { ui.Form(ui.FormConfig{Action: "/save", Method: "DELETE"}, render.Text("field")) })
}

func TestForm_ClassInjection(t *testing.T) {
	t.Parallel()
	h := ui.Form(ui.FormConfig{Action: "/save", Class: `my-form" onsubmit="alert(1)`}, render.Text("field"))
	mustNotContain(t, h, `onsubmit="alert(1)"`)
	mustContain(t, h, "&quot;")
}

func TestForm_IDInjection(t *testing.T) {
	t.Parallel()
	h := ui.Form(ui.FormConfig{Action: "/save", ID: `form1"><script>alert(1)</script>`}, render.Text("field"))
	mustNotContain(t, h, `<script>alert(1)</script>`)
	mustContain(t, h, "&lt;script&gt;")
}

func TestForm_FieldNameXSS(t *testing.T) {
	t.Parallel()
	h := ui.Form(ui.FormConfig{Action: "/save"}, html.Input(html.InputConfig{Type: "text", Name: `user<script>alert(1)</script>`}))
	mustNotContain(t, h, `<script>alert(1)</script>`)
	mustContain(t, h, "&lt;script&gt;")
}

func TestForm_FieldValueXSS(t *testing.T) {
	t.Parallel()
	h := ui.Form(ui.FormConfig{Action: "/save"}, html.Input(html.InputConfig{Type: "text", Name: "q", Value: `"><script>alert(1)</script>`}))
	mustNotContain(t, h, `<script>alert(1)</script>`)
	mustContain(t, h, "&lt;script&gt;")
}

func TestForm_ErrorMessageXSS(t *testing.T) {
	t.Parallel()
	errs := ui.FieldErrors{"email": `<script>alert("xss")</script>`}
	h := ui.Form(ui.FormConfig{Action: "/save", ID: "xss-form", Errors: errs},
		ui.FormFieldFor(errs, "email", ui.FormFieldConfig{
			Label: "Email", For: "email",
			Input: func(c headless.FieldControl) render.HTML {
				return ui.Control(ui.ControlConfig{Field: c, Type: "email", Name: "email"})
			},
		}))
	mustNotContain(t, h, `<script>alert("xss")</script>`)
	mustContain(t, h, "&lt;script&gt;")
}

func TestFormInput_NameXSS(t *testing.T) {
	t.Parallel()
	h := html.Input(html.InputConfig{Type: "text", Name: `foo" onclick="alert(1)`})
	mustNotContain(t, h, `onclick="alert(1)"`)
	mustContain(t, h, "&quot;")
}

func TestFormInput_ValueXSS(t *testing.T) {
	t.Parallel()
	h := html.Input(html.InputConfig{Type: "text", Name: "field", Value: `<img src=x onerror=alert(1)>`})
	mustNotContain(t, h, `<img src=x onerror=alert(1)>`)
	mustContain(t, h, "&lt;img")
}

func TestFormInput_PlaceholderXSS(t *testing.T) {
	t.Parallel()
	h := html.Input(html.InputConfig{Type: "text", Name: "field", Placeholder: `"><script>alert(1)</script>`})
	mustNotContain(t, h, `<script>alert(1)</script>`)
	mustContain(t, h, "&lt;script&gt;")
}

func TestFormInput_LabelXSS(t *testing.T) {
	t.Parallel()
	h := ui.FormField(ui.FormFieldConfig{
		Label: `<script>alert("label-xss")</script>`, For: "field-id",
		Input: func(c headless.FieldControl) render.HTML {
			return ui.Control(ui.ControlConfig{Field: c, Type: "text", Name: "field"})
		},
	})
	mustNotContain(t, h, `<script>alert("label-xss")</script>`)
	mustContain(t, h, "&lt;script&gt;")
}

func TestFormInput_HelpTextXSS(t *testing.T) {
	t.Parallel()
	h := ui.FormField(ui.FormFieldConfig{
		Label: "Email", For: "email", Help: `<img src=x onerror=alert(1)> click here`,
		Input: func(c headless.FieldControl) render.HTML {
			return ui.Control(ui.ControlConfig{Field: c, Type: "email", Name: "email"})
		},
	})
	mustNotContain(t, h, `<img src=x onerror=alert(1)>`)
	mustContain(t, h, "&lt;img")
}

func TestFormInput_AutocompleteOff(t *testing.T) {
	t.Parallel()
	mustContain(t, html.Input(html.InputConfig{Type: "password", Name: "password"}), `type="password"`)
	mustContain(t, html.Input(html.InputConfig{Type: "password", Name: "password", ExtraAttrs: html.Attrs{"autocomplete": "off"}}), `autocomplete="off"`)
}

func TestFormInput_TypeValidation(t *testing.T) {
	t.Parallel()
	mustPanic(t, "empty input type should panic", func() { html.Input(html.InputConfig{Type: "", Name: "field"}) })
}

func TestFormInput_PatternInjection(t *testing.T) {
	t.Parallel()
	h := html.Input(html.InputConfig{Type: "text", Name: "zip", ExtraAttrs: html.Attrs{"pattern": `\d{5}" onclick="alert(1)`}})
	mustNotContain(t, h, `onclick="alert(1)"`)
	mustContain(t, h, "&quot;")
}

func TestFormInput_MaxLengthEnforced(t *testing.T) {
	t.Parallel()
	mustContain(t, html.Input(html.InputConfig{Type: "text", Name: "comment", ExtraAttrs: html.Attrs{"maxlength": "500"}}), `maxlength="500"`)
}

func TestFormInput_RequiredAttribute(t *testing.T) {
	t.Parallel()
	out := string(ui.FormField(ui.FormFieldConfig{
		Label: "Email", For: "email", Required: true,
		Input: func(c headless.FieldControl) render.HTML {
			return ui.Control(ui.ControlConfig{Field: c, Type: "email", Name: "email"})
		},
	}))
	mustContain(t, render.HTML(out), `data-required`)
	i := strings.Index(out, "<input")
	fatalIf(t, i < 0, "SECURITY: [form-input] no <input> control in the field\nHTML: %s", out)
	open := out[i:]
	if j := strings.IndexByte(open, '>'); j >= 0 {
		open = open[:j+1]
	}
	mustContain(t, render.HTML(open), `required=""`)
}

func TestHTML_HeadingXSS(t *testing.T) {
	t.Parallel()
	h := html.Heading(html.HeadingConfig{Level: 1}, render.Text(`<script>alert("heading")</script>`))
	mustNotContain(t, h, `<script>alert("heading")</script>`)
	mustContain(t, h, "&lt;script&gt;")
}

func TestHTML_ParagraphXSS(t *testing.T) {
	t.Parallel()
	h := html.Paragraph(html.TextConfig{}, render.Text(`<img src=x onerror=alert(1)> text`))
	mustNotContain(t, h, `<img src=x onerror=alert(1)>`)
	mustContain(t, h, "&lt;img")
}

func TestHTML_CodeXSS(t *testing.T) {
	t.Parallel()
	h := html.Code(html.TextConfig{}, render.Text(`</code><script>alert(1)</script>`))
	mustNotContain(t, h, `<script>alert(1)</script>`)
	mustContain(t, h, "&lt;/code&gt;&lt;script&gt;")
}

func TestHTML_BlockquoteXSS(t *testing.T) {
	t.Parallel()
	h := html.Blockquote(html.TextConfig{}, render.Text(`<script>alert("quote")</script>`))
	mustNotContain(t, h, `<script>alert("quote")</script>`)
	mustContain(t, h, "&lt;script&gt;")
}

func TestHTML_SlugifySanitizes(t *testing.T) {
	t.Parallel()
	h := html.Heading(html.HeadingConfig{Level: 2}, render.Text(`Test heading <script>alert(1)</script> & "quotes"`))
	mustNotContain(t, h, `id="heading-test-heading-<script>`, `onclick`, `<script`)
	mustContain(t, h, `id="heading-`)
}

func TestHTML_TimeDatetimeXSS(t *testing.T) {
	t.Parallel()
	h := html.Time(html.TimeConfig{Datetime: `2024-01-01"><script>alert(1)</script>`}, render.Text("Jan 1"))
	mustNotContain(t, h, `<script>alert(1)</script>`)
	mustContain(t, h, "&lt;script&gt;")
}

func TestHTML_AbbrTitleXSS(t *testing.T) {
	t.Parallel()
	h := html.Abbr(html.AbbrConfig{Title: `"><script>alert(1)</script>`}, render.Text("W3C"))
	mustNotContain(t, h, `<script>alert(1)</script>`)
	mustContain(t, h, "&lt;script&gt;")
}

func TestHTML_MarkXSS(t *testing.T) {
	t.Parallel()
	h := html.Mark(html.TextConfig{}, render.Text(`<script>alert("mark")</script>highlighted`))
	mustNotContain(t, h, `<script>alert("mark")</script>`)
	mustContain(t, h, "&lt;script&gt;")
}

func TestHTML_SmallXSS(t *testing.T) {
	t.Parallel()
	h := html.Small(html.TextConfig{}, render.Text(`<script>alert("small")</script> fine print`))
	mustNotContain(t, h, `<script>alert("small")</script>`)
	mustContain(t, h, "&lt;script&gt;")
}

func TestHTML_PreCodeXSS(t *testing.T) {
	t.Parallel()
	h := html.Pre(html.TextConfig{}, html.Code(html.TextConfig{}, render.Text(`</pre></code><script>alert("precode")</script>`)))
	mustNotContain(t, h, `<script>alert("precode")</script>`, `</pre></code><script>`)
	mustContain(t, h, "&lt;/pre&gt;&lt;/code&gt;&lt;script&gt;")
}

func captureRenderRefusal(renderFn func() render.HTML) (out render.HTML, refused bool) {
	defer func() {
		if recover() != nil {
			refused = true
		}
	}()
	return renderFn(), false
}

func schemeOf(u string) string {
	i := strings.Index(u, ":")
	if i <= 0 || strings.HasPrefix(u, "//") {
		return ""
	}
	return strings.ToLower(u[:i])
}

func assertFormActionSink(t *testing.T, name string, expectPanic bool, unsafe []string, renderFn func(string) render.HTML) {
	t.Helper()
	refusals := 0
	for _, action := range unsafe {
		out, refused := captureRenderRefusal(func() render.HTML { return renderFn(action) })
		if refused {
			refusals++
			continue
		}
		mustNotContain(t, out, action)
		if scheme := schemeOf(action); scheme != "" {
			mustNotContain(t, out, scheme+":")
		}
	}
	failIf(t, expectPanic && refusals != len(unsafe), "%s refused %d of %d unsafe actions at render", name, refusals, len(unsafe))
	mustContain(t, renderFn("/search"), `action="/search"`)
}

func TestFormActionSinksRejectUnsafeURL(t *testing.T) {
	t.Parallel()
	unsafe := []string{"javascript:alert(1)", "vbscript:msgbox(1)", "data:text/html,<script>alert(1)</script>", "//evil.com/x"}
	for _, s := range []struct {
		name        string
		expectPanic bool
		render      func(string) render.HTML
	}{
		{"SearchInput", true, func(a string) render.HTML { return ui.SearchInput(ui.SearchInputConfig{Name: "q", ID: "q", Action: a}) }},
		{"FilterToolbar", true, func(a string) render.HTML {
			return ui.FilterToolbar(ui.FilterToolbarConfig{Action: a, HideReset: true, Sort: []ui.SortOption{{Value: "x", Label: "X"}}})
		}},
		{"SignOut", false, func(a string) render.HTML { return ui.SignOut(ui.SignOutConfig{Action: a}) }},
		{"StepWizard", true, func(a string) render.HTML {
			return ui.StepWizard(ui.StepWizardConfig{Action: a, Steps: []ui.StepWizardStep{{Heading: "H"}}})
		}},
	} {
		t.Run(s.name, func(t *testing.T) { assertFormActionSink(t, s.name, s.expectPanic, unsafe, s.render) })
	}
}

func TestFilterToolbarExtraAttrsCannotOverrideAction(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"action", "Action", "ACTION", "AcTiOn"} {
		t.Run(key, func(t *testing.T) {
			out := ui.FilterToolbar(ui.FilterToolbarConfig{
				Action: "/search", HideReset: true,
				Sort:       []ui.SortOption{{Value: "x", Label: "X"}},
				ExtraAttrs: html.Attrs{key: "javascript:alert(1)"},
			})
			mustNotContain(t, out, "javascript:")
			mustContain(t, out, `action="/search"`)
		})
	}
}

func TestSearchInputExtraAttrsCaseInsensitiveProtected(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"type", "Type", "TYPE", "tYpE", "name", "Name", "NAME", "nAmE", "id", "ID", "Id", "iD"} {
		t.Run(key, func(t *testing.T) {
			mustNotContain(t, ui.SearchInput(ui.SearchInputConfig{Name: "q", ID: "q", ExtraAttrs: html.Attrs{key: "PWNED"}}), "PWNED")
		})
	}
}

func TestRailAnchorsStayFragmentReferences(t *testing.T) {
	t.Parallel()
	for _, a := range []string{"javascript:alert(1)", "https://evil.example/x", "//evil.example/x"} {
		mustContain(t, ui.AnchoredRail(ui.AnchoredRailConfig{Label: "L", Items: []ui.RailItem{{Anchor: a, Text: "T"}}}), `href="#`+a+`"`)
		mustContain(t, ui.StepRail(ui.StepRailConfig{Items: []ui.StepRailItem{{Number: "01", Anchor: a, Label: "T"}}}), `href="#`+a+`"`)
	}
	mustContain(t, ui.ValidationSummary(ui.ValidationSummaryConfig{ID: "rail-sum", Errors: ui.FieldErrors{"email": "invalid"}, FieldIDs: map[string]string{"email": `javascript:alert(1)`}}), `href="#javascript:alert(1)"`)
	meta := ui.StepRail(ui.StepRailConfig{Title: "Steps", Meta: "Help", MetaHref: "javascript:alert(1)", Items: []ui.StepRailItem{{Number: "01", Anchor: "a", Label: "T"}}})
	mustNotContain(t, render.HTML(strings.ToLower(string(meta))), `href="javascript`)
}

func TestSignOutNextFieldEscapesBreakout(t *testing.T) {
	t.Parallel()
	payload := `"><script>alert(1)</script>`
	h := ui.SignOut(ui.SignOutConfig{Next: payload})
	mustNotContain(t, h, payload, "<script>")
	mustContain(t, h, `name="next"`, "&lt;script&gt;")
}

// ─── DataTable, Card, Container, Banner & misc security ──────────────────────

func oneColumnTable(cfg ui.DataTableConfig) render.HTML {
	return ui.DataTable(cfg, []string{"v"}, ui.TextColumn(ui.Column{Header: "X"}, func(value string) string { return value }))
}

func TestDataTable_ColumnKeyXSS(t *testing.T) {
	t.Parallel()
	h := ui.DataTableRows(ui.DataTableConfig{}, []ui.Column{{Key: "<script>alert(1)</script>", Header: "X", Sortable: true}}, []ui.Row{{Cells: map[string]render.HTML{"<script>alert(1)</script>": render.Text("ok")}}})
	mustNotContain(t, h, "?sort=<script>")
	mustContain(t, h, "sort=%3Cscript%3E")
}

func TestDataTable_ColumnHeaderXSS(t *testing.T) {
	t.Parallel()
	h := ui.DataTableRows(ui.DataTableConfig{}, []ui.Column{{Key: "name", Header: "<script>alert('xss')</script>"}}, []ui.Row{{Cells: map[string]render.HTML{"name": render.Text("safe")}}})
	mustNotContain(t, h, "<script>")
	mustContain(t, h, "&lt;script&gt;")
}

func TestDataTable_CellContentXSS(t *testing.T) {
	t.Parallel()
	malicious := render.HTML("<script>alert('cell-xss')</script>")
	h := ui.DataTableRows(ui.DataTableConfig{}, []ui.Column{{Key: "data", Header: "Data"}}, []ui.Row{{Cells: map[string]render.HTML{"data": malicious}}})
	mustContain(t, h, "<script>alert('cell-xss')</script>")
}

func TestDataTable_RowIDXSS(t *testing.T) {
	t.Parallel()
	s := string(ui.DataTableRows(ui.DataTableConfig{}, []ui.Column{{Key: "x", Header: "X"}}, []ui.Row{{ID: `<img src=x onerror=alert(1)>`, Cells: map[string]render.HTML{"x": render.Text("v")}}}))
	if strings.Contains(s, `onerror=alert(1)`) && !strings.Contains(s, "&lt;") {
		t.Errorf("SECURITY: [datatable-row-id] row ID not escaped: %s", truncate(s, 300))
	}
}

func TestDataTable_EmptyColumnsHandled(t *testing.T) {
	t.Parallel()
	mustPanicSub(t, "at least one Column", func() { ui.DataTableRows(ui.DataTableConfig{}, []ui.Column{}, nil) })
}

func TestDataTable_NilRowsHandled(t *testing.T) {
	t.Parallel()
	mustContain(t, ui.DataTableRows(ui.DataTableConfig{}, []ui.Column{{Key: "x", Header: "X"}}, nil), `"fui-empty-state`, "<table")
}

func TestDataTable_VeryLongCellContent(t *testing.T) {
	t.Parallel()
	longText := strings.Repeat("A<>&\"", 10000)
	h := ui.DataTableRows(ui.DataTableConfig{}, []ui.Column{{Key: "big", Header: "Big"}}, []ui.Row{{Cells: map[string]render.HTML{"big": render.Text(longText)}}})
	mustTrue(t, len(h) >= 50000, "output unexpectedly short (%d bytes)", len(h))
	mustNotContain(t, h, `<>&"`)
}

func TestDataTable_ColumnAlignInjection(t *testing.T) {
	t.Parallel()
	mustNotContain(t, ui.DataTableRows(ui.DataTableConfig{}, []ui.Column{{Key: "x", Header: "X", Align: `start"><script>alert(1)</script>`}}, []ui.Row{{Cells: map[string]render.HTML{"x": render.Text("v")}}}), "<script>alert(1)</script>")
}

func TestDataTable_PaginationLinksXSS(t *testing.T) {
	t.Parallel()
	h := ui.DataTableRows(ui.DataTableConfig{
		Pagination: &ui.PaginationConfig{Pages: 2, Page: 1, Query: url.Values{"q": {`"><script>alert(1)</script>`}, "cr": {"a\r\nb"}, "p": {"9"}}},
	}, []ui.Column{{Key: "x", Header: "X"}}, []ui.Row{{Cells: map[string]render.HTML{"x": render.Text("v")}}})
	mustNotContain(t, h, "<script>alert(1)</script>", "p=9")
	failIf(t, strings.ContainsAny(string(h), "\r\n"), "SECURITY: [datatable-pagination-xss] control byte reached markup: %s", truncate(string(h), 300))
}

func TestDataTable_EmptyStateMessageXSS(t *testing.T) {
	t.Parallel()
	h := ui.DataTableRows(ui.DataTableConfig{Empty: ui.EmptyStateConfig{Title: "<script>alert('empty')</script>", Description: "<img src=x onerror=prompt(1)>"}}, []ui.Column{{Key: "x", Header: "X"}}, nil)
	mustNotContain(t, h, "<script>alert('empty')</script>", "<img src=x onerror=prompt(1)>")
	mustContain(t, h, "&lt;script&gt;")
}

func TestDataTable_SortKeyInjection(t *testing.T) {
	t.Parallel()
	sqlPayload := "1; DROP TABLE users--"
	h := ui.DataTableRows(ui.DataTableConfig{}, []ui.Column{{Key: sqlPayload, Header: "ID", Sortable: true}}, []ui.Row{{Cells: map[string]render.HTML{sqlPayload: render.Text("1")}}})
	mustNotContain(t, h, "sort=1; DROP TABLE")
}

func TestDataTable_ConcurrentRender(t *testing.T) {
	t.Parallel()
	cols := []ui.Column{{Key: "a", Header: "A", Sortable: true}, {Key: "b", Header: "B"}}
	rows := []ui.Row{{Cells: map[string]render.HTML{"a": render.Text("1"), "b": render.Text("2")}}}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			h := ui.DataTableRows(ui.DataTableConfig{ID: fmt.Sprintf("table-%d", idx)}, cols, rows)
			mustContain(t, h, fmt.Sprintf(`id="table-%d"`, idx))
		}(i)
	}
	wg.Wait()
}

func TestDataTable_ClassInjection(t *testing.T) {
	t.Parallel()
	mustNotContain(t, oneColumnTable(ui.DataTableConfig{Class: `"><script>alert("class-xss")</script><div class="`}), `<script>alert("class-xss")</script>`)
}

func TestDataTable_IDInjection(t *testing.T) {
	t.Parallel()
	mustNotContain(t, oneColumnTable(ui.DataTableConfig{ID: `" onclick="alert('id-xss')" data-x="`}), `onclick="alert('id-xss')"`)
}

func TestCard_TitleXSS(t *testing.T) {
	t.Parallel()
	h := ui.Card(ui.CardConfig{Heading: `<script>alert('card-title')</script>`}, render.Text("body"))
	mustNotContain(t, h, "<script>alert('card-title')</script>")
	mustContain(t, h, "&lt;script&gt;")
}

func TestCard_DescriptionXSS(t *testing.T) {
	t.Parallel()
	mustNotContain(t, ui.Card(ui.CardConfig{Heading: "Safe", Description: `<img src=x onerror="alert('card-desc')">`}, render.Text("body")), `<img src=x onerror="alert('card-desc')">`)
}

func TestCard_ClassInjection(t *testing.T) {
	t.Parallel()
	mustNotContain(t, ui.Card(ui.CardConfig{Heading: "Test", Class: `"><script>alert('card-class')</script><div x="`}, render.Text("body")), `<script>alert('card-class')</script>`)
}

func TestCard_NilBodyHandled(t *testing.T) {
	t.Parallel()
	mustContain(t, ui.Card(ui.CardConfig{Heading: "No body"}), `data-cui-comp="ui-card"`, `<div class="fui-card__body" data-cui-internal=""></div>`)
}

func TestCard_VeryLongTitle(t *testing.T) {
	t.Parallel()
	longTitle := strings.Repeat("X", 100000)
	h := ui.Card(ui.CardConfig{Heading: longTitle}, render.Text("body"))
	failIf(t, len(h) < 100000 || !strings.Contains(string(h), longTitle), "title unexpectedly truncated (%d bytes)", len(h))
}

func TestContainer_ClassInjection(t *testing.T) {
	t.Parallel()
	mustNotContain(t, ui.Container(ui.ContainerConfig{Class: `"><script>alert('container-class')</script><span x="`}, render.Text("child")), `<script>alert('container-class')</script>`)
}

func TestContainer_IDInjection(t *testing.T) {
	t.Parallel()
	mustNotContain(t, ui.Container(ui.ContainerConfig{ID: `" onclick="alert('container-id')" data-x="`}, render.Text("child")), `onclick="alert('container-id')"`)
}

func TestContainer_NilChildrenHandled(t *testing.T) {
	t.Parallel()
	mustContain(t, ui.Container(ui.ContainerConfig{}), `data-cui-comp="ui-container"`)
}

func TestContainer_VeryDeepNesting(t *testing.T) {
	t.Parallel()
	inner := render.Text("leaf")
	for i := range 100 {
		inner = ui.Container(ui.ContainerConfig{ID: fmt.Sprintf("nest-%d", i)}, inner)
	}
	mustContain(t, inner, "leaf")
	for i := range 100 {
		mustContain(t, inner, fmt.Sprintf("nest-%d", i))
	}
}

func TestBanner_TitleXSS(t *testing.T) {
	t.Parallel()
	h := ui.Banner(ui.BannerConfig{Title: `<script>alert('banner-title')</script>`})
	mustNotContain(t, h, "<script>alert('banner-title')</script>")
	mustContain(t, h, "&lt;script&gt;")
}

func TestBanner_MessageXSS(t *testing.T) {
	t.Parallel()
	mustNotContain(t, ui.Banner(ui.BannerConfig{Title: "Notice", Body: `<script>alert('banner-body')</script>`}), "<script>alert('banner-body')</script>")
}

func TestBanner_ActionLinkXSS(t *testing.T) {
	t.Parallel()
	action := ui.Link(ui.LinkConfig{Href: "javascript:alert(1)", Text: "<script>Click</script>"})
	output := ui.Banner(ui.BannerConfig{Title: "Info", Action: action})
	mustNotContain(t, output, "javascript:", "<script>")
	mustContain(t, output, string(action))
}

func TestBanner_ClassInjection(t *testing.T) {
	t.Parallel()
	mustNotContain(t, ui.Banner(ui.BannerConfig{Title: "Info", Class: `"><script>alert('banner-class')</script><div x="`}), `<script>alert('banner-class')</script>`)
}

func TestBanner_VariantHandling(t *testing.T) {
	t.Parallel()
	mustPanicSub(t, "unknown Variant", func() {
		ui.Banner(ui.BannerConfig{Title: "X", Variant: ui.BannerVariant("<script>alert('var')</script>")})
	})
}

func TestToolbar_ButtonXSS(t *testing.T) {
	t.Parallel()
	button := ui.Button(ui.ButtonConfig{Label: `<script>alert(1)</script>`})
	output := ui.Toolbar(ui.ToolbarConfig{Label: "Actions", Groups: []ui.ToolbarGroup{{Children: []render.HTML{button}}}})
	mustNotContain(t, output, "<script>")
	mustContain(t, output, string(button))
}

func TestDivider_ClassInjection(t *testing.T) {
	t.Parallel()
	mustNotContain(t, ui.Divider(ui.DividerConfig{Class: `"><script>alert('divider-class')</script><span x="`}), `<script>alert('divider-class')</script>`)
}

func TestIcon_NameInjection(t *testing.T) {
	t.Parallel()
	mustEq(t, string(ui.Icon("../../etc/passwd", ui.IconConfig{})), "")
}

func TestImage_SrcJavaScript(t *testing.T) {
	t.Parallel()
	mustNotContain(t, ui.OptimizedImage(ui.OptimizedImageConfig{Src: "javascript:alert('img-xss')", Alt: "test", Width: 100, Height: 100}), "javascript:")
}

func TestImage_AltXSS(t *testing.T) {
	t.Parallel()
	h := ui.OptimizedImage(ui.OptimizedImageConfig{Src: "https://example.com/img.png", Alt: `<script>alert('img-alt')</script>`, Width: 100, Height: 100})
	mustNotContain(t, h, `<script>alert('img-alt')</script>`)
	mustContain(t, h, "&lt;script&gt;")
}

func TestImage_ClassInjection(t *testing.T) {
	t.Parallel()
	mustNotContain(t, ui.OptimizedImage(ui.OptimizedImageConfig{Src: "https://example.com/img.png", Alt: "safe", Class: `"><script>alert('img-class')</script><span x="`, Width: 100, Height: 100}), `<script>alert('img-class')</script>`)
}

func TestCopyButton_TextXSS(t *testing.T) {
	t.Parallel()
	h := ui.CopyButton(ui.CopyButtonConfig{Target: "#code", Label: `<script>alert('copy-xss')</script>`})
	mustNotContain(t, h, "<script>alert('copy-xss')</script>")
	mustContain(t, h, "&lt;script&gt;")
}

func TestBackToTop_ClassInjection(t *testing.T) {
	t.Parallel()
	mustNotContain(t, ui.BackToTop(ui.BackToTopConfig{Class: `"><script>alert('btt-class')</script><span x="`}), `<script>alert('btt-class')</script>`)
}

func TestTooltip_ContentXSS(t *testing.T) {
	t.Parallel()
	h := ui.Tooltip(ui.TooltipConfig{Text: `<script>alert('tooltip-xss')</script>`}, render.HTML(`<button>Hover</button>`))
	mustNotContain(t, h, "<script>alert('tooltip-xss')</script>")
	mustContain(t, h, "&lt;script&gt;")
}

func TestToggle_LabelXSS(t *testing.T) {
	t.Parallel()
	h := ui.Checkbox(ui.ToggleConfig{Name: "agree", Label: `<script>alert('toggle-xss')</script>`})
	mustNotContain(t, h, "<script>alert('toggle-xss')</script>")
	mustContain(t, h, "&lt;script&gt;")
}

func TestLayout_ClassInjection(t *testing.T) {
	t.Parallel()
	mustNotContain(t, ui.Stack(ui.StackConfig{Class: `"><script>alert('layout-class')</script><span x="`}, render.Text("child")), `<script>alert('layout-class')</script>`)
}

func extractSortHref(t *testing.T, h string) string {
	t.Helper()
	const needle = `<a class="fui-data-table__sort" href="`
	i := strings.Index(h, needle)
	fatalIf(t, i < 0, "SECURITY: no sort anchor in: %s", truncate(h, 300))
	rest := h[i+len(needle):]
	return rest[:strings.IndexByte(rest, '"')]
}

func TestDataTable_QueryCarrySurvivesSortHref(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, search string }{
		{"amp", "a&b"}, {"percent", "50% off"}, {"utf8", "café"}, {"quote", `say "hi"`}, {"plus", "a+b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := string(ui.DataTableRows(ui.DataTableConfig{Query: url.Values{"q": {tc.search}, "page": {"3"}, "sort": {"old"}, "dir": {"desc"}}}, []ui.Column{{Key: "title", Header: "Title", Sortable: true}}, []ui.Row{{Cells: map[string]render.HTML{"title": render.Text("x")}}}))
			href := strings.ReplaceAll(extractSortHref(t, h), "&amp;", "&")
			checkQueryCarryHref(t, href, tc.search)
		})
	}
}

func checkQueryCarryHref(t *testing.T, href, search string) {
	t.Helper()
	got, err := url.ParseQuery(strings.TrimPrefix(href, "?"))
	fatalIf(t, err != nil, "href %q does not parse: %v", href, err)
	failIf(t, got.Get("q") != search || got.Get("page") != "3" || len(got["sort"]) != 1 || got.Get("sort") != "title" || len(got["dir"]) != 1 || got.Get("dir") != "asc", "query carry mismatch for %q: %v (href %s)", search, got, href)
}

func TestDataTable_ControlBytesInQueryCarry(t *testing.T) {
	t.Parallel()
	h := string(ui.DataTableRows(ui.DataTableConfig{Query: url.Values{"q": {"ev\r\nSet-Cookie: pwn=1\r\n\x00tail"}}}, []ui.Column{{Key: "title", Header: "Title", Sortable: true}}, []ui.Row{{Cells: map[string]render.HTML{"title": render.Text("x")}}}))
	href := extractSortHref(t, h)
	mustNotContain(t, render.HTML(href), "%0D", "%0A", "%00", "\r", "\n", "\x00")
	mustContain(t, render.HTML(href), "q=evSet-Cookie%3A+pwn%3D1tail")
}

// ─── Toast, Caller links, RPC, Charts, Gallery, MenuAction, Widgets ──────────

func toastCtlRawByte(s string) int {
	for i, b := range s {
		if b < 0x20 || b == 0x7f {
			return i
		}
	}
	return -1
}

func assertToastHeaderClean(t *testing.T, raw string, bad byte) {
	t.Helper()
	fatalIf(t, raw == "", "X-Gofastr-Toast empty after AddToast calls")
	if i := toastCtlRawByte(raw); i >= 0 {
		t.Errorf("SECURITY: header carries raw control byte 0x%02x: %q", raw[i], raw)
	}
	var list []map[string]any
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		t.Fatalf("accumulated header is not valid JSON: %v (%q)", err, raw)
	}
	saved := false
	for _, e := range list {
		title, _ := e["title"].(string)
		saved = saved || title == "Saved"
		mustTrue(t, strings.IndexByte(title, bad) < 0, "SECURITY: control byte 0x%02x survived into title %q", bad, title)
	}
	mustTrue(t, saved, "SECURITY: clean toast lost alongside poisoned entry: %q", raw)
}

func TestToastCtlBytesDropped(t *testing.T) {
	for _, tc := range []struct {
		name, title string
		bad         byte
	}{
		{"DEL", "Bad \x7f title", 0x7f},
		{"VT", "Bad \x0b title", 0x0b},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			ui.AddToast(rec, ui.ToastTrigger{Title: "Saved"})
			ui.AddToast(rec, ui.ToastTrigger{Title: tc.title})
			assertToastHeaderClean(t, rec.Header().Get("X-Gofastr-Toast"), tc.bad)
		})
	}
}

func TestToastReparseDropsControlByteEntries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, raw string }{
		{"array", `[{"variant":"info","title":"Bad \u000b title"}]`},
		{"single-object", `{"variant":"info","title":"Bad \u007f title"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			rec.Header().Set("X-Gofastr-Toast", tc.raw)
			ui.AddToast(rec, ui.ToastTrigger{Title: "Saved"})
			got := rec.Header().Get("X-Gofastr-Toast")
			if i := toastCtlRawByte(got); i >= 0 {
				t.Errorf("SECURITY: re-marshalled header carries raw control byte 0x%02x: %q", got[i], got)
			}
			var list []map[string]any
			if err := json.Unmarshal([]byte(got), &list); err != nil || len(list) != 1 || list[0]["title"] != "Saved" {
				t.Errorf("SECURITY: want only clean Saved toast, got %q (%v)", got, err)
			}
		})
	}
}

func TestToastActionCtlBytesDropped(t *testing.T) {
	t.Parallel()
	undo := func(label, back string) *interactive.ToastAction {
		return interactive.NewToastAction(label, interactive.Post("/api/notes/_bulk").WithBody(`{}`).OnSuccess(interactive.Navigate(back)))
	}
	for name, a := range map[string]*interactive.ToastAction{
		"label": undo("Un\x7fdo", "/notes"),
		"attr":  undo("Undo", "/notes\x0b"),
		"key":   {Label: "Undo", Attrs: map[string]string{"data-cui-rpc": "/x", "data-cui-rpc-\x7f": "y"}},
	} {
		rec := httptest.NewRecorder()
		ui.AddToast(rec, ui.ToastTrigger{Title: "Saved"})
		ui.AddToast(rec, ui.ToastTrigger{Title: "Deleted", Action: a})
		raw := rec.Header().Get("X-Gofastr-Toast")
		if i := toastCtlRawByte(raw); i >= 0 {
			t.Errorf("SECURITY: %s: raw control byte 0x%02x: %q", name, raw[i], raw)
		}
		var list []ui.ToastTrigger
		if err := json.Unmarshal([]byte(raw), &list); err != nil || len(list) != 1 || list[0].Title != "Saved" {
			t.Errorf("SECURITY: %s: want only clean toast, got %q (%v)", name, raw, err)
		}
		rec = httptest.NewRecorder()
		enc, err := json.Marshal([]ui.ToastTrigger{{Title: "Deleted", Action: a}})
		mustNoErr(t, err)
		rec.Header().Set("X-Gofastr-Toast", string(enc))
		ui.AddToast(rec, ui.ToastTrigger{Title: "Saved"})
		mustNotContainS(t, rec.Header().Get("X-Gofastr-Toast"), "Deleted")
	}
}

func callerLinks(href string) render.HTML {
	return ui.ColumnPicker(ui.ColumnPickerConfig{
		ID: "columns", Label: "Columns", ResetHref: href, ResetLabel: "Reset",
		Columns: []ui.ColumnChoice{{Label: "Title", Shown: true, ToggleHref: href, UpHref: href, DownHref: href}},
	}) + ui.ActionList(ui.ActionListConfig{Items: []ui.ActionListItem{{Label: "Open", Href: href}}}) +
		ui.SegmentedLinks(ui.SegmentedLinksConfig{Label: "Layout", Items: []ui.SegmentLink{{Text: "Table", Href: href, Current: true}}})
}

func TestCallerLinksRefuseUnsafeURLs(t *testing.T) {
	t.Parallel()
	for _, href := range []string{"javascript:alert(1)", "JaVaScRiPt:alert(2)", "data:text/html,unsafe", "vbscript:unsafe", "//evil.example/x", "/\\evil.example/x", "/path\x00", "/path%0aunsafe"} {
		t.Run(href, func(t *testing.T) {
			markup := string(callerLinks(href))
			if strings.Contains(markup, "href=") || strings.Count(markup, `aria-disabled="true"`) != 6 {
				t.Fatalf("refused URL %q did not disable all 6 controls:\n%s", href, markup)
			}
		})
	}
	for _, href := range []string{"/columns?shown=title", "?view=table", "#details", "https://example.com/path", "mailto:help@example.com", "tel:+15551234567"} {
		mustEq(t, strings.Count(string(callerLinks(href)), `href="`+href+`"`), 6)
	}
}

func TestCallerLinksDisableUnsafeInBrowser(t *testing.T) {
	chromedptest.Parallel(t)
	server := themeTestPageWithHead(t, "", string(callerLinks("javascript:alert(1)")))
	ctx := moduleTestCtxURL(t, server.URL)
	if !evalBool(t, ctx, `(() => {
		const controls = document.querySelectorAll('.fui-colpick__toggle,.fui-colpick__move,.fui-colpick__reset,.fui-action-list__item,.fui-seglinks__item');
		return controls.length === 6 && [...controls].every(c => c.tagName === 'SPAN' && c.getAttribute('aria-disabled') === 'true' && !c.hasAttribute('href'));
	})()`) {
		t.Fatal("unsafe caller links remain navigable")
	}
}

func rpcPathControls(path string) map[string]func() render.HTML {
	return map[string]func() render.HTML{
		"clear": func() render.HTML {
			return ui.FilterChipBar(ui.FilterChipBarConfig{ClearAllPath: path, Filters: []ui.FilterChip{{Label: "Open", DismissPath: "/dismiss"}}})
		},
		"segment": func() render.HTML {
			return ui.SegmentedControl(ui.SegmentedControlConfig{Name: "view", RPCPath: path, Options: []ui.SegmentedOption{{Label: "Table", Value: "table"}, {Label: "Cards", Value: "cards"}}})
		},
	}
}

func TestRPCControlsRefuseUnsafePaths(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"javascript:alert(1)", "//evil.example/x", "/\\evil.example/x", "https://evil.example/x", "relative", "/path\nnext", "/path%0Dnext"} {
		for name, draw := range rpcPathControls(path) {
			t.Run(name+path, func(t *testing.T) { mustPanicSub(t, "same-origin", func() { draw() }) })
		}
	}
	for _, draw := range rpcPathControls("/filters?state=open") {
		mustContain(t, draw(), `data-cui-rpc="/filters?state=open"`)
	}
}

func TestRPCControlsKeepNativePaths(t *testing.T) {
	chromedptest.Parallel(t)
	server := themeTestPageWithHead(t, "", string(rpcPathControls("/filters?state=open")["clear"]()))
	ctx := moduleTestCtxURL(t, server.URL)
	var href, endpoint string
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`document.querySelector('.fui-filter-bar__clear').getAttribute('href')`, &href),
		chromedptest.EvalInto(`document.querySelector('.fui-filter-bar__clear').getAttribute('data-cui-rpc')`, &endpoint),
	)
	fatalIf(t, href != "/filters?state=open" || endpoint != href, "native and RPC destinations diverge: %q, %q", href, endpoint)
}

func TestChartConfigStringsEscaped(t *testing.T) {
	t.Parallel()
	const colorAttack, idAttack, classAttack = `red" onload="alert(1)`, `x"><script>alert(1)</script>`, `x" onload="alert(1)`
	cases := []struct {
		name string
		html render.HTML
	}{
		{"pie", ui.PieChart(ui.PieChartConfig{ID: idAttack, LabelledBy: idAttack, Class: classAttack, Slices: []ui.PieSlice{{Value: 1, Color: colorAttack}}})},
		{"bar", ui.BarChart(ui.BarChartConfig{ID: idAttack, LabelledBy: idAttack, Class: classAttack, Bars: []ui.BarChartBar{{Label: "a", Value: 1, Color: colorAttack}}})},
		{"line", ui.LineChart(ui.LineChartConfig{ID: idAttack, LabelledBy: idAttack, Class: classAttack, Series: []ui.LineSeries{{Name: "s", Values: []float64{1, 2, 3}, Color: colorAttack, Area: true}}})},
		{"sparkline", ui.Sparkline(ui.SparklineConfig{Values: []float64{1, 2, 3}, ID: idAttack, LabelledBy: idAttack, Class: idAttack})},
		{"gauge", ui.Gauge(ui.GaugeConfig{Label: idAttack, ValueText: idAttack, ID: idAttack, Class: classAttack, Value: 1})},
		{"scatter", ui.ScatterChart(ui.ScatterChartConfig{Series: []ui.ScatterSeries{{Name: idAttack, Color: colorAttack, Points: []ui.ScatterPoint{{X: 1, Y: 2, Label: idAttack}}}}, XLabel: idAttack, YLabel: idAttack, ShowLegend: true, ID: idAttack, LabelledBy: idAttack, Class: classAttack})},
		{"heatmap", ui.Heatmap(ui.HeatmapConfig{Rows: []string{idAttack}, Cols: []string{idAttack}, Values: [][]float64{{1}}, Format: func(float64) string { return idAttack }, Color: colorAttack, ShowLegend: true, ID: idAttack, LabelledBy: idAttack, Class: classAttack})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mustNotContain(t, tc.html, `onload="alert(1)"`, `<script>alert(1)</script>`, `"><script`)
		})
	}
	t.Run("happy-path-palette-color", func(t *testing.T) {
		h := ui.PieChart(ui.PieChartConfig{Slices: []ui.PieSlice{{Value: 1, Color: "primary"}}})
		mustClass(t, string(h), "fui-pie-chart__slice--primary")
	})
}

func assertNoDangerHref(t *testing.T, out render.HTML) {
	t.Helper()
	mustNotContain(t, render.HTML(strings.ToLower(string(out))), "javascript:", "vbscript:", "data:text/html")
	mustNotContain(t, out, `href="//evil.example`)
}

func TestGalleryDropsDangerousHref(t *testing.T) {
	t.Parallel()
	dangerous := []string{"javascript:alert(document.cookie)", "data:text/html,<script>alert(1)</script>", "vbscript:MsgBox(1)", "//evil.example/x"}
	t.Run("default-src-branch", func(t *testing.T) {
		for _, p := range dangerous {
			assertNoDangerHref(t, ui.Gallery(ui.GalleryConfig{Items: []ui.GalleryItem{{Src: p, Alt: "x"}}}))
		}
	})
	t.Run("hreffn-branch", func(t *testing.T) {
		for _, p := range dangerous {
			assertNoDangerHref(t, ui.Gallery(ui.GalleryConfig{HrefFn: func(int, ui.GalleryItem) string { return p }, Items: []ui.GalleryItem{{Src: "/safe.png", Alt: "x"}}}))
		}
	})
	t.Run("safe-href-passes", func(t *testing.T) {
		mustContain(t, ui.Gallery(ui.GalleryConfig{Items: []ui.GalleryItem{{Src: "/full.jpg", Alt: "x"}}}), `href="/full.jpg"`)
	})
}

func TestGalleryRefusedSrcGetsNoNewTab(t *testing.T) {
	t.Parallel()
	got := string(ui.Gallery(ui.GalleryConfig{Items: []ui.GalleryItem{{Src: "javascript:alert(1)", Alt: "bad"}, {Src: "/ok.png", Alt: "good"}}}))
	bad, _, ok := strings.Cut(got, `</li>`)
	if !ok || !strings.Contains(bad, `alt="bad"`) {
		t.Fatalf("first item missing:\n%s", got)
	}
	mustNotContain(t, render.HTML(bad), `target="_blank"`)
	mustContain(t, render.HTML(got), `href="/ok.png" rel="noopener" target="_blank"`)
}

func TestMenuFormActionScheme(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"javascript:alert(1)", "vbscript:msgbox(1)", "data:text/html,<script>alert(1)</script>", "//evil.com/x"} {
		t.Run(action, func(t *testing.T) {
			h := ui.Menu(ui.MenuConfig{Label: "m", Items: []ui.MenuItem{{Label: "stop", Action: &ui.MenuAction{Path: action, Unsafe: true}}}})
			mustNotContain(t, h, action)
			if scheme := schemeOf(action); scheme != "" {
				mustNotContain(t, h, scheme+":")
			}
		})
	}
	mustContain(t, ui.Menu(ui.MenuConfig{Label: "m", Items: []ui.MenuItem{{Label: "go", Action: &ui.MenuAction{Path: "/go", Unsafe: true}}}}), `action="/go"`)
}

func TestMenuConfirmOnActionRow(t *testing.T) {
	t.Parallel()
	mustContain(t, ui.Menu(ui.MenuConfig{Label: "m", Items: []ui.MenuItem{{Label: "del", Confirm: "Really delete?", Action: &ui.MenuAction{Path: "/go", Unsafe: true}}}}), `data-cui-confirm="Really delete?"`)
}

func TestNumberInputOneSidedBoundBadRange(t *testing.T) {
	t.Parallel()
	t.Run("min-only-fabricates-empty-range", func(t *testing.T) {
		h := ui.NumberInput(ui.NumberInputConfig{Name: "n", Label: "N", Min: 1, Value: 5})
		mustNotContain(t, h, `max="0"`)
		mustContain(t, h, `min="1"`)
	})
	t.Run("max-only-keeps-the-documented-zero-floor", func(t *testing.T) {
		mustContain(t, ui.NumberInput(ui.NumberInputConfig{Name: "n", Label: "N", Max: 10, Value: 2}), `min="0"`, `max="10"`)
	})
	t.Run("explicit-negative-min-is-honoured", func(t *testing.T) {
		mustContain(t, ui.NumberInput(ui.NumberInputConfig{Name: "n", Label: "N", Min: -2, Max: 10, Value: -1}), `min="-2"`, `max="10"`)
	})
}

func TestNumberFieldPointerBoundsOneSided(t *testing.T) {
	t.Parallel()
	min, max := 1.5, 10.0
	hMin := ui.NumberField(ui.NumberFieldConfig{Name: "n", Label: "N", Min: &min})
	mustContain(t, hMin, `min="1.5"`)
	mustNotContain(t, hMin, `max="`)
	hMax := ui.NumberField(ui.NumberFieldConfig{Name: "n", Label: "N", Max: &max})
	mustContain(t, hMax, `max="10"`)
	mustNotContain(t, hMax, `min="`)
}

func TestTagInputMaxLengthSkipsSSRValues(t *testing.T) {
	t.Parallel()
	h := ui.TagInput(ui.TagInputConfig{Name: "tags", Label: "Tags", MaxLength: 5, Values: []string{"aaaaaaaaaa", "ok"}})
	re := regexp.MustCompile(`class="ui-tag-input__hidden"[^>]*value="([^"]*)"`)
	for _, m := range re.FindAllStringSubmatch(string(h), -1) {
		if got := len(strings.ReplaceAll(strings.ReplaceAll(m[1], "&amp;", "&"), "&quot;", `"`)); got > 5 {
			t.Errorf("hidden tag value %q is %d chars (max 5)", m[1], got)
		}
	}
	mustContain(t, h, `value="ok"`)
}

const labelPayload = `"><img src=x onerror=alert(1)>`
const valuePayload = `"><script>alert(1)</script>`

func TestWidgetLabelsEscapeMarkupPayload(t *testing.T) {
	t.Parallel()
	for _, s := range []struct {
		name   string
		render func() render.HTML
	}{
		{"tabs-label", func() render.HTML {
			return ui.Tabs(ui.TabsConfig{SignalName: "t", Tabs: []ui.TabItem{{Label: labelPayload, Content: render.Text("c")}}})
		}},
		{"carousel-slide-label", func() render.HTML {
			return ui.Carousel(ui.CarouselConfig{Label: "L", Slides: []ui.CarouselSlide{{Label: labelPayload, Content: render.Text("c")}}})
		}},
		{"progresssteps-label", func() render.HTML {
			return ui.ProgressSteps(ui.ProgressStepsConfig{Steps: []ui.ProgressStep{{Label: labelPayload, Hint: labelPayload}}})
		}},
		{"stepwizard-heading", func() render.HTML {
			return ui.StepWizard(ui.StepWizardConfig{Action: "/w", Steps: []ui.StepWizardStep{{Heading: labelPayload}}})
		}},
		{"anchoredrail-text", func() render.HTML {
			return ui.AnchoredRail(ui.AnchoredRailConfig{Label: "L", Items: []ui.RailItem{{Anchor: "a", Text: labelPayload, Eyebrow: labelPayload}}})
		}},
		{"pollingindicator-label", func() render.HTML { return ui.PollingIndicator(ui.PollingIndicatorConfig{Label: labelPayload}) }},
		{"panehost-label", func() render.HTML {
			return ui.PaneHost(ui.PaneHostConfig{Primary: render.Text("p"), Secondary: render.Text("s"), SecondaryOpen: true, SecondaryLabel: labelPayload})
		}},
		{"collapsible-summary", func() render.HTML {
			return ui.Collapsible(ui.CollapsibleConfig{Summary: labelPayload}, render.Text("b"))
		}},
	} {
		t.Run(s.name, func(t *testing.T) {
			h := s.render()
			mustNotContain(t, h, labelPayload, `<img src=x`)
			mustContain(t, h, "&lt;img")
		})
	}
}

func TestRoundTripValuesEscapeAttrPayload(t *testing.T) {
	t.Parallel()
	for _, s := range []struct {
		name   string
		render func() render.HTML
	}{
		{"taginput-hidden-values", func() render.HTML {
			return ui.TagInput(ui.TagInputConfig{Name: "tags", Label: "Tags", Values: []string{valuePayload, "plain"}})
		}},
		{"textfield-value", func() render.HTML {
			return ui.TextField(ui.TextFieldConfig{Name: "q", Label: "Q", Value: valuePayload})
		}},
		{"select-option-value", func() render.HTML {
			return ui.Select(ui.SelectConfig{Name: "status", Label: "Status", Options: []ui.SelectOption{{Value: valuePayload, Text: valuePayload, Selected: true}}})
		}},
	} {
		t.Run(s.name, func(t *testing.T) {
			h := s.render()
			mustNotContain(t, h, valuePayload, `value=""><script`, `"><script>alert`, "<script>")
			mustContain(t, h, "&lt;script&gt;")
		})
	}
}

func TestCounterSignalAttrsEscapePayload(t *testing.T) {
	t.Parallel()
	h := ui.Counter(ui.CounterConfig{SignalName: `c" onclick="alert(1)`, Step: 3})
	mustNotContain(t, h, ` onclick="alert`)
	if n := strings.Count(string(h), `c&quot; onclick=&quot;alert(1)`); n != 3 {
		t.Errorf("escaped signal name in %d/3 slots:\n%s", n, h)
	}
}

func TestTabsPanelCapPanicsBeyondMax(t *testing.T) {
	t.Parallel()
	makeTabs := func(n int) []ui.TabItem {
		tabs := make([]ui.TabItem, n)
		for i := range tabs {
			tabs[i] = ui.TabItem{Label: "T", Content: render.Text("c")}
		}
		return tabs
	}
	mustPanic(t, "more than tabsMaxPanels", func() { _ = ui.Tabs(ui.TabsConfig{SignalName: "t", Tabs: makeTabs(25)}) })
	mustContain(t, ui.Tabs(ui.TabsConfig{SignalName: "t", Tabs: makeTabs(24)}), `data-cui-tab-index="23"`)
}

func TestRepeaterNegativeMinItemsNoBlowup(t *testing.T) {
	t.Parallel()
	mustPanic(t, "negative MinItems refused", func() {
		ui.Repeater(ui.RepeaterConfig{Name: "rows", MinItems: -1000, Template: func(int) render.HTML { return render.Text("t") }})
	})
}

func TestRepeaterNegativeMinItemsDropped(t *testing.T) {
	t.Parallel()
	h := ui.Repeater(ui.RepeaterConfig{Name: "rows", MinItems: 0, Template: func(int) render.HTML { return render.Text("t") }})
	mustEq(t, strings.Count(string(h), `class="fui-repeater__item"`), 1)
	mustNotContain(t, h, `data-min-items`)
}

func TestCarouselVisiblePerViewClamped(t *testing.T) {
	t.Parallel()
	for in, want := range map[int]string{99: "8", -3: "1", 0: "1"} {
		h := string(ui.Carousel(ui.CarouselConfig{Label: "L", VisiblePerView: in, Slides: []ui.CarouselSlide{{Content: render.Text("s")}}}))
		mustClass(t, h, "fui-carousel--cols-"+want)
	}
}

func TestSlugDerivedIDsCollideOnRepeat(t *testing.T) {
	t.Parallel()
	sections := string(ui.Section(ui.SectionConfig{Heading: "Overview"}, render.Text("a"))) +
		string(ui.Section(ui.SectionConfig{Heading: "Overview", ID: "overview-2"}, render.Text("b")))
	filter := string(ui.FilterToolbar(ui.FilterToolbarConfig{
		Action: "/list",
		Facets: []ui.Facet{{Name: "color", Label: "Color", Kind: ui.FacetPills, Options: []ui.FacetOption{{Value: "Red Car", Label: "x"}, {Value: "red car", Label: "x"}}}},
	}))
	for _, s := range []struct{ name, id, page string }{
		{"section-explicit-id", "overview", sections},
		{"section-heading-explicit-id", "overview-2-title", sections},
		{"filtertoolbar-pill", "filter-color-red-car-x", filter},
	} {
		t.Run(s.name, func(t *testing.T) { mustEq(t, strings.Count(s.page, fmt.Sprintf("id=%q", s.id)), 1) })
	}
}

func extractFirstID(t *testing.T, htmlStr, prefix string) string {
	t.Helper()
	m := regexp.MustCompile(`id="(` + regexp.QuoteMeta(prefix) + `[^"]*)"`).FindStringSubmatch(htmlStr)
	fatalIf(t, m == nil, "no id with prefix %q found", prefix)
	return m[1]
}

func TestAutoIDUniqueAcrossConcurrent(t *testing.T) {
	t.Parallel()
	const goroutines, perG = 32, 4
	carouselIDs, repeaterIDs := make([][]string, goroutines), make([][]string, goroutines)
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			cs, rs := make([]string, 0, perG), make([]string, 0, perG)
			for range perG {
				cs = append(cs, extractFirstID(t, string(ui.Carousel(ui.CarouselConfig{Label: "L", Slides: []ui.CarouselSlide{{Content: render.Text("s")}}})), `ui-carousel-`))
				rs = append(rs, extractFirstID(t, string(ui.Repeater(ui.RepeaterConfig{Name: "tags", Template: func(int) render.HTML { return render.Text("t") }, MinItems: 1})), `rep-`))
			}
			carouselIDs[g], repeaterIDs[g] = cs, rs
		}(g)
	}
	wg.Wait()
	seen := make(map[string]bool)
	for _, ids := range append(carouselIDs, repeaterIDs...) {
		for _, id := range ids {
			mustTrue(t, !seen[id], "SECURITY: autoID collision: %q", id)
			seen[id] = true
		}
	}
}

func TestOwnedAttrsWinOverExtraAttrsFold(t *testing.T) {
	t.Parallel()
	for _, s := range []struct {
		name               string
		render             func(map[string]string) render.HTML
		ownedKey, ownedVal string
	}{
		{"tabs-data-active", func(ex map[string]string) render.HTML {
			return ui.Tabs(ui.TabsConfig{SignalName: "t", ExtraAttrs: ex, Tabs: []ui.TabItem{{Label: "A", Content: render.Text("a")}}})
		}, `data-active`, `data-active="0"`},
		{"toc-target", func(ex map[string]string) render.HTML {
			return ui.TableOfContents(ui.TOCConfig{Target: "main", ExtraAttrs: ex, Items: []ui.TOCItem{{ID: "a", Label: "A"}}})
		}, `data-hui-toc`, `data-hui-toc="" data-hui-toc-target="main"`},
		{"carousel-arialabel", func(ex map[string]string) render.HTML {
			return ui.Carousel(ui.CarouselConfig{Label: "Slideshow", ExtraAttrs: ex, Slides: []ui.CarouselSlide{{Content: render.Text("s")}}})
		}, `aria-label`, `aria-label="Slideshow"`},
		{"polling-role", func(ex map[string]string) render.HTML {
			return ui.PollingIndicator(ui.PollingIndicatorConfig{ExtraAttrs: ex})
		}, `role`, `role="status"`},
		{"formrepeater-arialive", func(ex map[string]string) render.HTML {
			return ui.FormRepeater(ui.FormRepeaterConfig{Name: "rows", ExtraAttrs: ex})
		}, `role`, `data-hui-repeater-status="" role="status"`},
		{"stepwizard-action", func(ex map[string]string) render.HTML {
			return ui.StepWizard(ui.StepWizardConfig{Action: "/wiz", ExtraAttrs: ex, Steps: []ui.StepWizardStep{{Heading: "H"}}})
		}, `action`, `action="/wiz"`},
		{"select-name", func(ex map[string]string) render.HTML {
			return ui.Select(ui.SelectConfig{Name: "country", Label: "Country", ExtraAttrs: ex, Options: []ui.SelectOption{{Value: "se", Text: "SE"}}})
		}, `name`, `name="country"`},
		{"numberinput-value", func(ex map[string]string) render.HTML {
			return ui.NumberInput(ui.NumberInputConfig{Name: "qty", Label: "Qty", Value: 7, ExtraAttrs: ex})
		}, `value`, `value="7"`},
		{"taginput-wiring", func(ex map[string]string) render.HTML {
			return ui.TagInput(ui.TagInputConfig{Name: "tags", Label: "Tags", ExtraAttrs: ex})
		}, `data-hui-tag-input`, `data-hui-tag-input="tags"`},
		{"panehost-marker", func(ex map[string]string) render.HTML {
			return ui.PaneHost(ui.PaneHostConfig{Primary: render.Text("p"), ExtraAttrs: ex})
		}, `data-hui-panehost`, `data-hui-panehost=""`},
	} {
		t.Run(s.name, func(t *testing.T) {
			extras := map[string]string{
				s.ownedKey: "SMUGGLED", strings.ToUpper(s.ownedKey): "SMUGGLED-UPPER",
				strings.ToUpper(s.ownedKey[:1]) + s.ownedKey[1:]: "SMUGGLED-CAP", "onclick": "alert(1)",
			}
			h := s.render(extras)
			mustNotContain(t, h, "SMUGGLED", `onclick=`, `ONCLICK=`)
			mustContain(t, h, s.ownedVal)
		})
	}
}

func TestInlineJSONStashResistsScriptClose(t *testing.T) {
	t.Parallel()
	evil := `</script><script>alert(1)</script><!--<script>`
	tabs := ui.Tabs(ui.TabsConfig{
		SignalName: "t", VacateHidden: true,
		Tabs: []ui.TabItem{{Label: "A", Content: render.Text("alpha")}, {Label: "B", Content: render.HTML(evil)}},
	})
	t.Run("tabs-vacate-stash", func(t *testing.T) {
		mustNotContain(t, tabs, `</script><script>`, `<!--`)
		if !strings.Contains(string(tabs), `\u003c`) && !strings.Contains(string(tabs), `<\/`) {
			t.Errorf("expected stash content to be JSON-escaped:\n%s", tabs)
		}
	})
}

var tokClassAttrRe = regexp.MustCompile(`class="([^"]*)"`)

func classTokenPresent(h, tok string) bool {
	return classTokenIndex(h, tok) >= 0
}

func classTokenIndex(h, tok string) int {
	for _, m := range tokClassAttrRe.FindAllStringSubmatchIndex(h, -1) {
		if slices.Contains(strings.Fields(h[m[2]:m[3]]), tok) {
			return m[0]
		}
	}
	return -1
}

func mustContainS(t *testing.T, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			t.Errorf("expected output to contain %q\ngot: %s", sub, truncate(s, 400))
		}
	}
}

func mustNotContainS(t *testing.T, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			t.Errorf("unexpected substring %q\nHTML: %s", sub, truncate(s, 400))
		}
	}
}

func mustContain(t *testing.T, h render.HTML, subs ...string) {
	t.Helper()
	mustContainS(t, string(h), subs...)
}

func mustNotContain(t *testing.T, h render.HTML, subs ...string) {
	t.Helper()
	mustNotContainS(t, string(h), subs...)
}

func mustClass(t *testing.T, h string, toks ...string) {
	t.Helper()
	for _, tok := range toks {
		if !classTokenPresent(h, tok) {
			t.Errorf("expected class %q\ngot: %s", tok, truncate(h, 400))
		}
	}
}

func mustNotClass(t *testing.T, h string, toks ...string) {
	t.Helper()
	for _, tok := range toks {
		if classTokenPresent(h, tok) {
			t.Errorf("unexpected class %q\ngot: %s", tok, truncate(h, 400))
		}
	}
}

func mustPanic(t *testing.T, msg string, fn func()) {
	t.Helper()
	defer func() {
		if r := recover(); r == nil {
			t.Errorf("SECURITY: expected panic: %s", msg)
		}
	}()
	fn()
}

func mustPanicSub(t *testing.T, sub string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected panic containing %q, got none", sub)
		}
		if sub != "" && !strings.Contains(fmt.Sprint(r), sub) {
			t.Fatalf("panic %v does not contain %q", r, sub)
		}
	}()
	fn()
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

func extractAttr(htmlStr, attrName string) string {
	target := attrName + `="`
	idx := strings.Index(htmlStr, target)
	if idx < 0 {
		return ""
	}
	rest := htmlStr[idx+len(target):]
	end := strings.IndexByte(rest, '"')
	if end < 0 {
		return rest
	}
	return rest[:end]
}

func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func mustTrue(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf("assertion failed: "+format, args...)
	}
}

func failIf(t *testing.T, bad bool, format string, args ...any) {
	t.Helper()
	if bad {
		t.Errorf("check failed: "+format, args...)
	}
}

func fatalIf(t *testing.T, bad bool, format string, args ...any) {
	t.Helper()
	if bad {
		t.Fatalf("fatal check failed: "+format, args...)
	}
}

func mustCount(t *testing.T, s, sub string, want int) {
	t.Helper()
	if n := strings.Count(s, sub); n != want {
		t.Errorf("count(%q) = %d, want %d\ngot: %s", sub, n, want, truncate(s, 400))
	}
}

func mustEq[T comparable](t *testing.T, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("mismatch: got %#v, want %#v", got, want)
	}
}
