package interactive

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/searchmode"
)

func rawBtn(attrs map[string]string, label string) render.HTML {
	return render.Tag("button", attrs, render.Text(label))
}

func expectPanic(t *testing.T, msg string) {
	t.Helper()
	if r := recover(); r == nil {
		t.Fatalf("expected panic: %s", msg)
	}
}

func assertContainsAll(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
}

func assertSignalWrap(t *testing.T, name, attr, content string, got render.HTML) {
	t.Helper()
	s := string(got)
	if !strings.Contains(s, attr) || !strings.Contains(s, content) || strings.Contains(s, "data-cui-rpc") {
		t.Fatalf("%s mismatch (want %q & %q, no rpc): %s", name, attr, content, s)
	}
}

func TestOnClickEmitsRPCAttributes(t *testing.T) {
	s := string(OnClick(rawBtn(map[string]string{"class": "like-btn"}, "Like"), Post("/api/like")))
	assertContainsAll(t, s, `data-cui-rpc="/api/like"`, `data-cui-rpc-method="POST"`, "Like", `class="like-btn"`)
}

func TestOnClickWithSignal(t *testing.T) {
	assertContainsAll(t, string(OnClick(rawBtn(nil, "Vote"), Post("/api/vote").OnSuccess(SetSignal("count")))), `data-cui-rpc-signal="count"`)
}

func TestOnClickChainsMultipleEffects(t *testing.T) {
	s := string(OnClick(rawBtn(nil, "Save"), Post("/api/save").OnSuccess(SetSignal("result"), CloseWidget())))
	assertContainsAll(t, s, `data-cui-rpc-signal="result"`, `data-cui-rpc-close="true"`)
}

func TestOnClickOpenWidget(t *testing.T) {
	assertContainsAll(t, string(OnClick(rawBtn(nil, "Edit"), Post("/api/edit").OnSuccess(OpenWidget("edit-drawer")))), `data-cui-rpc-open="edit-drawer"`)
}

func TestOnSubmitForm(t *testing.T) {
	form := render.Tag("form", nil, render.Tag("input", map[string]string{"name": "title"}), rawBtn(nil, "Submit"))
	s := string(OnSubmit(form, Post("/api/posts").OnSuccess(SetSignal("post-result"), CloseWidget(), ResetForm())))
	assertContainsAll(t, s, `data-cui-rpc="/api/posts"`, `data-cui-rpc-signal="post-result"`, `data-cui-rpc-close="true"`, `data-cui-rpc-reset="true"`)
}

func TestNavigate(t *testing.T) {
	assertContainsAll(t, string(OnClick(rawBtn(nil, "Go"), Post("/api/action").OnSuccess(Navigate("/dashboard")))), `data-cui-rpc-navigate="/dashboard"`)
}

func TestHTTPMethods(t *testing.T) {
	for _, tt := range []struct {
		action Action
		method string
	}{
		{Get("/api/x"), "GET"}, {Post("/api/x"), "POST"}, {Put("/api/x"), "PUT"}, {Delete("/api/x"), "DELETE"}, {Patch("/api/x"), "PATCH"},
	} {
		if got := tt.action.attrs()["data-cui-rpc-method"]; got != tt.method {
			t.Errorf("%s: got method %q", tt.method, got)
		}
	}
}

func TestEmptyActionNoModification(t *testing.T) {
	h := render.Tag("div", nil, render.Text("static"))
	if got := wrapWithAction(h, Action{}); got != h {
		t.Errorf("empty action modified HTML:\n got: %s\nwant: %s", got, h)
	}
}

func TestAttrSafety(t *testing.T) {
	assertContainsAll(t, string(OnClick(rawBtn(nil, "Safe"), Post("/api/x").OnSuccess(SetSignal("sig1")))), `data-cui-rpc="/api/x"`)
}

func TestWrapEmptyHTML(t *testing.T) {
	if got := wrapWithAction(render.HTML(""), Post("/api/x")); got != "" {
		t.Errorf("empty input returned %q", got)
	}
}

func TestWrapTextNodeOnly(t *testing.T) {
	if got := wrapWithAction(render.Text("hello"), Post("/api/x")); got != "hello" {
		t.Errorf("text node modified: %q", got)
	}
}

func TestWrapGTInAttributeValue(t *testing.T) {
	s := string(wrapWithAction(rawBtn(map[string]string{"title": "1>2"}, "Click"), Post("/api/t")))
	assertContainsAll(t, s, `title="1&gt;2"`, `data-cui-rpc="/api/t"`, "Click")
}

func TestWrapRawHTMLGTInAttrValue(t *testing.T) {
	s := string(wrapWithAction(render.HTML(`<button title="1>2">Click</button>`), Post("/api/raw")))
	assertContainsAll(t, s, `data-cui-rpc="/api/raw"`, `data-cui-rpc-method="POST"`, `title="1>2"`, ">Click</button>")
}

func TestWrapSkipsSingleQuotedGT(t *testing.T) {
	if got := string(OnClick(render.HTML(`<button title='1>2'>Go</button>`), Post("/api/t"))); !strings.HasPrefix(got, `<button title='1>2' data-cui-rpc="/api/t"`) {
		t.Fatalf("attributes landed inside single-quoted value: %s", got)
	}
}

func TestInteractiveAttributesReachRootAfterComments(t *testing.T) {
	const button = render.HTML(`<!-- note --><button title="1>2">Save</button>`)
	if got := OnClick(button, Post("/api/save")); got != `<!-- note --><button title="1>2" data-cui-rpc="/api/save" data-cui-rpc-method="POST">Save</button>` {
		t.Errorf("OnClick = %s", got)
	}
	const input = render.HTML(`<!-- note --><input />`)
	if got := SetLocal(input, "filter", `a"&b`); got != render.HTML(`<!-- note --><input `+render.Attr("data-cui-signal-set", `filter:a"&b`)+` />`) {
		t.Errorf("SetLocal = %s", got)
	}
	if got := Dropdown(button, input); !strings.Contains(string(got), `<!-- note --><input data-cui-dropdown-panel="" hidden="" />`) {
		t.Errorf("Dropdown panel = %s", got)
	}
	if got := registry.AppendAttributes(input, map[string]string{"oninput": "ignored"}); got != input {
		t.Errorf("unsafe attribute not dropped: %s", got)
	}
}

func TestOnSuccessDerivationsKeepIndependentEffects(t *testing.T) {
	base := Post("/api/save").OnSuccess(OpenWidget("saved"))
	base.effects = append(make([]Effect, 0, 2), base.effects...)
	first := base.OnSuccess(SetSignal("first"))
	second := base.OnSuccess(SetSignal("second"))
	if first.Attrs()["data-cui-rpc-signal"] != "first" || second.Attrs()["data-cui-rpc-signal"] != "second" {
		t.Errorf("derivatives collided: %v vs %v", first.Attrs(), second.Attrs())
	}
	if _, ok := base.Attrs()["data-cui-rpc-signal"]; ok {
		t.Error("deriving actions changed the base")
	}
}

func TestWrapLeadingWhitespace(t *testing.T) {
	s := string(wrapWithAction(render.HTML("  <button>x</button>"), Post("/api/x")))
	if !strings.HasPrefix(s, "  <button") || !strings.Contains(s, `data-cui-rpc="/api/x"`) {
		t.Errorf("leading whitespace or attr lost: %s", s)
	}
}

func TestPathValidation(t *testing.T) {
	mustPanic(t, "must start with '/'", func() { Post("no-slash") })
}

func TestSetSignalValidation(t *testing.T) {
	mustPanic(t, "must not contain", func() { SetSignal(`bad"name`) })
}

func TestSetLocal(t *testing.T) {
	assertSignalWrap(t, "SetLocal", `data-cui-signal-set="tab:settings"`, "Set", SetLocal(rawBtn(nil, "Set"), "tab", "settings"))
}

func TestIncLocal(t *testing.T) {
	assertContainsAll(t, string(IncLocal(rawBtn(nil, "+"), "count", 1)), `data-cui-signal-inc="count"`)
}

func TestIncLocalWithDelta(t *testing.T) {
	assertContainsAll(t, string(IncLocal(rawBtn(nil, "-"), "count", -1)), `data-cui-signal-inc="count:-1"`)
}

func TestToggleLocal(t *testing.T) {
	assertSignalWrap(t, "ToggleLocal", `data-cui-signal-toggle="dark-mode"`, "Toggle", ToggleLocal(rawBtn(nil, "Toggle"), "dark-mode"))
}

func TestSetLocalOnEmptyHTML(t *testing.T) {
	if got := SetLocal(render.HTML(""), "x", "y"); got != "" {
		t.Fatalf("empty HTML changed: %q", got)
	}
}

func TestEditToggle(t *testing.T) {
	assertSignalWrap(t, "EditToggle", `data-cui-signal-toggle="editing"`, "Click to edit", EditToggle(render.Tag("span", nil, render.Text("Click to edit")), "editing"))
}

func TestCancelEdit(t *testing.T) {
	assertSignalWrap(t, "CancelEdit", `data-cui-signal-set="editing:false"`, "Cancel", CancelEdit(rawBtn(nil, "Cancel"), "editing"))
}

func TestRevealInjectsAttr(t *testing.T) {
	assertContainsAll(t, string(Reveal(render.Tag("div", nil, render.Text("hello")), "fade-up")), `data-cui-reveal="fade-up"`)
}

func TestRevealDefaultAnimation(t *testing.T) {
	assertContainsAll(t, string(Reveal(render.Tag("div", nil, render.Text("hello")), "")), `data-cui-reveal="fade-in"`)
}

func TestRevealPreservesContent(t *testing.T) {
	s := string(Reveal(render.Tag("div", map[string]string{"class": "card"}, render.Text("Content")), "slide-left"))
	assertContainsAll(t, s, "Content", `class="card"`)
}

func TestRevealStampsCompMarkerAndCSS(t *testing.T) {
	assertContainsAll(t, string(Reveal(render.Tag("div", nil, render.Text("x")), "fade-up")), `data-cui-comp="cui-reveal"`)
	assertContainsAll(t, revealStyle.Entry().CSSFor(style.Theme{}), `[data-cui-reveal].cui-hidden{opacity:0}`, `.cui-revealed{opacity:1`, `prefers-reduced-motion`)
}

func TestRevealLoadsCSSForStyledRoot(t *testing.T) {
	got := Reveal(render.HTML(`<section data-cui-comp="existing-card">Card</section>`), "fade-up")
	assertContainsAll(t, string(got), `<section data-cui-comp="existing-card" data-cui-reveal="fade-up"`)
	names := registry.Scan(string(got))
	if !slices.Contains(names, "existing-card") || !slices.Contains(names, "cui-reveal") {
		t.Errorf("styles = %v, want existing-card and cui-reveal", names)
	}
	assertContainsAll(t, revealStyle.Entry().CSSFor(style.Theme{}), `[data-cui-scope="cui-reveal"])[data-cui-reveal].cui-hidden{opacity:0}`)
	const owned = render.HTML(`<section data-cui-comp="existing-card" data-cui-scope="existing-owner">Card</section>`)
	assertContainsAll(t, string(Reveal(owned, "fade-up")), `<div data-cui-reveal="fade-up" data-cui-comp="cui-reveal">`+string(owned)+`</div>`)
}

