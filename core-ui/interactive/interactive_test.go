package interactive

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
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