func TestDropdownStampsCompMarkerAndCSS(t *testing.T) {
	panel := render.Tag("div", nil, render.Tag("a", map[string]string{"href": "#"}, render.Text("Edit")))
	assertContainsAll(t, string(Dropdown(rawBtn(nil, "Menu"), panel)), `data-cui-comp="cui-dropdown"`)
	assertContainsAll(t, dropdownStyle.Entry().CSSFor(style.Theme{}), `[data-cui-comp="cui-dropdown"]{position:relative`, `[data-cui-dropdown-panel]{position:absolute`, `box-shadow:`)
}

func TestDropdownAttrsAreSorted(t *testing.T) {
	trigger, panel := render.HTML(`<button>Menu</button>`), render.HTML(`<div>Items</div>`)
	want := string(Dropdown(trigger, panel))
	assertContainsAll(t, want, `<button aria-expanded="false" aria-haspopup="true" data-cui-dropdown="">`)
	for range 20 {
		if got := string(Dropdown(trigger, panel)); got != want {
			t.Fatalf("Dropdown not deterministic:\n%s\n%s", got, want)
		}
	}
}

func TestLiveSearchInjectsTriggerAttr(t *testing.T) {
	form := render.Tag("form", nil, render.Tag("input", map[string]string{"name": "q", "type": "text"}))
	assertContainsAll(t, string(LiveSearch(form, Post("/api/search").OnSuccess(SetSignal("results")), 300)), `data-cui-rpc-trigger="input"`)
}

func TestLiveSearchInjectsRPCAttrs(t *testing.T) {
	form := render.Tag("form", nil, render.Tag("input", map[string]string{"name": "q", "type": "text"}))
	s := string(LiveSearch(form, Post("/api/search").OnSuccess(SetSignal("results")), 300))
	assertContainsAll(t, s, `data-cui-rpc="/api/search"`, `data-cui-rpc-method="POST"`, `data-cui-rpc-signal="results"`)
}

func TestLiveSearchDebounce(t *testing.T) {
	for _, c := range []struct {
		name   string
		action Action
		input  int
		want   string
	}{
		{"default 250ms", Post("/api/search"), 0, `data-cui-rpc-debounce-ms="250"`},
		{"custom 500ms", Get("/api/search"), 500, `data-cui-rpc-debounce-ms="500"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			form := render.Tag("form", nil, render.Tag("input", map[string]string{"name": "q", "type": "text"}))
			s := string(LiveSearch(form, c.action, c.input))
			if !strings.Contains(s, c.want) || strings.Contains(s, `data-cui-rpc-debounce="`) {
				t.Fatalf("debounce mismatch: %s", s)
			}
		})
	}
}

func TestLiveSearchAttrMatchesRuntime(t *testing.T) {
	form := render.Tag("form", nil, render.Tag("input", nil))
	assertContainsAll(t, string(LiveSearch(form, Post("/api/q"), 400)), `data-cui-rpc-debounce-ms="400"`)
}

func TestOptimisticUpdateRendersComponentAttrs(t *testing.T) {
	s := string(OptimisticUpdate(Post("/api/like/42"), render.HTML("♡ Like"), render.HTML("♥ Liked")))
	assertContainsAll(t, s, `data-hui-action=""`, `data-state="idle"`, `data-hui-action-endpoint="/api/like/42"`,
		`data-hui-action-failed="Could not save. Try again."`, `<span data-hui-action-status="" role="status"></span>`)
	if strings.Contains(s, `data-hui-action-method`) {
		t.Fatalf("POST default should not emit method attr: %s", s)
	}
}

func TestOptimisticUpdateNonPostEmitsMethod(t *testing.T) {
	assertContainsAll(t, string(OptimisticUpdate(Delete("/api/like/42"), render.HTML("♡ Like"), render.HTML("♥ Liked"))), `data-hui-action-method="DELETE"`)
}

func TestOptimisticUpdateContainsBothVisualStates(t *testing.T) {
	s := string(OptimisticUpdate(Post("/api/like/42"), render.HTML(`<span class="icon">♡</span> Like`), render.HTML(`<span class="icon">♥</span> Liked`)))
	assertContainsAll(t, s, `data-hui-action-idle`, `♡`, `data-hui-action-done`, `hidden`, `♥`)
}

func TestOptimisticUpdateRendersButton(t *testing.T) {
	s := string(OptimisticUpdate(Post("/api/star/99"), render.Text("Star"), render.Text("Starred")))
	if !strings.HasPrefix(s, "<button") || !strings.Contains(s, "</button>") {
		t.Fatalf("expected button element: %s", s)
	}
}

func TestOptimisticUpdateEndpointFromAction(t *testing.T) {
	for _, act := range []Action{Get("/a"), Put("/b"), Patch("/c"), Delete("/d")} {
		assertContainsAll(t, string(OptimisticUpdate(act, render.HTML("idle"), render.HTML("done"))), fmt.Sprintf(`data-hui-action-endpoint="%s"`, act.path))
	}
}

func TestOptimisticRejectsLostOptions(t *testing.T) {
	base := Delete("/api/invoices/42")
	for name, action := range map[string]Action{
		"confirm": base.WithConfirm("Cannot be undone"), "dialog": base.WithConfirmDialog(Confirm{Message: "Cannot be undone", Danger: true}),
		"body": base.WithBody(`{"force":true}`), "error toast": base.OnErrorToast(""),
		"success toast": base.OnSuccessToast(""), "toast action": base.OnSuccessToast("Deleted").OnSuccessToastAction("Undo", Post("/restore")),
		"effect": base.OnSuccess(Navigate("/invoices")),
	} {
		t.Run(name, func(t *testing.T) {
			defer expectPanic(t, "rendered destructive action after dropping options")
			OptimisticUpdate(action, render.Text("Delete"), render.Text("Deleted"))
		})
	}
}

func TestOptimisticNamesFirstLostOption(t *testing.T) {
	action := Delete("/api/invoices/42").WithConfirm("Sure?").WithBody(`{}`)
	want := ""
	for range 50 {
		got := func() (msg string) {
			defer func() {
				value := recover()
				var ok bool
				if msg, ok = value.(string); !ok || !strings.Contains(msg, "data-cui-confirm") {
					t.Fatalf("panic = %#v, want string naming data-cui-confirm", value)
				}
			}()
			OptimisticUpdate(action, render.Text("Delete"), render.Text("Deleted"))
			return ""
		}()
		if want == "" {
			want = got
		} else if got != want {
			t.Fatalf("panic names a different option per run: %q then %q", want, got)
		}
	}
}

func TestAnimateOnSignalInjectsAttrs(t *testing.T) {
	s := string(AnimateOnSignal(render.Tag("div", nil, render.Text("panel")), "open", "fui-slide-down"))
	assertContainsAll(t, s, `data-cui-animate-signal="open"`, `data-cui-animate-class="fui-slide-down"`)
}

func TestAnimateOnSignalPreservesContent(t *testing.T) {
	assertContainsAll(t, string(AnimateOnSignal(render.Tag("div", nil, render.Text("inner content")), "visible", "fui-fade")), "inner content")
}

func TestAnimateOnSignalValidation(t *testing.T) {
	defer expectPanic(t, "empty signal name")
	AnimateOnSignal(render.Tag("div", nil, render.Text("x")), "", "fui-slide")
}

func TestAnimateOnSignalEmptyClassPanics(t *testing.T) {
	defer expectPanic(t, "empty css class")
	AnimateOnSignal(render.Tag("div", nil, render.Text("x")), "sig", "")
}

func TestDropdownTriggerAttrs(t *testing.T) {
	s := string(Dropdown(rawBtn(nil, "Menu"), render.Tag("div", nil, render.Text("Content"))))
	assertContainsAll(t, s, `data-cui-dropdown`, `aria-expanded="false"`, `aria-haspopup="true"`)
}

func TestDropdownWrapsBoth(t *testing.T) {
	s := string(Dropdown(rawBtn(nil, "Menu"), render.Tag("div", nil, render.Text("Content"))))
	assertContainsAll(t, s, `data-cui-dropdown-wrap`, "Menu", "Content")
}

func TestWithConfirmEmitsAttr(t *testing.T) {
	s := string(OnClick(rawBtn(nil, "Delete"), Delete("/api/item/1").WithConfirm("Sure?")))
	if !strings.Contains(s, `data-cui-confirm="Sure?"`) || strings.Contains(s, "data-cui-rpc-confirm") {
		t.Fatalf("WithConfirm mismatch: %s", s)
	}
}

func TestWithConfirmDialogEmitsWording(t *testing.T) {
	got := Delete("/api/invoices/1").WithConfirmDialog(Confirm{
		Title: "Delete this invoice?", Message: "This cannot be undone.", Accept: "Delete", Danger: true, If: "#note",
	}).Attrs()
	want := map[string]string{
		"data-cui-rpc": "/api/invoices/1", "data-cui-rpc-method": "DELETE",
		"data-cui-confirm": "This cannot be undone.", "data-cui-confirm-title": "Delete this invoice?",
		"data-cui-confirm-accept": "Delete", "data-cui-confirm-tone": "danger", "data-cui-confirm-if": "#note",
	}
	if !maps.Equal(map[string]string(got), want) {
		t.Errorf("attrs = %v\nwant %v", got, want)
	}
}

func TestWithConfirmIsMessageOnly(t *testing.T) {
	got := Post("/api/x").WithConfirm("Sure?").Attrs()
	if got["data-cui-confirm"] != "Sure?" {
		t.Errorf("data-cui-confirm = %q", got["data-cui-confirm"])
	}
	for _, k := range []string{"data-cui-confirm-title", "data-cui-confirm-accept", "data-cui-confirm-tone"} {
		if _, ok := got[k]; ok {
			t.Errorf("WithConfirm emitted %s: %v", k, got)
		}
	}
}

func TestWithConfirmDialogNeedsMessage(t *testing.T) {
	defer expectPanic(t, "Confirm without Message")
	Post("/api/x").WithConfirmDialog(Confirm{Title: "Sure?", Danger: true})
}

func TestOnErrorToastEmitsAttr(t *testing.T) {
	if got := Delete("/api/item/1").OnErrorToast("Could not delete.").Attrs()["data-cui-rpc-error-toast"]; got != "Could not delete." {
		t.Fatalf("OnErrorToast = %q", got)
	}
	if _, ok := Delete("/api/item/1").Attrs()["data-cui-rpc-error-toast"]; ok {
		t.Fatal("unexpected error-toast attr")
	}
}

func TestOnSuccessToastEmitsAttr(t *testing.T) {
	if got := Put("/api/item/1").OnSuccessToast("Saved").OnSuccess(Navigate("/items/1")).Attrs()["data-cui-rpc-success-toast"]; got != "Saved" {
		t.Fatalf("OnSuccessToast = %q", got)
	}
	if _, ok := Put("/api/item/1").Attrs()["data-cui-rpc-success-toast"]; ok {
		t.Fatal("unexpected success-toast attr")
	}
}

func TestSuccessToastActionEmitsAttr(t *testing.T) {
	attrs := Delete("/api/item/1").OnSuccessToast("Deleted").
		OnSuccessToastAction("Undo", Post("/api/item/1/_restore").WithBody(`{}`).OnSuccess(SetSignal("item")).OnSuccessToast("Restored")).Attrs()
	var got ToastAction
	if err := json.Unmarshal([]byte(attrs["data-cui-rpc-success-action"]), &got); err != nil {
		t.Fatalf("success action not JSON: %v", err)
	}
	want := map[string]string{
		"data-cui-rpc": "/api/item/1/_restore", "data-cui-rpc-method": "POST",
		"data-cui-rpc-body": "{}", "data-cui-rpc-success-toast": "Restored", "data-cui-rpc-signal": "item",
	}
	if got.Label != "Undo" || !maps.Equal(got.Attrs, want) {
		t.Fatalf("success action = %+v, want Undo over %v", got, want)
	}
	if _, ok := Delete("/api/item/1").Attrs()["data-cui-rpc-success-action"]; ok {
		t.Fatal("unexpected success-action attr")
	}
	for name, f := range map[string]func(){
		"confirm":     func() { Delete("/x").OnSuccessToastAction("Undo", Post("/y").WithConfirm("Sure?")) },
		"no label":    func() { Delete("/x").OnSuccessToastAction("", Post("/y")) },
		"no endpoint": func() { Delete("/x").OnSuccessToastAction("Undo", Action{}) },
		"no toast":    func() { Delete("/x").OnSuccessToastAction("Undo", Post("/y")).Attrs() },
	} {
		t.Run(name, func(t *testing.T) {
			defer expectPanic(t, name)
			f()
		})
	}
}

func TestToastActionNeedsAnRPC(t *testing.T) {
	defer expectPanic(t, "NewToastAction without RPC")
	NewToastAction("Undo", Action{})
}

func TestToastJSONKeepsMarkupCharacters(t *testing.T) {
	got := string(ToastOnClick(render.HTML(`<button>X</button>`), Toast{Title: "a<b & c>d"}))
	want := string(render.Tag("button", map[string]string{"data-cui-toast": `{"title":"a<b & c>d"}`}, render.Text("X")))
	if got != want {
		t.Fatalf("toast JSON escaped markup:\n got %s\nwant %s", got, want)
	}
}

func TestAfterTextEmitsAttr(t *testing.T) {
	assertContainsAll(t, string(OnClick(rawBtn(nil, "Save"), Post("/api/save").OnSuccess(AfterText("Saved ✓")))), `data-cui-rpc-after-text="Saved ✓"`)
}

func TestAfterDisableEmitsAttr(t *testing.T) {
	assertContainsAll(t, string(OnClick(rawBtn(nil, "Submit"), Post("/api/submit").OnSuccess(AfterDisable()))), `data-cui-rpc-after-disable`)
}

func TestScrollToEmitsAttr(t *testing.T) {
	assertContainsAll(t, string(OnClick(rawBtn(nil, "Add"), Post("/api/add").OnSuccess(ScrollTo("#results")))), `data-cui-rpc-scroll-to="#results"`)
}

func TestPushStateEmitsAttr(t *testing.T) {
	s := string(OnClick(rawBtn(nil, "Page 2"), Post("/api/page").OnSuccess(PushState("?p=2"))))
	if !strings.Contains(s, `data-cui-push-state="?p=2"`) || strings.Contains(s, "data-cui-rpc-push-state") {
		t.Fatalf("PushState mismatch: %s", s)
	}
}

func TestAfterTextAndDisableCombine(t *testing.T) {
	s := string(OnClick(rawBtn(nil, "Send"), Post("/api/send").OnSuccess(AfterText("Sent ✓"), AfterDisable())))
	assertContainsAll(t, s, `data-cui-rpc-after-text="Sent ✓"`, `data-cui-rpc-after-disable`)
}

func TestDropdownPanelInitiallyHidden(t *testing.T) {
	s := string(Dropdown(rawBtn(nil, "Menu"), render.Tag("div", nil, render.Text("Content"))))
	idx := strings.Index(s, `data-cui-dropdown-panel`)
	tagStart := strings.LastIndex(s[:idx], "<")
	tagEnd := strings.Index(s[idx:], ">")
	if idx < 0 || tagStart < 0 || tagEnd < 0 || !strings.Contains(s[tagStart:idx+tagEnd+1], `hidden`) {
		t.Errorf("panel tag should have hidden attr: %s", s)
	}
}

func TestDropdownFuiBridgeChainsToColorTokens(t *testing.T) {
	css := dropdownCSS(style.Theme{})
	if !strings.Contains(css, "var(--fui-") {
		t.Fatal("dropdown CSS lost its --fui-* bridge reads")
	}
	re := regexp.MustCompile(`var\(--fui-(?:border|foreground|muted-bg|muted|primary|surface)\s*,\s*([^)\s,]+)`)
	for _, m := range re.FindAllStringSubmatch(css, -1) {
		if !strings.HasPrefix(m[1], "var(--color-") {
			t.Errorf("dropdown: %q must chain to --color-*", m[0])
		}
	}
}

func TestWithBodyEmitsAttr(t *testing.T) {
	if got := Post("/api/x").WithBody(`{"id":42}`).Attrs()["data-cui-rpc-body"]; got != `{"id":42}` {
		t.Errorf("data-cui-rpc-body = %q", got)
	}
}

func TestWithBodyRejectsInvalidJSON(t *testing.T) {
	defer expectPanic(t, "invalid JSON body")
	Post("/api/x").WithBody(`not json`)
}

func TestWithBodyAcceptsObject(t *testing.T) {
	if got := Post("/api/x").WithBody(`{}`).Attrs()["data-cui-rpc-body"]; got != `{}` {
		t.Errorf("empty-object body = %q", got)
	}
}

func TestAttrsContainsRPCAndMethod(t *testing.T) {
	attrs := Delete("/api/d/1").WithConfirm("sure?").OnSuccess(SetSignal("rows")).Attrs()
	want := map[string]string{
		"data-cui-rpc": "/api/d/1", "data-cui-rpc-method": "DELETE",
		"data-cui-confirm": "sure?", "data-cui-rpc-signal": "rows",
	}
	if !maps.Equal(map[string]string(attrs), want) {
		t.Errorf("Attrs() = %v, want %v", attrs, want)
	}
}

func TestAttrsIsCopy(t *testing.T) {
	a := Post("/api/x")
	m := a.Attrs()
	m["data-cui-rpc"] = "/mutated"
	if a.Attrs()["data-cui-rpc"] != "/api/x" {
		t.Error("Attrs() returned live map")
	}
}

func TestOpenOnClickEmitsAttr(t *testing.T) {
	assertContainsAll(t, string(OpenOnClick(rawBtn(nil, "Open"), "site-modal")), `data-cui-open="site-modal"`)
}

func TestOpenOnClickByteIdenticalToMap(t *testing.T) {
	if got, want := OpenOnClick(rawBtn(nil, "Open"), "m"), rawBtn(map[string]string{"data-cui-open": "m"}, "Open"); got != want {
		t.Errorf("got %s want %s", got, want)
	}
}

func TestToastOnClickMatchesHandWrittenLiteral(t *testing.T) {
	const raw = `{"variant":"success","title":"Saved","body":"Triggered from JS, no round-trip.","ttl":5000}`
	got := ToastOnClick(rawBtn(nil, "Client: success"), Toast{Variant: "success", Title: "Saved", Body: "Triggered from JS, no round-trip.", TTLMs: 5000})
	if want := rawBtn(map[string]string{"data-cui-toast": raw}, "Client: success"); got != want {
		t.Errorf("got %s want %s", got, want)
	}
}

func TestToastOnClickOmitsZeroFields(t *testing.T) {
	assertContainsAll(t, string(ToastOnClick(rawBtn(nil, "X"), Toast{Title: "only-title"})), `data-cui-toast="{&quot;title&quot;:&quot;only-title&quot;}"`)
}

func TestToastOnClickIncludesStack(t *testing.T) {
	assertContainsAll(t, string(ToastOnClick(rawBtn(nil, "X"), Toast{Title: "t", Stack: "alerts", TTLMs: 1000})), `&quot;stack&quot;:&quot;alerts&quot;,&quot;ttl&quot;:1000`)
}

func TestOpenPaneOnClickEmitsAttr(t *testing.T) {
	assertContainsAll(t, string(OpenPaneOnClick(rawBtn(nil, "Open details"), "secondary")), `data-hui-pane-open-control="secondary"`)
}

func TestOpenPaneOnClickRejectsBadPane(t *testing.T) {
	defer expectPanic(t, "bad pane name")
	OpenPaneOnClick(rawBtn(nil, "x"), "primary")
}

func TestClosePaneOnClickEmitsAttr(t *testing.T) {
	assertContainsAll(t, string(ClosePaneOnClick(rawBtn(nil, "Close"), "secondary")), `data-hui-pane-close="secondary"`)
}

func TestClosePaneOnClickEmptyClosesTopmost(t *testing.T) {
	assertContainsAll(t, string(ClosePaneOnClick(rawBtn(nil, "Close"), "")), `data-hui-pane-close=""`)
}

func TestClosePaneOnClickRejectsBadPane(t *testing.T) {
	defer expectPanic(t, "bad pane name")
	ClosePaneOnClick(rawBtn(nil, "x"), "fourth")
}

func TestSwapPaneAndPaneKeyWriteTheirAttribute(t *testing.T) {
	if got := string(SwapPaneOnClick(rawBtn(nil, "x"), "tertiary")); got != `<button data-hui-pane-swap="tertiary">x</button>` {
		t.Errorf("SwapPaneOnClick = %s", got)
	}
	if got := string(PaneKey(rawBtn(nil, "x"), `t"1`)); got != `<button data-hui-pane-key="t&quot;1">x</button>` {
		t.Errorf("PaneKey = %s", got)
	}
	defer expectPanic(t, "a swap needs a named pane")
	SwapPaneOnClick(rawBtn(nil, "x"), "")
}

func TestActionVisitAttrsStreamsBuiltinEffectsInKeyOrder(t *testing.T) {
	act := Post("/api/items/1/archive").WithBody(`{"force":true}`).
		WithConfirmDialog(Confirm{Title: "Archive item?", Message: "This cannot be undone.", Accept: "Archive", Cancel: "Keep", If: "#note", Danger: true}).
		OnSuccessToast("Archived").OnSuccessToastAction("Undo", Post("/api/items/1/restore")).OnErrorToast("Archive failed").
		OnSuccess(SetSignal("archived"), OpenWidget("confirm-done"), CloseWidget(), ResetForm(), Navigate("/catalog"),
			AfterText("Done"), AfterDisable(), ScrollTo("#top"), PushState("/catalog?archived=1"))
	var got, keys []string
	act.VisitAttrs(func(k, v string) { got, keys = append(got, k+"="+v), append(keys, k) })
	want := []string{
		"data-cui-confirm=This cannot be undone.", "data-cui-confirm-accept=Archive", "data-cui-confirm-cancel=Keep",
		"data-cui-confirm-if=#note", "data-cui-confirm-title=Archive item?", "data-cui-confirm-tone=danger",
		"data-cui-push-state=/catalog?archived=1", "data-cui-rpc=/api/items/1/archive", "data-cui-rpc-after-disable=",
		"data-cui-rpc-after-text=Done", `data-cui-rpc-body={"force":true}`, "data-cui-rpc-close=true",
		"data-cui-rpc-error-toast=Archive failed", "data-cui-rpc-method=POST", "data-cui-rpc-navigate=/catalog",
		"data-cui-rpc-open=confirm-done", "data-cui-rpc-reset=true", "data-cui-rpc-scroll-to=#top", "data-cui-rpc-signal=archived",
		`data-cui-rpc-success-action={"label":"Undo","attrs":{"data-cui-rpc":"/api/items/1/restore","data-cui-rpc-method":"POST"}}`,
		"data-cui-rpc-success-toast=Archived",
	}
	if !slices.Equal(got, want) {
		t.Errorf("VisitAttrs =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if sorted := slices.Sorted(maps.Keys(act.Attrs())); !slices.Equal(keys, sorted) {
		t.Errorf("streamed keys %v differ from the sorted Attrs() keys %v", keys, sorted)
	}
}

func TestSectionMenuOriginNormalizesTheHostLikeTheBrowser(t *testing.T) {
	for host, want := range map[string]string{
		"0x7f.1": "https://127.0.0.1", "127.1": "https://127.0.0.1", "0177.0.0.1": "https://127.0.0.1", "0x": "https://0.0.0.0",
		"bücher.example": "https://xn--bcher-kva.example", "example.com.": "https://example.com.",
		"1.2.3.4.5": "", "256.1.1.1": "", "1.2.3.256": "", "4294967296": "", "08.1": "", "099": "", "1..2": "", "1.a.2": "",
		"ex%20ample.com": "", "%": "",
	} {
		if got := sectionMenuOrigin("https", host); got != want {
			t.Errorf("sectionMenuOrigin(https, %q) = %q, want %q", host, got, want)
		}
	}
	for path, want := range map[string]string{"/a/..": "/", "/a/.": "/a/", "/a/b/../c": "/a/c", "/a/%2E%2e/b": "/b", "/..": "/", "/a/./b": "/a/b"} {
		if got := sectionMenuRemoveDots(path); got != want {
			t.Errorf("sectionMenuRemoveDots(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestSectionMenuMarksTheLeadAndLeavesTheCallersConfig(t *testing.T) {
	lead := &SectionItem{Label: "Home", Href: "/"}
	cfg := SectionMenuConfig{CurrentPath: "/", Lead: lead, Groups: []SectionGroup{{Label: "G", Items: []SectionItem{{Label: "A", Href: "/a"}}}}}
	if got := activeLabel(cfg); got != "Home" || lead.Active {
		t.Errorf("active = %q, caller's lead mutated = %v; want Home and an untouched lead", got, lead.Active)
	}
	out := string(SectionMenu(cfg))
	assertContainsAll(t, out, `<a aria-current="page" class="cui-section-menu__lead is-active" data-cui-activelink="" href="/">Home</a>`,
		`<a class="cui-section-menu__link" data-cui-activelink="" href="/a">A</a>`)
	cfg.Ctx = searchmode.WithContentOnly(context.Background())
	if got := SectionMenu(cfg); got != "" {
		t.Errorf("a content-only render should drop the menu, got %s", got)
	}
	for _, name := range []string{"sectionmenu", "phonesheet"} {
		if !resolveBuiltinBehavior(name) {
			t.Errorf("resolveBuiltinBehavior(%q) = false", name)
		}
	}
	if resolveBuiltinBehavior("carousel") {
		t.Error("resolveBuiltinBehavior claimed a behavior this package does not own")
	}
}

func TestBindHTMLByteIdenticalToSortedMap(t *testing.T) {
	got := BindHTML(render.Tag("div", nil, render.Text("list")), "opt-create-list")
	want := render.Tag("div", map[string]string{"data-cui-signal": "opt-create-list", "data-cui-signal-mode": "html"}, render.Text("list"))
	if got != want {
		t.Errorf("got %s want %s", got, want)
	}
}

func TestBindTextByteIdenticalToSortedMap(t *testing.T) {
	got := BindText(render.Tag("span", map[string]string{"class": "demo-signal-out"}, render.Text("0")), "demo-counter")
	want := render.Tag("span", map[string]string{"class": "demo-signal-out", "data-cui-signal": "demo-counter", "data-cui-signal-mode": "text"}, render.Text("0"))
	if got != want {
		t.Errorf("got %s want %s", got, want)
	}
}

func TestBindAttrByteIdenticalToSortedMap(t *testing.T) {
	got := BindAttr(render.Tag("span", nil, render.Text("")), "tab-active", "data-active")
	want := render.Tag("span", map[string]string{"data-cui-signal": "tab-active", "data-cui-signal-attr": "data-active", "data-cui-signal-mode": "attr"}, render.Text(""))
	if got != want {
		t.Errorf("got %s want %s", got, want)
	}
}

func TestBindAttrRefusesExecutingAttributes(t *testing.T) {
	el := render.HTML(`<div></div>`)
	for _, attr := range []string{"srcdoc", "style", "onclick", "OnClick", "sandbox", "data-behavior", "data-cui-rpc"} {
		if got := BindAttr(el, "s", attr); got != el {
			t.Errorf("BindAttr(%q) = %s, want unchanged", attr, got)
		}
	}
	for _, attr := range []string{"aria-expanded", "ARIA-Hidden", "data-active", "Disabled", "href"} {
		assertContainsAll(t, string(BindAttr(el, "s", attr)), "data-cui-signal-attr=")
	}
}

func TestBindingsRefuseReservedNames(t *testing.T) {
	for _, name := range []string{"__proto__", "constructor", "prototype", "ready"} {
		for kind, emit := range map[string]func() render.HTML{
			"html":    func() render.HTML { return BindHTML(render.HTML("<div></div>"), name) },
			"text":    func() render.HTML { return BindText(render.HTML("<div></div>"), name) },
			"attr":    func() render.HTML { return BindAttr(render.HTML("<div></div>"), name, "title") },
			"animate": func() render.HTML { return AnimateOnSignal(render.HTML("<div></div>"), name, "active") },
		} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				defer func() {
					if (recover() != nil) != (name != "ready") {
						t.Errorf("reserved-name refusal mismatch for %q", name)
					}
				}()
				emit()
			})
		}
	}
}

func TestLocalMutatorsRefuseReservedSignals(t *testing.T) {
	const base = `<button>Go</button>`
	for _, name := range []string{"__proto__", "constructor", "prototype"} {
		t.Run(name, func(t *testing.T) {
			outs := map[string]render.HTML{}
			func() {
				defer func() { _ = recover() }()
				outs["set"] = SetLocal(render.HTML(base), name, "1")
				outs["inc"] = IncLocal(render.HTML(base), name, 2)
				outs["toggle"] = ToggleLocal(render.HTML(base), name)
				outs["rpc"] = OnClick(render.HTML(base), Post("/x").OnSuccess(SetSignal(name)))
			}()
			for kind, out := range outs {
				if strings.Contains(string(out), `data-cui-signal-`+kind+`="`+name) || strings.Contains(string(out), `data-cui-rpc-signal="`+name+`"`) {
					t.Errorf("SECURITY: [interactive-reserved-signal] %s emitted reserved signal name %q", kind, name)
				}
			}
		})
	}
}

type testCustomEffect struct{}

func (testCustomEffect) rpcAttrs() map[string]string {
	return map[string]string{"data-cui-rpc-refresh": "items-list"}
}

func TestActionWriteAttrsCoversAllOptionsAndEffects(t *testing.T) {
	var zero Action
	var b render.Buf
	zero.WriteAttrs(&b)
	if !zero.IsZero() || b.Len() != 0 {
		t.Fatalf("zero Action: IsZero=%v len=%d", zero.IsZero(), b.Len())
	}
	act := Post("/api/items/1/archive").WithBody(`{"force":true}`).
		WithConfirmDialog(Confirm{Title: "Archive item?", Message: "This cannot be undone.", Accept: "Archive", Danger: true}).
		OnSuccessToast("Archived").OnSuccessToastAction("Undo", Post("/api/items/1/restore")).OnErrorToast("Archive failed").
		OnSuccess(SetSignal("archived"), OpenWidget("confirm-done"), CloseWidget(), ResetForm(), Navigate("/catalog"),
			AfterText("Done"), AfterDisable(), ScrollTo("#top"), PushState("/catalog?archived=1"), testCustomEffect{})
	if act.IsZero() {
		t.Fatal("non-zero Action reported IsZero")
	}
	act.WriteAttrs(&b)
	assertContainsAll(t, string(b.HTML()),
		`data-cui-rpc="/api/items/1/archive"`, `data-cui-rpc-method="POST"`, `data-cui-rpc-body="{&quot;force&quot;:true}"`,
		`data-cui-confirm="This cannot be undone."`, `data-cui-confirm-accept="Archive"`, `data-cui-confirm-title="Archive item?"`,
		`data-cui-confirm-tone="danger"`, `data-cui-rpc-success-toast="Archived"`, `data-cui-rpc-success-action=`,
		`data-cui-rpc-error-toast="Archive failed"`, `data-cui-rpc-signal="archived"`, `data-cui-rpc-open="confirm-done"`,
		`data-cui-rpc-close="true"`, `data-cui-rpc-reset="true"`, `data-cui-rpc-navigate="/catalog"`,
		`data-cui-rpc-after-text="Done"`, `data-cui-rpc-after-disable=""`, `data-cui-rpc-scroll-to="#top"`,
		`data-cui-push-state="/catalog?archived=1"`, `data-cui-rpc-refresh="items-list"`,
	)
}

func TestActionWriteAttrsPanicsWhenToastActionHasNoSuccessToast(t *testing.T) {
	defer expectPanic(t, "OnSuccessToastAction without OnSuccessToast")
	var b render.Buf
	Post("/api/x").OnSuccessToastAction("Undo", Post("/api/undo")).WriteAttrs(&b)
}

func TestActionWriteAttrsMatchesAttrsOnRepeatedEffects(t *testing.T) {
	act := Post("/api/items/1").
		WithConfirmDialog(Confirm{Title: "Confirm", Message: "Proceed?", Accept: "Yes", Cancel: "No", Danger: true}).
		OnSuccessToast("Done").
		OnSuccess(Navigate("/first"), Navigate("/last"), AfterText("first"), AfterText("second"),
			SetSignal("sig-a"), SetSignal("sig-b"), PushState("/p1"), PushState("/p2"))
	var gotBuf, wantBuf render.Buf
	act.WriteAttrs(&gotBuf)
	wantBuf.WriteAttrs(act.Attrs())
	got := string(gotBuf.HTML())
	if gotBuf.HTML() != wantBuf.HTML() || strings.Count(got, "data-cui-rpc-navigate=") != 1 || !strings.Contains(got, `data-cui-rpc-navigate="/last"`) {
		t.Fatalf("WriteAttrs mismatch:\ngot:  %s\nwant: %s", got, wantBuf.HTML())
	}
}

func sampleMenu() SectionMenuConfig {
	return SectionMenuConfig{
		AriaLabel:    "Documentation sections",
		TriggerLabel: "Sections",
		DrawerName:   "docs-section-menu",
		Lead:         &SectionItem{Label: "Overview", Href: "/docs/"},
		Groups: []SectionGroup{
			{Eyebrow: "01", Label: "Modeling", Items: []SectionItem{
				{Label: "Entities", Href: "/docs/entities", Active: true},
				{Label: "Filter DSL", Href: "/docs/dsl"},
			}},
			{Eyebrow: "02", Label: "Serving", Collapsed: true, Items: []SectionItem{
				{Label: "HTTP", Href: "/docs/http"},
			}},
		},
	}
}

func mustPanic(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("no panic; want one naming %q", want)
		}
		if msg, _ := r.(string); !strings.Contains(msg, want) {
			t.Fatalf("panic %v; want %q", r, want)
		}
	}()
	f()
}

func frenchInteractive() context.Context {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", sectionsLabel.Key(), i18n.Message{Text: "Rubriques"})
	cat.Set("fr", filterLabel.Key(), i18n.Message{Text: "Filtrer"})
	cat.Set("fr", noMatches.Key(), i18n.Message{Text: "Aucun résultat"})
	cat.Set("fr", closeLabel.Key(), i18n.Message{Text: "Fermer"})
	cat.Set("fr", menuLabel.Key(), i18n.Message{Text: "Sommaire"})
	return i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"}), i18n.NewTranslator(cat, "en"))
}

func activeLabel(cfg SectionMenuConfig) string {
	resolved, _ := resolveSectionMenuActive(cfg)
	got, _, _ := activeItem(resolved)
	return got.Label
}

func TestSectionMenuRendersLandmarkRailAndTrigger(t *testing.T) {
	assertContainsAll(t, string(SectionMenu(sampleMenu())),
		`data-cui-comp="cui-section-menu"`, `<nav`, `aria-label="Documentation sections"`,
		`class="cui-sheet-pill"`, `data-cui-open="docs-section-menu"`, `class="cui-section-menu__rail"`)
}

func TestSectionMenuNoTriggerWithoutDrawerName(t *testing.T) {
	cfg := sampleMenu()
	cfg.DrawerName = ""
	if h := string(SectionMenu(cfg)); strings.Contains(h, "cui-sheet-pill") {
		t.Errorf("no DrawerName should omit trigger:\n%s", h)
	}
}

func TestSectionMenuActiveItemMarked(t *testing.T) {
	assertContainsAll(t, string(SectionMenu(sampleMenu())), `aria-current="page"`, "is-active")
}

func TestSectionMenuActiveGroupForcedOpen(t *testing.T) {
	cfg := sampleMenu()
	for i := range cfg.Groups {
		cfg.Groups[i].Collapsed = true
	}
	h := string(sectionMenuDrawerSlot{cfg: cfg}.Render())
	at := strings.Index(h, `cui-section-menu__group-label">Modeling`)
	if !strings.Contains(h[at-200:at], "open") {
		t.Errorf("active group must be open:\n%s", h[at-200:at])
	}
}

func TestSectionMenuCollapsedGroupClosed(t *testing.T) {
	cfg := SectionMenuConfig{DrawerName: "x", Groups: []SectionGroup{{Label: "Closed", Collapsed: true, Items: []SectionItem{{Label: "x", Href: "/x"}}}}}
	drawer := string(sectionMenuDrawerSlot{cfg: cfg}.Render())
	start := strings.Index(drawer, `class="cui-section-menu__group"`)
	if start < 0 || strings.Contains(drawer[start:strings.Index(drawer[start:], ">")+start], "open") {
		t.Errorf("collapsed drawer group should be closed:\n%s", drawer)
	}
	rail := string(SectionMenu(cfg))
	if !strings.Contains(rail, `<div aria-label="Closed" class="cui-section-menu__group" role="group">`) || strings.Contains(rail, "<summary") || strings.Contains(rail, "<details") {
		t.Errorf("rail should render labelled non-disclosure group:\n%s", rail)
	}
}

func TestSectionMenuRailGroupsAreNotDisclosures(t *testing.T) {
	cfg := SectionMenuConfig{Groups: []SectionGroup{{Label: "Docs", Collapsed: true, Items: []SectionItem{{Label: "Intro", Href: "/intro"}}}}}
	if rail := string(SectionMenu(cfg)); strings.Contains(rail, "<summary") || strings.Contains(rail, "<details") || !strings.Contains(rail, `role="group"`) {
		t.Fatalf("rail group is a disclosure: %s", rail)
	}
	if sheet := string(sectionMenuDrawerSlot{cfg: cfg}.Render()); !strings.Contains(sheet, "<summary") {
		t.Fatalf("sheet group is not a disclosure: %s", sheet)
	}
}

func TestSectionMenuLeadAndEyebrow(t *testing.T) {
	assertContainsAll(t, string(SectionMenu(sampleMenu())), "cui-section-menu__lead", "Overview", "cui-section-menu__eyebrow", ">01<")
}

func TestSectionMenuDrawerIsADismissibleWidget(t *testing.T) {
	def := SectionMenuDrawer(sampleMenu()).Build()
	if def.Position != widget.Bottom || !def.DragDismiss || def.Name != "docs-section-menu" || !def.Backdrop || !def.CloseOnClickOutside || !def.Hidden {
		t.Errorf("drawer widget config mismatch: %+v", def)
	}
	slot := string(sectionMenuDrawerSlot{cfg: sampleMenu()}.Render())
	if def.LabelledBy != "docs-section-menu-title" || !strings.Contains(slot, `id="docs-section-menu-title"`) {
		t.Errorf("dialog labelled by %q", def.LabelledBy)
	}
}

func TestSectionMenuDrawerHasVisibleCloseButton(t *testing.T) {
	assertContainsAll(t, string(sectionMenuDrawerSlot{cfg: sampleMenu()}.Render()), "cui-sheet-head__close", `data-cui-action="close"`)
}

func TestSectionMenuDrawerRequiresName(t *testing.T) {
	defer expectPanic(t, "SectionMenuDrawer without DrawerName")
	cfg := sampleMenu()
	cfg.DrawerName = ""
	SectionMenuDrawer(cfg)
}

func TestDrawerFuncRebuildsKeepsName(t *testing.T) {
	calls := 0
	def := SectionMenuDrawerFunc(func(context.Context) SectionMenuConfig {
		calls++
		cfg := sampleMenu()
		if calls > 1 {
			cfg.DrawerName = "renamed"
			cfg.Groups[0].Items = append(cfg.Groups[0].Items, SectionItem{Label: "Late", Href: "/docs/late"})
		}
		return cfg
	}).Build()
	if def.Name != "docs-section-menu" || len(def.Slots) != 1 {
		t.Fatalf("drawer mount mismatch: name=%q slots=%d", def.Name, len(def.Slots))
	}
	h := string(def.Slots[0].Component.(sectionMenuDrawerSlot).RenderCtx(context.Background()))
	if !strings.Contains(h, `href="/docs/late"`) || !strings.Contains(h, `id="docs-section-menu-title"`) || strings.Contains(h, "renamed") {
		t.Errorf("drawer rebuild mismatch:\n%s", h)
	}
}

func TestSectionMenuCSSScopedRailAndTrigger(t *testing.T) {
	assertContainsAll(t, sectionMenuCSS(style.Theme{}), `[data-cui-comp="cui-section-menu"]`, "@media (min-width: 900px)", "__rail", "prefers-reduced-motion")
}

func TestSectionMenuFillColumnMarksRoot(t *testing.T) {
	if strings.Contains(string(SectionMenu(sampleMenu())), "cui-section-menu--fill") {
		t.Error("default menu carried fill marker")
	}
	cfg := sampleMenu()
	cfg.FillColumn = true
	assertContainsAll(t, string(SectionMenu(cfg)), `class="cui-section-menu cui-section-menu--fill"`)
}

func TestSectionMenuUnknownSwapAtPanics(t *testing.T) {
	defer expectPanic(t, "SwapAt xl")
	cfg := sampleMenu()
	cfg.SwapAt = "xl"
	SectionMenu(cfg)
}

func TestSectionMenuTriggerNamesCurrentPage(t *testing.T) {
	assertContainsAll(t, string(SectionMenu(sampleMenu())),
		`<span class="cui-sheet-pill__sr">Sections: </span>`, `<span class="cui-sheet-pill__label">Entities</span>`,
		`<span class="cui-sheet-pill__detail">Modeling</span>`, `aria-haspopup="dialog"`)
	cfg := sampleMenu()
	cfg.Groups[0].Items[0].Active = false
	assertContainsAll(t, string(SectionMenu(cfg)), `<span class="cui-sheet-pill__label">Sections</span><span class="cui-sheet-pill__detail"></span>`)
}

func TestSectionMenuGroupShowsCount(t *testing.T) {
	assertContainsAll(t, string(SectionMenu(sampleMenu())), `cui-section-menu__group-label">Modeling</span><span class="cui-section-menu__count">2</span>`)
}

func TestSectionMenuFilterRendersBox(t *testing.T) {
	cfg := sampleMenu()
	if h := string(SectionMenu(cfg)); strings.Contains(h, "cui-section-menu__filter") || strings.Contains(h, "cui-section-menu__empty") {
		t.Errorf("unexpected filter:\n%s", h)
	}
	cfg.Filter = true
	cfg.FilterPlaceholder = "Filter 3 docs"
	for _, h := range []string{string(SectionMenu(cfg)), string(sectionMenuDrawerSlot{cfg: cfg}.Render())} {
		assertContainsAll(t, h, `type="search"`, `placeholder="Filter 3 docs"`, `aria-label="Filter 3 docs"`,
			`<p class="cui-section-menu__empty" hidden="" role="status">No matches</p>`)
	}
	assertContainsAll(t, string(sectionMenuDrawerSlot{cfg: cfg}.Render()), "cui-section-menu--filter")
}

func TestSectionMenuInlineTriggerMarksPill(t *testing.T) {
	if strings.Contains(string(SectionMenu(sampleMenu())), "cui-sheet-pill--inline") {
		t.Error("default pill carried inline marker")
	}
	cfg := sampleMenu()
	cfg.InlineTrigger = true
	assertContainsAll(t, string(SectionMenu(cfg)), "cui-sheet-pill--inline")
}

func TestSectionMenuResolvesActiveFromContextAndOpensSubgroup(t *testing.T) {
	cfg := SectionMenuConfig{
		AriaLabel: "Components", Ctx: render.WithRequestPath(context.Background(), "/components/slider/"),
		Groups: []SectionGroup{{Label: "Components", Href: "/components/", Items: []SectionItem{
			{Subgroup: "Inputs", Label: "TextField", Href: "/components/textfield"},
			{Subgroup: "Choices", Label: "Slider", Href: "/components/slider"},
		}}},
	}
	h := string(SectionMenu(cfg))
	assertContainsAll(t, h, `aria-current="page"`, `data-cui-activelink=""`, `data-cui-scroll-persist="sm:Components"`)
	choicesAt := strings.Index(h, `<summary>Choices</summary>`)
	if choicesAt < 0 {
		t.Fatalf("missing Choices subgroup:\n%s", h)
	}
	assertContainsAll(t, h[max(0, choicesAt-220):choicesAt], `open=""`, `data-hui-disclosure-persist="sm:Components:Components:Choices"`)
	if cfg.Groups[0].Items[1].Active {
		t.Error("SectionMenu mutated caller slice")
	}
	cfg.NoPersist = true
	if h2 := string(SectionMenu(cfg)); strings.Contains(h2, "data-hui-disclosure-persist") || strings.Contains(h2, "data-cui-scroll-persist") {
		t.Errorf("NoPersist emitted persistence attrs:\n%s", h2)
	}
}

func TestSectionMenuActivePathEdgeCases(t *testing.T) {
	if sectionMenuBarePath("/docs/form?tab=1#top") != "/docs/form" || sectionMenuBarePath("/docs/form#frag") != "/docs/form" {
		t.Error("sectionMenuBarePath failed")
	}
	match := sectionMenuMatcher(SectionMenuConfig{}, "/docs/")
	if ok, _ := match("/docs"); !ok {
		t.Error("query-less link should match across trailing slash")
	}
	if ok, _ := match("/docs?x=1"); ok {
		t.Error("link with query matched bare path")
	}
	if ok, _ := sectionMenuMatcher(SectionMenuConfig{}, "")("/docs"); ok {
		t.Error("empty current path matched")
	}
	flat := SectionMenuConfig{CurrentPath: "/overview", Groups: []SectionGroup{{Items: []SectionItem{{Label: "Overview", Href: "/overview"}}}}}
	assertContainsAll(t, string(SectionMenu(flat)), `aria-current="page"`)
	if activeLabel(flat) != "Overview" {
		t.Error("activeItem on flat menu failed")
	}
	if SectionMenuDrawerFunc(func(ctx context.Context) SectionMenuConfig {
		return SectionMenuConfig{DrawerName: "test-nav", Ctx: ctx, Groups: []SectionGroup{{Items: []SectionItem{{Label: "A", Href: "/a"}}}}}
	}) == nil {
		t.Fatal("SectionMenuDrawerFunc returned nil")
	}
	slot := sectionMenuDrawerSlot{cfg: SectionMenuConfig{Groups: []SectionGroup{{Items: []SectionItem{{Label: "A", Href: "/a"}}}}}}
	assertContainsAll(t, string(slot.RenderCtx(render.WithRequestPath(context.Background(), "/a"))), `aria-current="page"`)
}

func TestSectionMenuKeysLinksLikeTheBrowser(t *testing.T) {
	items := []SectionItem{
		{Label: "All", Href: "/orders"}, {Label: "Open", Href: "/orders?status=open#details"},
		{Label: "Escaped", Href: "/orders%3Fstatus=open"}, {Label: "Slash", Href: "/docs/a/b"},
		{Label: "Encoded slash", Href: "/docs/a%2Fb"}, {Label: "Café", Href: "/café"},
		{Label: "Pipe", Href: "/a|b%2Fc"}, {Label: "Caret", Href: "/a^b"},
	}
	menu := func(ctx context.Context, current string) SectionMenuConfig {
		return SectionMenuConfig{Ctx: ctx, CurrentPath: current, Groups: []SectionGroup{{Label: "G", Items: items}}}
	}
	req := func(target string) context.Context {
		u := httptest.NewRequest("GET", target, nil).URL
		ctx := render.WithRequestEscapedPath(render.WithRequestPath(context.Background(), u.Path), u.EscapedPath())
		return render.WithRequestQuery(ctx, u.RawQuery)
	}
	for _, tc := range []struct {
		name string
		cfg  SectionMenuConfig
		want string
	}{
		{"fragment on href", menu(nil, "/orders?status=open"), "Open"},
		{"fragment on both", menu(nil, "/orders?status=open#details"), "Open"},
		{"escaped ?", menu(req("/orders%3Fstatus=open"), ""), "Escaped"},
		{"escaped /", menu(req("/docs/a%2Fb"), ""), "Encoded slash"},
		{"plain /", menu(req("/docs/a/b"), ""), "Slash"},
		{"escaped Unicode", menu(req("/caf%C3%A9"), ""), "Café"},
		{"raw Unicode", menu(nil, "/café"), "Café"},
		{"escaped |", menu(req("/a%7Cb%2Fc"), ""), "Pipe"},
		{"escaped ^", menu(req("/a%5Eb"), ""), "Caret"},
		{"raw |", menu(nil, "/a|b%2Fc"), "Pipe"},
		{"raw ^", menu(nil, "/a^b"), "Caret"},
	} {
		if got := activeLabel(tc.cfg); got != tc.want || strings.Count(string(SectionMenu(tc.cfg)), `aria-current="page"`) != 1 {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
	for in, want := range map[string]string{
		"/café/": "/caf%C3%A9", "/caf%C3%A9": "/caf%C3%A9", "/a b": "/a%20b", "/a%2Fb": "/a%2Fb",
		`/q"<>`: "/q%22%3C%3E", "/a|b": "/a%7Cb", "/a^b": "/a%5Eb", "/a%7Cb": "/a%7Cb",
	} {
		if got := sectionMenuBarePath(in); got != want {
			t.Errorf("sectionMenuBarePath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSectionMenuResolvesHrefsLikeTheBrowser(t *testing.T) {
	items := []SectionItem{
		{Label: "All", Href: "/orders"}, {Label: "Open", Href: "?status=open"},
		{Label: "Café", Href: "/search?q=café"}, {Label: "Tea", Href: "/search?q=tea"}, {Label: "Here", Href: "/docs/../here"},
	}
	for current, want := range map[string]string{"/orders?status=open": "Open", "/search?q=caf%C3%A9": "Café", "/here": "Here"} {
		if got := activeLabel(SectionMenuConfig{CurrentPath: current, Groups: []SectionGroup{{Label: "G", Items: items}}}); got != want {
			t.Errorf("on %s: got %q want %q", current, got, want)
		}
	}
	for href, want := range map[string]string{
		"?status=open": "/orders/list?status=open", "x/./y": "/orders/x/y", "../z": "/z", "/a/%2e%2E/b": "/b",
		"/a/b/..": "/a", "/a\\b": "/a/b", `?q=a b"<>'{}|^`: "/orders/list?q=a%20b%22%3C%3E%27{}|^", "/x?": "/x",
		"/q?a=%26&b=é": "/q?a=%26&b=%C3%A9", "https://other.test/y": "https://other.test/y",
	} {
		if got := sectionMenuURLKey("", "/orders/list?status=open", href); got != want {
			t.Errorf("sectionMenuURLKey(%q) = %q, want %q", href, got, want)
		}
	}
}

func TestSectionMenuKeysSameOriginHrefsByPath(t *testing.T) {
	origin := sectionMenuRequestOrigin(render.WithRequestOrigin(context.Background(), "https://Example.com:443"))
	if origin != "https://example.com" {
		t.Fatalf("request origin = %q", origin)
	}
	for href, want := range map[string]string{
		"https://example.com/orders?status=open": "/orders?status=open", "HTTPS://EXAMPLE.COM:443/a/../orders": "/orders",
		"//example.com/orders?status=open": "/orders?status=open", "https://example.com": "/", "https://example.com?x=1": "/?x=1",
		"https://user@example.com/orders": "/orders", "http://example.com/orders": "http://example.com/orders",
		"https://example.com:8443/orders": "https://example.com:8443/orders", "https://other.test/orders": "https://other.test/orders",
		"//other.test/orders": "//other.test/orders", "mailto:a@example.com": "mailto:a@example.com",
	} {
		if got := sectionMenuURLKey(origin, "/orders", href); got != want {
			t.Errorf("sectionMenuURLKey(%q) = %q, want %q", href, got, want)
		}
	}
	if sectionMenuURLKey("", "/orders", "https://example.com/orders") != "https://example.com/orders" || sectionMenuOrigin("HTTP", "Example.com:80") != "http://example.com" {
		t.Error("origin fallback mismatch")
	}
}

func TestSectionMenuOriginReadsPortAsNumber(t *testing.T) {
	for _, tc := range []struct{ scheme, host, want string }{
		{"http", "example.com:080", "http://example.com"}, {"https", "example.com:0443", "https://example.com"},
		{"http", "127.0.0.1:08080", "http://127.0.0.1:8080"}, {"http", "example.com:", "http://example.com"},
		{"http", "example.com:443", "http://example.com:443"}, {"http", "[::1]:0080", "http://[::1]"},
		{"http", "[::1]", "http://[::1]"}, {"http", "example.com:65536", ""}, {"http", "example.com:+80", ""},
		{"http", "example.com:8o", ""}, {"http", ":80", ""},
	} {
		if got := sectionMenuOrigin(tc.scheme, tc.host); got != tc.want {
			t.Errorf("sectionMenuOrigin(%s, %s) = %q, want %q", tc.scheme, tc.host, got, tc.want)
		}
	}
	origin := sectionMenuRequestOrigin(render.WithRequestOrigin(context.Background(), "http://127.0.0.1:8080"))
	if sectionMenuURLKey(origin, "/orders", "http://127.0.0.1:08080/orders?status=open") != "/orders?status=open" ||
		sectionMenuURLKey(origin, "/orders", "http://127.0.0.1:99999/orders") != "http://127.0.0.1:99999/orders" {
		t.Error("port URLKey mismatch")
	}
}

func TestSectionMenuMarksSameOriginAbsoluteTab(t *testing.T) {
	ctx := render.WithRequestQuery(render.WithRequestPath(render.WithRequestOrigin(context.Background(), "http://127.0.0.1:8080"), "/orders"), "status=open")
	for open, want := range map[string]string{"http://127.0.0.1:8080/orders?status=open": "Open", "//127.0.0.1:8080/orders?status=open": "All"} {
		cfg := SectionMenuConfig{Ctx: ctx, Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{{Label: "All", Href: "/orders"}, {Label: "Open", Href: open}}}}}
		if got := activeLabel(cfg); got != want {
			t.Errorf("%s: got %q want %s", open, got, want)
		}
	}
}

func TestSectionMenuFragmentQuestionIsNoQuery(t *testing.T) {
	cfg := SectionMenuConfig{CurrentPath: "/orders?page=2", Groups: []SectionGroup{{Label: "G", Items: []SectionItem{
		{Label: "Details", Href: "/orders#details?spec"}, {Label: "Ask", Href: "/ask"},
	}}}}
	if got := activeLabel(cfg); got != "Details" {
		t.Errorf("got %q, want Details", got)
	}
}

func TestSectionMenuMarksOnlyTheExactQueryTab(t *testing.T) {
	tabs := func(current string) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: current, Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{
			{Label: "All", Href: "/orders"}, {Label: "Open", Href: "/orders?status=open"}, {Label: "Customers", Href: "/customers"},
		}}}}
	}
	for _, tc := range []struct{ path, want string }{
		{"/orders?status=open", "Open"}, {"/orders", "All"}, {"/orders/", "All"}, {"/orders?page=2", ""}, {"/customers?page=2", "Customers"},
	} {
		if h := string(SectionMenu(tabs(tc.path))); strings.Count(h, `aria-current="page"`) > 1 {
			t.Errorf("%s: multiple current links", tc.path)
		}
		if got := activeLabel(tabs(tc.path)); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.path, got, tc.want)
		}
	}
	plain := SectionMenuConfig{CurrentPath: "/ask?page=2", Groups: []SectionGroup{{Items: []SectionItem{{Label: "Ask", Href: "/ask"}}}}}
	if resolved, _ := resolveSectionMenuActive(plain); !resolved.Groups[0].Items[0].Active {
		t.Error("query-less link lost current on query state")
	}
	grouped := SectionMenuConfig{CurrentPath: "/orders?status=open", Groups: []SectionGroup{
		{Label: "All orders", Href: "/orders", Items: []SectionItem{{Label: "Help", Href: "/help"}}},
		{Label: "Filters", Items: []SectionItem{{Label: "Open", Href: "/orders?status=open"}}},
	}}
	if strings.Count(string(SectionMenu(grouped)), `aria-current="page"`) != 1 {
		t.Error("group label and query tab both marked current")
	}
}

func TestSectionMenuReadsTheRequestQuery(t *testing.T) {
	for _, tc := range []struct{ path, query, want string }{
		{"/orders", "status=open", "Open"}, {"/orders", "page=2", ""}, {"/orders", "", "All"},
	} {
		ctx := render.WithRequestQuery(render.WithRequestPath(context.Background(), tc.path), tc.query)
		cfg := SectionMenuConfig{Ctx: ctx, Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{
			{Label: "All", Href: "/orders"}, {Label: "Open", Href: "/orders?status=open"},
		}}}}
		if got := activeLabel(cfg); got != tc.want || strings.Count(string(SectionMenu(cfg)), `aria-current="page"`) > 1 {
			t.Errorf("%s?%s: got %q want %q", tc.path, tc.query, got, tc.want)
		}
	}
}

func TestSectionMenuHeadingYieldsToAnyItem(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  SectionMenuConfig
		want string
	}{
		{"heading and item, one group", SectionMenuConfig{CurrentPath: "/orders?status=open", Groups: []SectionGroup{
			{Label: "Open orders", Href: "/orders/?status=open", Items: []SectionItem{{Label: "Open", Href: "/orders?status=open"}}},
		}}, `>Open</a>`},
		{"heading before later item", SectionMenuConfig{CurrentPath: "/orders?status=open", Groups: []SectionGroup{
			{Label: "Open orders", Href: "/orders/?status=open", Items: []SectionItem{{Label: "Help", Href: "/help"}}},
			{Label: "Filters", Items: []SectionItem{{Label: "Open", Href: "/orders?status=open"}}},
		}}, `>Open</a>`},
		{"two headings", SectionMenuConfig{CurrentPath: "/orders", Groups: []SectionGroup{
			{Label: "First", Href: "/orders", Items: []SectionItem{{Label: "Help", Href: "/help"}}},
			{Label: "Second", Href: "/orders/", Items: []SectionItem{{Label: "Docs", Href: "/docs"}}},
		}}, `>First</a>`},
	} {
		h := string(SectionMenu(tc.cfg))
		at := strings.Index(h, `aria-current="page"`)
		end := strings.Index(h[max(0, at):], "</a>")
		if strings.Count(h, `aria-current="page"`) != 1 || at < 0 || end < 0 || !strings.Contains(h[at:at+end+4], tc.want) {
			t.Errorf("%s: current link not %s:\n%s", tc.name, tc.want, h)
		}
	}
}

func TestSectionMenuURLKeyEdgeHrefs(t *testing.T) {
	for href, want := range map[string]string{
		"/orders//": "/orders/", "?status=open #x": "/orders/list?status=open%20",
		"https://other.test/y?a b#f": "https://other.test/y?a b", "v1_0:guide": "/orders/v1_0:guide",
	} {
		if got := sectionMenuURLKey("", "/orders/list?status=open", href); got != want {
			t.Errorf("sectionMenuURLKey(%q) = %q, want %q", href, got, want)
		}
	}
	for p, want := range map[string]bool{
		"https:": true, "web+app:x": true, "a.b-c:x": true, "v1_0:guide": false, "1a:x": false, ":x": false, "/a:b": false,
	} {
		if got := sectionMenuHasScheme(p); got != want {
			t.Errorf("sectionMenuHasScheme(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestSectionMenuSkipsHrefLessLinks(t *testing.T) {
	cfg := SectionMenuConfig{CurrentPath: "/a/b", Groups: []SectionGroup{{Label: "G", Items: []SectionItem{
		{Label: "Backslash", Href: `/a\b`}, {Label: "Slash", Href: "/a/b"},
	}}}}
	if got := activeLabel(cfg); got != "Slash" {
		t.Errorf("got %q, want Slash", got)
	}
}

func TestSectionMenuOriginHostValidationAndIPv6(t *testing.T) {
	for _, tc := range []struct{ scheme, host, want string }{
		{"http", ":8080", ""}, {"http", "example.com:8080:080", ""}, {"http", "example.com:8080:", ""},
		{"http", "[::1", ""}, {"http", "::1]", ""}, {"http", "[127.0.0.1]:8080", ""}, {"http", "[fe80::1%eth0]:8080", ""},
		{"http", "[0:0:0:0:0:0:0:1]:08080", "http://[::1]:8080"}, {"http", "[0:0:0:0:0:0:0:1]:0080", "http://[::1]"},
		{"https", "[2001:0db8:0000:0000:0001::1]:0443", "https://[2001:db8::1:0:0:1]"},
		{"http", "127.1:8080", "http://127.0.0.1:8080"}, {"http", "127%2E0%2E0%2E1:8080", "http://127.0.0.1:8080"},
		{"http", "0x7f.0.0.1:8080", "http://127.0.0.1:8080"}, {"http", "0177.0.0.1:8080", "http://127.0.0.1:8080"},
		{"http", "2130706433:8080", "http://127.0.0.1:8080"}, {"http", "127.0.0.1.:8080", "http://127.0.0.1:8080"},
		{"http", "127.0.0.256:8080", ""}, {"http", "127.0.0.08:8080", ""}, {"http", "a.1:8080", ""},
	} {
		if got := sectionMenuOrigin(tc.scheme, tc.host); got != tc.want {
			t.Errorf("sectionMenuOrigin(%q, %q) = %q, want %q", tc.scheme, tc.host, got, tc.want)
		}
	}
	if a, b := sectionMenuOrigin("http", "[::ffff:127.0.0.1]:8080"), sectionMenuOrigin("http", "[::ffff:7f00:1]:8080"); a == "" || a != b {
		t.Errorf("IPv4-mapped IPv6 origins differ: %q vs %q", a, b)
	}
	for _, tc := range []struct {
		origin, href, want string
		ext                bool
	}{
		{"http://127.0.0.1:8080", "http:/orders?status=open", "/orders?status=open", false},
		{"http://127.0.0.1:8080", "http:?status=open", "/orders?status=open", false},
		{"http://127.0.0.1:8080", "https:/orders?status=open", "https:/orders?status=open", true},
		{"http://example.com", "http:///example.com/orders", "/orders", false},
		{"http://example.com", "///example.com/orders", "/orders", false},
		{"http://xn--bcher-kva.example", "http://bücher.example/orders", "/orders", false},
		{"http://127.0.0.1", "http://127。1/orders", "/orders", false},
		{"http://example.com", "http:/url://ref", "/url://ref", false},
	} {
		if got, ext := sectionMenuResolve(tc.origin, "/orders", tc.href); got != tc.want || ext != tc.ext {
			t.Errorf("sectionMenuResolve(%q, %q) = (%q, %v), want (%q, %v)", tc.origin, tc.href, got, ext, tc.want, tc.ext)
		}
	}
	ipv6Ctx := render.WithRequestOrigin(render.WithRequestQuery(render.WithRequestPath(context.Background(), "/orders"), "status=open"), "http://[::1]:8080")
	if activeLabel(SectionMenuConfig{Ctx: ipv6Ctx, Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{
		{Label: "All", Href: "/orders"}, {Label: "Open", Href: "http://[0:0:0:0:0:0:0:1]:08080/orders?status=open"},
	}}}}) != "Open" {
		t.Error("canonical IPv6 absolute tab did not match Open")
	}
	badCtx := render.WithRequestOrigin(render.WithRequestQuery(render.WithRequestPath(context.Background(), "/orders"), "status=open"), "http://example.com:8080")
	if activeLabel(SectionMenuConfig{Ctx: badCtx, Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{
		{Label: "All", Href: "/orders"}, {Label: "Open", Href: "http://example.com:8080:080/orders?status=open"},
	}}}}) != "All" {
		t.Error("malformed double-port authority matched Open")
	}
}

func TestSectionMenuSpeaksCtx(t *testing.T) {
	cfg := SectionMenuConfig{Filter: true, Groups: []SectionGroup{{Label: "Docs", Items: []SectionItem{{Label: "Intro", Href: "/intro"}}}}}
	assertContainsAll(t, string(SectionMenu(cfg)), "Sections", "Filter", "No matches")
	cfg.Ctx = frenchInteractive()
	assertContainsAll(t, string(SectionMenu(cfg)), "Rubriques", "Filtrer", "Aucun résultat")
}

func TestSectionMenuDefaultLabelSpeaksCtx(t *testing.T) {
	cfg := SectionMenuConfig{DrawerName: "docs-nav", Groups: []SectionGroup{{Label: "Docs", Items: []SectionItem{{Label: "Intro", Href: "/intro"}}}}}
	assertContainsAll(t, string(SectionMenu(cfg))+string(sectionMenuDrawerSlot{cfg: cfg}.Render()), ">Menu<")
	cfg.Ctx = frenchInteractive()
	fr := string(SectionMenu(cfg)) + string(sectionMenuDrawerSlot{cfg: cfg}.Render())
	if strings.Contains(fr, "Menu") || strings.Count(fr, "Sommaire") < 2 {
		t.Errorf("French default label mismatch:\n%s", fr)
	}
}

func TestSectionMenuSheetSpeaksTheRequestLocale(t *testing.T) {
	cfg := SectionMenuConfig{DrawerName: "docs-nav", Groups: []SectionGroup{{Label: "Docs", Items: []SectionItem{{Label: "Intro", Href: "/intro"}}}}}
	assertContainsAll(t, string(sectionMenuDrawerSlot{cfg: cfg}.RenderCtx(frenchInteractive())), "Sommaire")
}

func TestPhoneSheetCloseSpeaksCtx(t *testing.T) {
	cfg := PhoneSheetConfig{ID: "s", Title: "Menu"}
	assertContainsAll(t, string(PhoneSheet(cfg, render.Text("body"))), `aria-label="Close"`)
	cfg.Ctx = frenchInteractive()
	assertContainsAll(t, string(PhoneSheet(cfg, render.Text("body"))), `aria-label="Fermer"`)
}

func TestSheetPillNeedsName(t *testing.T) {
	mustPanic(t, "requires Name", func() { SheetPill(SheetPillConfig{Opens: "w"}) })
}

func TestSheetPillNeedsOneOpener(t *testing.T) {
	mustPanic(t, "exactly one", func() { SheetPill(SheetPillConfig{Name: "Menu"}) })
	mustPanic(t, "exactly one", func() { SheetPill(SheetPillConfig{Name: "Menu", Opens: "w", Popover: "p"}) })
}

func TestSheetPillOpensWidgetOrPopover(t *testing.T) {
	if w := string(SheetPill(SheetPillConfig{Name: "Menu", Opens: "nav-sheet"})); !strings.Contains(w, `data-cui-open="nav-sheet"`) || strings.Contains(w, "popovertarget") {
		t.Errorf("Opens mismatch:\n%s", w)
	}
	if p := string(SheetPill(SheetPillConfig{Name: "Menu", Popover: "toc-sheet"})); !strings.Contains(p, `popovertarget="toc-sheet"`) || strings.Contains(p, "data-cui-open") {
		t.Errorf("Popover mismatch:\n%s", p)
	}
}

func TestSheetPillLabelFallsBackToName(t *testing.T) {
	assertContainsAll(t, string(SheetPill(SheetPillConfig{Name: "On this page", Popover: "p"})),
		`<span class="cui-sheet-pill__sr">On this page: </span>`,
		`<span class="cui-sheet-pill__label">On this page</span>`,
		`<span class="cui-sheet-pill__detail"></span>`)
}

func TestSheetPillInlineOrBar(t *testing.T) {
	mustPanic(t, "Inline and Bar are exclusive", func() { SheetPill(SheetPillConfig{Name: "Menu", Popover: "p", Inline: true, Bar: true}) })
}

func TestPhoneSheetTopMarksBarAndSheet(t *testing.T) {
	assertContainsAll(t, string(PhoneSheet(PhoneSheetConfig{ID: "toc-sheet", Title: "On this page", Top: true}, "<ol></ol>")),
		`class="cui-phone-sheet cui-phone-sheet--top"`, `class="cui-sheet-pill cui-sheet-pill--bar"`)
}

func TestSheetPillUnknownSwapPanics(t *testing.T) {
	mustPanic(t, "SheetPill unknown SwapAt", func() { SheetPill(SheetPillConfig{Name: "Menu", Opens: "w", SwapAt: "xl"}) })
}

func TestSheetPillCSSPerSwap(t *testing.T) {
	assertContainsAll(t, sheetPillCSS(style.Theme{}),
		"@media (min-width: 900px) {\n  [data-cui-comp=\"cui-sheet-pill\"]:where(:not(.cui-sheet-pill--swap-md, .cui-sheet-pill--swap-lg)) { display: none; }",
		"@media (min-width: 48rem) {\n  [data-cui-comp=\"cui-sheet-pill\"]:where(.cui-sheet-pill--swap-md) { display: none; }",
		"@media (max-width: 63.99rem) {\n  body:has([data-cui-comp=\"cui-sheet-pill\"]:where(.cui-sheet-pill--swap-lg):not(.cui-sheet-pill--inline, .cui-sheet-pill--bar))",
		`:root:has([data-cui-comp="cui-sheet-pill"]:where(.cui-sheet-pill--swap-lg).cui-sheet-pill--bar) { --ui-sheet-bar-offset:`)
}

func TestPhoneSheetNeedsIDAndTitle(t *testing.T) {
	mustPanic(t, "requires ID", func() { PhoneSheet(PhoneSheetConfig{Title: "T"}, "") })
	mustPanic(t, "requires Title", func() { PhoneSheet(PhoneSheetConfig{ID: "s"}, "") })
}

func TestPhoneSheetWiresPillToPopover(t *testing.T) {
	assertContainsAll(t, string(PhoneSheet(PhoneSheetConfig{ID: "toc-sheet", Title: "On this page", SwapAt: SwapMD}, "<ol></ol>")),
		`class="cui-phone-sheet cui-phone-sheet--swap-md"`, `class="cui-sheet-pill cui-sheet-pill--swap-md"`,
		`popovertarget="toc-sheet"`, `aria-labelledby="toc-sheet-title" class="cui-phone-sheet__sheet" id="toc-sheet" popover="auto" role="dialog"`,
		`<span class="cui-sheet-head__title" id="toc-sheet-title">On this page</span>`,
		`popovertarget="toc-sheet" popovertargetaction="hide"`, `<div class="cui-phone-sheet__body"><ol></ol></div>`)
}

func TestPhoneSheetCSSFlowsAboveSwap(t *testing.T) {
	assertContainsAll(t, phoneSheetCSS(style.Theme{}),
		"@media (min-width: 48rem) {\n  [data-cui-comp=\"cui-phone-sheet\"]:where(.cui-phone-sheet--swap-md) .cui-phone-sheet__sheet,\n  [data-cui-comp=\"cui-phone-sheet\"]:where(.cui-phone-sheet--swap-md) .cui-phone-sheet__body { display: contents; }")
}

func TestPhoneSheetClosesAtOnceWithoutOverlay(t *testing.T) {
	css := phoneSheetCSS(style.Theme{})
	want := "@supports not (overlay: auto) {\n  [data-cui-comp=\"cui-phone-sheet\"] .cui-phone-sheet__sheet:not(:popover-open),\n  [data-cui-comp=\"cui-phone-sheet\"].cui-phone-sheet--top .cui-phone-sheet__sheet:not(:popover-open) { transition: none; }\n}"
	i := strings.Index(css, want)
	if i < 0 || strings.LastIndex(css, `.cui-phone-sheet--top .cui-phone-sheet__sheet {`) > i {
		t.Fatalf("overlay fallback rule missing or outweighed:\n%s", css)
	}
}

func TestSectionMenuSheetGroupHeadingLinks(t *testing.T) {
	sheet := func(collapsed, active bool) string {
		return string(sectionMenuDrawerSlot{cfg: SectionMenuConfig{DrawerName: "x", Groups: []SectionGroup{{
			Label: `R&D "lab"`, Href: "/lab", Eyebrow: "01", Collapsed: collapsed,
			Items: []SectionItem{{Label: "Notes", Href: "/lab/notes", Active: active}},
		}}}}.Render())
	}
	const label = `R&amp;D &quot;lab&quot;`
	for _, tc := range []struct{ collapsed, active, open bool }{
		{false, false, true}, {true, false, false}, {true, true, true},
	} {
		details := `<details data-hui-disclosure="">`
		if tc.open {
			details = `<details data-hui-disclosure="" open="">`
		}
		want := `<div aria-label="` + label + `" class="cui-section-menu__group" role="group">` +
			`<div class="cui-section-menu__group-summary"><span class="cui-section-menu__eyebrow">01</span>` +
			`<a class="cui-section-menu__group-label" data-cui-activelink="" href="/lab">` + label + `</a>` +
			`<span class="cui-section-menu__count">1</span></div>` +
			details + `<summary aria-label="` + label + `" class="cui-section-menu__group-summary">` + string(sectionMenuChevron) + `</summary>`
		if h := sheet(tc.collapsed, tc.active); !strings.Contains(h, want) {
			t.Errorf("collapsed %v, active item %v:\n got %s\nwant %s", tc.collapsed, tc.active, h, want)
		}
	}
}

func TestSectionMenuEscapesItsClassAndID(t *testing.T) {
	cfg := sampleMenu()
	cfg.Class, cfg.ID = `mine" onclick="x`, `menu"><b>`
	h := string(SectionMenu(cfg))
	for _, want := range []string{` mine&quot; onclick=&quot;x"`, ` id="menu&quot;&gt;&lt;b&gt;"`} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %s in:\n%s", want, h)
		}
	}
}

func TestSectionMenuLinksNeedAnAddressAndALabel(t *testing.T) {
	for _, tc := range []struct {
		item SectionItem
		want string
	}{
		{SectionItem{Label: "Home"}, "html: Link requires Href"},
		{SectionItem{Href: "/"}, "html: Link requires Text"},
	} {
		func() {
			defer func() {
				if got := recover(); got != tc.want {
					t.Errorf("%+v panicked with %v, want %q", tc.item, got, tc.want)
				}
			}()
			SectionMenu(SectionMenuConfig{Groups: []SectionGroup{{Label: "G", Items: []SectionItem{tc.item}}}})
		}()
	}
}
