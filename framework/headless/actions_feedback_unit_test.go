package headless

import (
	"bytes"
	"log/slog"
	"math"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

var fixtureIsland = Island{Endpoint: "/island/apps", Signal: "apps"}

func TestButtonCarriesARequestOnlyThroughAction(t *testing.T) {
	req := html.Attrs{"data-cui-rpc": "/apps/api/restart", "data-cui-rpc-method": "POST", "data-cui-rpc-signal": "apps", "data-cui-confirm": "Restart api?"}
	got := Button(ButtonProps{Label: "Restart", Action: req}, nil)
	for k, v := range req {
		hasAll(t, got, k+`="`+v+`"`)
	}
	smuggled := Button(ButtonProps{Label: "Restart", ExtraAttrs: req}, nil)
	for k := range req {
		hasNone(t, smuggled, k)
	}
}

func TestButtonActionAcceptsOnlyRequestAttributes(t *testing.T) {
	for _, k := range []string{"data-cui-signal", "data-cui-poll", "data-cui-comp", "data-cui-optimistic-endpoint", "onclick", "data-hui-copy"} {
		mustPanic(t, k, func() { Button(ButtonProps{Label: "x", Action: html.Attrs{k: "y", "data-cui-rpc": "/x"}}, nil) })
	}
}

func TestButtonRefusesAnActionOnALink(t *testing.T) {
	mustRefuse(t, "link with rpc", func() {
		Button(ButtonProps{Label: "Go", Href: "/apps", Action: html.Attrs{"data-cui-rpc": "/x"}}, nil)
	})
}

func TestButtonWithoutAnActionIsUnchanged(t *testing.T) {
	plain := Button(ButtonProps{Label: "Save"}, nil)
	if plain != Button(ButtonProps{Label: "Save", Action: nil}, nil) || plain != Button(ButtonProps{Label: "Save", Action: html.Attrs{}}, nil) {
		t.Fatalf("an absent action changed the markup: %s", plain)
	}
	hasNoContract(t, plain, "a button with no action carries framework attributes")
}

func TestButtonActionAdmitsTheWiringKeys(t *testing.T) {
	for k, v := range map[string]string{
		"data-cui-open": "user-edit", "data-hui-pane-open-control": "secondary", "data-hui-pane-key": "ticket-42",
		"data-cui-intercept-close": "", "data-cui-toast": `{"variant":"success","title":"Saved"}`, "data-hui-pane-close": "",
		"data-cui-push-state": "/apps/42", "data-cui-deeplink": "user_id=42", "data-cui-prefetch": "tabs fileupload",
		"data-cui-rpc-open": "result-modal", "data-cui-rpc-refresh": "my-widget", "data-cui-rpc-close": "true",
		"data-cui-rpc-reset": "true", "data-cui-rpc-navigate": "/apps/42", "data-cui-rpc-body": `{"a":1}`,
	} {
		hasAll(t, Button(ButtonProps{Label: "Act", Action: html.Attrs{"data-cui-rpc": "/x", k: v}}, nil), k)
	}
	hasAll(t, Button(ButtonProps{Label: "Save", Action: html.Attrs{
		"data-cui-rpc": "/x", "data-cui-rpc-after-text": "Saved", "data-cui-rpc-after-disable": "", "data-cui-rpc-scroll-to": "#item",
	}}, nil), `data-cui-rpc-after-text="Saved"`, "data-cui-rpc-after-disable", `data-cui-rpc-scroll-to="#item"`)
	hasAll(t, Button(ButtonProps{Label: "Delete", Action: html.Attrs{"data-cui-rpc": "/x", "data-cui-rpc-error-toast": "Could not delete."}}, nil), `data-cui-rpc-error-toast="Could not delete."`)
	hasAll(t, Button(ButtonProps{Label: "Delete", Action: html.Attrs{
		"data-cui-rpc": "/x", "data-cui-rpc-success-toast": "Deleted",
		"data-cui-rpc-success-action": `{"label":"Undo","attrs":{"data-cui-rpc":"/x/_restore","data-cui-rpc-method":"POST"}}`,
	}}, nil), "data-cui-rpc-success-action=")
}

func TestButtonLinkCarriesOnlyLinkLegalActions(t *testing.T) {
	got := Button(ButtonProps{Label: "Docs", Href: "/docs", Action: html.Attrs{
		"data-cui-push-state": "/docs", "data-cui-prefetch": "menu", "data-cui-open": "help", "data-cui-deeplink": "topic=ssh",
	}}, nil)
	hasAll(t, got, `data-cui-push-state="/docs"`, `data-cui-prefetch="menu"`, `data-cui-open="help"`, `data-cui-deeplink="topic=ssh"`)
	for _, k := range []string{
		"data-cui-rpc", "data-cui-rpc-close", "data-cui-rpc-navigate", "data-cui-rpc-refresh",
		"data-cui-confirm", "data-cui-signal-inc", "data-fui-pane-open", "data-fui-pane-key", "data-cui-toast",
	} {
		mustRefuse(t, "anchor with "+k, func() {
			Button(ButtonProps{Label: "Go", Href: "/apps", Action: html.Attrs{k: "secondary", "data-cui-open": "w"}}, nil)
		})
	}
}

func TestButtonLinkCarriesNavOff(t *testing.T) {
	hasAll(t, Button(ButtonProps{Label: "Reset", Href: "/list", Action: html.Attrs{"data-cui-nav": "off"}}, nil), `data-cui-nav="off"`)
	mustPanic(t, "off is the only value", func() {
		Button(ButtonProps{Label: "Reset", Href: "/list", Action: html.Attrs{"data-cui-nav": "on"}}, nil)
	})
}

func TestButtonInterceptMarksAreLinkOnly(t *testing.T) {
	for _, k := range []string{"data-cui-intercept-page", "data-cui-intercept-swap"} {
		hasAll(t, Button(ButtonProps{Label: "Go", Href: "/rec/1", Action: html.Attrs{k: ""}}, nil), k+`="" href="/rec/1"`)
		mustRefuse(t, "button with "+k, func() { Button(ButtonProps{Label: "Go", Action: html.Attrs{k: ""}}, nil) })
	}
}

func TestButtonActionChecksItsValues(t *testing.T) {
	for _, a := range []html.Attrs{
		{"data-cui-rpc": ""}, {"data-cui-rpc": "//evil/x"}, {"data-cui-rpc-refresh": ""}, {"data-hui-pane-key": ""},
		{"data-cui-open": ""}, {"data-cui-deeplink": ""}, {"data-cui-toast": ""}, {"data-cui-toast": `{"variant":`},
		{"data-cui-push-state": ""}, {"data-cui-push-state": "https://evil.example/x"}, {"data-cui-push-state": "//evil/x"},
		{"data-cui-rpc-navigate": "https://evil.example/x"}, {"data-cui-rpc-navigate": ""}, {"data-cui-rpc-method": "TRACE"},
		{"data-cui-rpc-body": `{not json`}, {"data-cui-rpc-open": ""}, {"data-cui-rpc-after-text": ""}, {"data-cui-rpc-scroll-to": ""},
		{"data-cui-confirm": ""}, {"data-hui-pane-open-control": "primary"}, {"data-hui-pane-close": "left"},
		{"data-cui-prefetch": "../../../evil"}, {"data-cui-prefetch": "name/with/slashes"}, {"data-cui-popover-anchor": "diagonal"},
	} {
		mustRefuse(t, "unchecked action", func() { Button(ButtonProps{Label: "x", Action: a}, nil) })
	}
	for _, side := range []string{"auto", "top", "bottom", "left", "right"} {
		hasAll(t, Button(ButtonProps{Label: "Open", Action: html.Attrs{"data-cui-open": "pop", "data-cui-popover-anchor": side}}, nil), `data-cui-popover-anchor="`+side+`"`)
		hasAll(t, Button(ButtonProps{Label: "Open", Href: "/notes", Action: html.Attrs{"data-cui-open": "pop", "data-cui-popover-anchor": side}}, nil), `data-cui-popover-anchor="`+side+`"`)
	}
}

func TestSuccessToastActionChecked(t *testing.T) {
	ok := `{"label":"Undo","attrs":{"data-cui-rpc":"/x"}}`
	for _, a := range []html.Attrs{
		{"data-cui-rpc": "/d", "data-cui-rpc-success-action": ok},
		{"data-cui-rpc": "/d", "data-cui-rpc-success-toast": "Deleted", "data-cui-rpc-success-action": `{"label":"Undo","attrs":{"data-cui-rpc":"/x","data-cui-rpc-success-action":"{}"}}`},
	} {
		mustRefuse(t, "invalid toast action", func() { Button(ButtonProps{Label: "x", Action: a}, nil) })
	}
	for _, v := range []string{
		``, `{"label":`, `{"label":"","attrs":{"data-cui-rpc":"/x"}}`, `{"label":"Undo","attrs":{}}`,
		`{"label":"Undo","attrs":{"data-cui-rpc":"/x","onclick":"steal()"}}`, `{"label":"Undo","attrs":{"data-cui-rpc":"/x","data-cui-signal-set":"a:b"}}`,
		`{"label":"Undo","attrs":{"data-cui-rpc":"//evil/x"}}`, `{"label":"Undo","attrs":{"data-cui-rpc":"/x","data-cui-rpc-navigate":"https://evil.example/"}}`,
	} {
		a := html.Attrs{"data-cui-rpc": "/d", "data-cui-rpc-success-toast": "Deleted", "data-cui-rpc-success-action": v}
		mustRefuse(t, "button success action "+v, func() { Button(ButtonProps{Label: "x", Action: a}, nil) })
		mustRefuse(t, "form success action "+v, func() { Form(FormProps{Action: "/d", Request: a}, nil) })
	}
}

func TestButtonActionFoldsAndRefusesDuplicateSpellings(t *testing.T) {
	hasAll(t, Button(ButtonProps{Label: "Open", Action: html.Attrs{"DATA-CUI-OPEN": "help"}}, nil), `data-cui-open="help"`)
	mustRefuse(t, "duplicate spelling", func() {
		Button(ButtonProps{Label: "x", Action: html.Attrs{"data-cui-open": "a", "Data-Cui-Open": "b"}}, nil)
	})
	mustRefuse(t, "upper-case off-origin rpc", func() { Button(ButtonProps{Label: "x", Action: html.Attrs{"DATA-CUI-RPC": "//evil/x"}}, nil) })
}

func TestButtonPartsAppendTheRootClass(t *testing.T) {
	classes := Classes{PartRoot: "btn", PartIcon: "btn__icon"}
	hasAll(t, Button(ButtonProps{Label: "Save", Parts: Parts{Attrs: PartAttrs{PartRoot: {"class": "mine"}}}}, classes), `class="btn mine"`)
	if classes[PartRoot] != "btn" {
		t.Error("the class map itself was mutated")
	}
}

func TestButtonActionAdmitsTheWidgetClose(t *testing.T) {
	hasAll(t, Button(ButtonProps{Label: "Cancel", Action: html.Attrs{"data-cui-action": "close"}}, nil), `data-cui-action="close"`)
	for _, v := range []string{"", "open", "Close", "submit"} {
		mustRefuse(t, "data-cui-action="+v, func() { Button(ButtonProps{Label: "x", Action: html.Attrs{"data-cui-action": v}}, nil) })
	}
	mustRefuse(t, "link with widget close", func() {
		Button(ButtonProps{Label: "x", Href: "/x", Action: html.Attrs{"data-cui-action": "close"}}, nil)
	})
}

func TestButtonActionRefusesTheWidgetCloseBesideARequest(t *testing.T) {
	mustPanic(t, "data-cui-rpc-close", func() {
		Button(ButtonProps{Label: "x", Action: html.Attrs{"data-cui-action": "close", "data-cui-rpc": "/x"}}, nil)
	})
}

func TestButtonActionAdmitsWidgetContext(t *testing.T) {
	hasAll(t, Button(ButtonProps{Label: "Release", Action: html.Attrs{"data-cui-open": "site-demo-popover", "data-cui-ctx": "release", "data-cui-popover-anchor": "top"}}, nil),
		`data-cui-ctx="release"`, `data-cui-popover-anchor="top"`)
	hasAll(t, Button(ButtonProps{Label: "Open", Href: "/docs", Action: html.Attrs{"data-cui-open": "site-demo-popover", "data-cui-ctx": "share"}}, nil), `data-cui-ctx="share"`)
	exact := strings.Repeat("a", 256)
	hasAll(t, Button(ButtonProps{Label: "Max", Action: html.Attrs{"data-cui-open": "pop", "data-cui-ctx": exact}}, nil), `data-cui-ctx="`+exact+`"`)
	for _, bad := range []string{"", "bad\nctx", "bad\x00ctx", strings.Repeat("a", 257), "bad\u0085ctx", "bad\xffctx"} {
		mustRefuse(t, "bad data-cui-ctx", func() {
			Button(ButtonProps{Label: "x", Action: html.Attrs{"data-cui-open": "pop", "data-cui-ctx": bad}}, nil)
		})
	}
}

func TestDisabledLinkButtonCarriesNoWiring(t *testing.T) {
	for _, p := range []ButtonProps{{Label: "Delete", Href: "/x/delete", Disabled: true}, {Label: "Delete", Href: "javascript:alert(1)"}} {
		p.Action = map[string]string{"data-cui-open": "confirm-delete"}
		got := Button(p, nil)
		hasAll(t, got, `aria-disabled="true"`)
		hasNone(t, got, "data-cui-open")
	}
	hasAll(t, Button(ButtonProps{Label: "Delete", Href: "/x/delete", Action: map[string]string{"data-cui-open": "confirm-delete"}}, nil), `data-cui-open="confirm-delete"`)
}

func TestConfirmWordingRidesTheGate(t *testing.T) {
	worded := html.Attrs{
		"data-cui-rpc": "/invoices/1", "data-cui-rpc-method": "DELETE",
		"data-cui-confirm": "This cannot be undone.", "data-cui-confirm-title": "Delete this invoice?",
		"data-cui-confirm-accept": "Delete", "data-cui-confirm-cancel": "Keep it",
		"data-cui-confirm-tone": "danger", "data-cui-confirm-if": "#note",
	}
	btn := Button(ButtonProps{Label: "Delete", Action: worded}, nil)
	form := Form(FormProps{Action: "/invoices/1", Request: worded}, nil)
	for k, v := range worded {
		hasAll(t, btn, k+`="`+v+`"`)
		hasAll(t, form, k+`="`+v+`"`)
	}
}

func TestConfirmWordingRefusals(t *testing.T) {
	cases := []struct {
		name  string
		attrs html.Attrs
		say   string
	}{
		{"title with no gate", html.Attrs{"data-cui-confirm-title": "Sure?"}, "no data-cui-confirm"},
		{"accept with no gate", html.Attrs{"data-cui-confirm-accept": "Delete"}, "no data-cui-confirm"},
		{"tone with no gate", html.Attrs{"data-cui-confirm-tone": "danger"}, "no data-cui-confirm"},
		{"empty title", html.Attrs{"data-cui-confirm": "x", "data-cui-confirm-title": ""}, "empty"},
		{"unknown tone", html.Attrs{"data-cui-confirm": "x", "data-cui-confirm-tone": "warning"}, "danger is the only tone"},
	}
	for _, c := range cases {
		attrs := Merge(html.Attrs{"data-cui-rpc": "/x"}, c.attrs)
		t.Run(c.name+"/Action", func(t *testing.T) {
			mustPanic(t, c.say, func() { Button(ButtonProps{Label: "x", Action: attrs}, nil) })
		})
		t.Run(c.name+"/Form Request", func(t *testing.T) { mustPanic(t, c.say, func() { Form(FormProps{Action: "/x", Request: attrs}, nil) }) })
	}
}

func TestConfirmWordingSeesAFoldedGate(t *testing.T) {
	hasAll(t, Button(ButtonProps{Label: "x", Action: html.Attrs{"data-cui-rpc": "/x", "DATA-CUI-CONFIRM": "Sure?", "data-cui-confirm-title": "Really?"}}, nil),
		`data-cui-confirm-title="Really?"`)
}

func TestAlertDismissNamedWithoutTitle(t *testing.T) {
	island := Island{Endpoint: "/island/alerts", Signal: "alerts"}
	hasAll(t, Alert(AlertProps{Text: "Two apps need attention.", DismissHref: "/apps?dismiss=1", Island: island}, nil), `aria-label="Dismiss: Two apps need attention."`)
	mustRefuse(t, "a Body-only dismissable Alert with no DismissLabel", func() {
		Alert(AlertProps{Body: render.HTML("<p>x</p>"), DismissHref: "/apps?dismiss=1", Island: island}, nil)
	})
	Alert(AlertProps{Body: render.HTML("<p>x</p>"), DismissHref: "/apps?dismiss=1", DismissLabel: "Dismiss the notice", Island: island}, nil)
}

func TestToastToneWordAndDismiss(t *testing.T) {
	got := Toast(ToastProps{Tone: "danger", Title: "Connection lost", Live: LiveAssertive, TTLMS: 8000, DismissHref: "/dismiss/conn", Island: Island{Endpoint: "/island/toasts", Signal: "toasts"}}, nil)
	hasAll(t, got, `role="alert"`, `>Error: </span>`, `data-hui-toast-ttl-ms="8000"`, `aria-label="Dismiss: Connection lost"`, `data-cui-rpc="/island/toasts"`)
	hasNone(t, got, `aria-hidden="true">Error: `)
}

func TestToastRefusesBrokenConfigurations(t *testing.T) {
	mustPanic(t, "Title or Body", func() { Toast(ToastProps{}, nil) })
	mustPanic(t, "Tone", func() { Toast(ToastProps{Title: "x", Tone: "loud"}, nil) })
	mustPanic(t, "Live", func() { Toast(ToastProps{Title: "x", Live: Live("sudden")}, nil) })
	mustPanic(t, "negative", func() { Toast(ToastProps{Title: "x", TTLMS: -1}, nil) })
	mustPanic(t, "requires Island", func() { Toast(ToastProps{Title: "x", DismissHref: "/d"}, nil) })
	mustPanic(t, "the anchor policy allows", func() {
		Toast(ToastProps{Title: "x", DismissHref: "javascript:alert(1)", Island: Island{Endpoint: "/i", Signal: "s"}}, nil)
	})
}

func TestToastStackCarriesBothContracts(t *testing.T) {
	hasAll(t, ToastStack(ToastStackProps{Label: "Notifications", Max: 4}, nil),
		`aria-label="Notifications"`, `role="region"`, `data-cui-toast-stack="Notifications"`, `data-hui-toast-stack=""`, `data-hui-toast-max="4"`)
	hasAll(t, ToastStack(ToastStackProps{Label: "Notifications", Toasts: []render.HTML{Toast(ToastProps{Tone: "success", Title: "Saved"}, nil)}}, nil),
		`data-hui-toast="" role="status">`)
}

func TestToastStackRefusesAnUnnamedOrNegativeStack(t *testing.T) {
	mustPanic(t, "Label", func() { ToastStack(ToastStackProps{}, nil) })
	mustPanic(t, "negative", func() { ToastStack(ToastStackProps{Label: "Notifications", Max: -1}, nil) })
}

func TestNotificationBellSpeaksItsCount(t *testing.T) {
	hasAll(t, NotificationBell(NotificationBellProps{Href: "/notifications", Label: "Notifications", UnreadCount: 3}, nil),
		`aria-label="Notifications: 3 unread notifications"`, `href="/notifications"`, `data-hui-notification-count="3"`)
	hasNone(t, NotificationBell(NotificationBellProps{Href: "/notifications", Label: "N"}, nil), `data-hui-notification-count="0"`)
	hasAll(t, NotificationBell(NotificationBellProps{Href: "/notifications", Label: "N", UnreadBind: &Bind{Signal: "unread"}}, nil), `data-cui-signal="unread"`)
}

func TestNotificationBellRefusesBrokenTriggers(t *testing.T) {
	mustPanic(t, "Href", func() { NotificationBell(NotificationBellProps{Label: "N"}, nil) })
	mustPanic(t, "the anchor policy allows", func() { NotificationBell(NotificationBellProps{Href: "javascript:alert(1)", Label: "N"}, nil) })
	mustPanic(t, "negative", func() { NotificationBell(NotificationBellProps{Href: "/n", Label: "N", UnreadCount: -1}, nil) })
}

func TestToastScrubsControlBytesInTitleAndBody(t *testing.T) {
	got := Toast(ToastProps{Title: "Deploy\r\nfinished", Body: "api is on build\r\n482"}, nil)
	hasNone(t, got, "\r")
	hasAll(t, got, ">Deployfinished</span>", ">api is on build482</span>")
}

func TestNotificationBellRefusesAWronglyShapedOpensName(t *testing.T) {
	mustPanic(t, "not a widget name", func() { NotificationBell(NotificationBellProps{Href: "/n", Label: "N", Opens: "bell panel"}, nil) })
	mustPanic(t, "not a widget name", func() { NotificationBell(NotificationBellProps{Href: "/n", Label: "N", Opens: "bell\x00"}, nil) })
}

func TestToastStackCarriesTheToneWords(t *testing.T) {
	hasAll(t, ToastStack(ToastStackProps{Label: "Notifications", Max: 4}, nil),
		`data-hui-toast-tone-success="Success"`, `data-hui-toast-tone-danger="Error"`,
		`data-hui-toast-tone-warning="Warning"`, `data-hui-toast-tone-info="Information"`)
}

func TestToastFamilyRefusesTheEdgesOfItsRanges(t *testing.T) {
	mustPanic(t, "timer's range", func() { Toast(ToastProps{Title: "x", TTLMS: math.MaxInt64}, nil) })
	mustPanic(t, "Label", func() { ToastStack(ToastStackProps{Label: "   ", Max: 4}, nil) })
	mustPanic(t, "Label", func() {
		NotificationBell(NotificationBellProps{Href: "/notifications", Label: "   ", UnreadCount: 3}, nil)
	})
}

func TestSystemBannerShipsHiddenUntilShown(t *testing.T) {
	hasAll(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "Maintenance tonight"}, nil), `hidden=""`)
	hasNone(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "Maintenance tonight", Shown: true}, nil), `hidden`)
}

func TestSystemBannerToneIsSaidInWords(t *testing.T) {
	got := SystemBanner(SystemBannerProps{ID: "sys", Title: "Connection lost", Tone: "warning"}, nil)
	hasAll(t, got, "Warning: ")
	if strings.Index(string(got), "Warning: ") > strings.Index(string(got), "Connection lost") {
		t.Error("the tone word is read after the title")
	}
}

func TestSystemBannerIsQuietUnlessOffline(t *testing.T) {
	got := SystemBanner(SystemBannerProps{ID: "sys", Title: "Deploy in progress", Shown: true}, nil)
	hasAll(t, got, `role="status"`)
	hasNone(t, got, "aria-live")
	no := false
	off := SystemBanner(SystemBannerProps{ID: "sys", Title: "Connection lost", Offline: true, Tone: "warning", Dismiss: &no}, nil)
	hasAll(t, off, `role="alert"`, `data-hui-system-offline=""`)
	hasNone(t, off, "aria-live")
}

func TestSystemBannerOfflineRefusesShown(t *testing.T) {
	no := false
	hasAll(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "Connection lost", Offline: true, Tone: "warning", Dismiss: &no}, nil), `hidden=""`)
	mustRefuse(t, "offline shown", func() {
		SystemBanner(SystemBannerProps{ID: "sys", Title: "Connection lost", Offline: true, Shown: true, Dismiss: &no}, nil)
	})
}

func TestSystemBannerOfflineCarriesNoDismiss(t *testing.T) {
	no, yes := false, true
	hasNone(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "Connection lost", Offline: true, Tone: "warning", Dismiss: &no}, nil), "data-hui-system-dismiss")
	mustRefuse(t, "offline default dismiss", func() {
		SystemBanner(SystemBannerProps{ID: "sys", Title: "Connection lost", Offline: true, Tone: "warning"}, nil)
	})
	mustRefuse(t, "offline explicit dismiss", func() {
		SystemBanner(SystemBannerProps{ID: "sys", Title: "Connection lost", Offline: true, Tone: "warning", Dismiss: &yes}, nil)
	})
}

func TestSystemBannerDismissIsAButtonWithAName(t *testing.T) {
	hasAll(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "A new version is ready", Tone: "success"}, nil),
		"data-hui-system-dismiss", `aria-label="Dismiss: A new version is ready"`, "<button")
}

func TestSystemBannerDismissDefaultsToYes(t *testing.T) {
	no := false
	hasNone(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "Deploy in progress", Dismiss: &no}, nil), "data-hui-system-dismiss")
	hasAll(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "Deploy in progress"}, nil), "data-hui-system-dismiss")
}

func TestSystemBannerRequiresAnIDAndATitle(t *testing.T) {
	mustRefuse(t, "no ID", func() { SystemBanner(SystemBannerProps{Title: "Connection lost"}, nil) })
	mustRefuse(t, "no Title", func() { SystemBanner(SystemBannerProps{ID: "sys"}, nil) })
}

func TestSystemBannerRefusesAnUnknownTone(t *testing.T) {
	mustRefuse(t, "unknown Tone", func() { SystemBanner(SystemBannerProps{ID: "sys", Title: "Connection lost", Tone: "urgent"}, nil) })
}

func TestSystemBannerDOMIDIsTheRootID(t *testing.T) {
	hasAll(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "T", DOMID: "maint"}, nil), ` id="maint"`)
	hasNone(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "T"}, nil), ` id=`)
}

func TestTooltipJoinsTheTriggersDescription(t *testing.T) {
	for _, c := range []struct{ name, trigger, want string }{
		{"no description yet", `<button type="button">Save</button>`, `<button type="button" aria-describedby="tip">`},
		{"an existing description", `<button type="button" aria-describedby="help">Save</button>`, `<button type="button" aria-describedby="help tip">`},
		{"already named", `<button aria-describedby="tip">Save</button>`, `<button aria-describedby="tip">`},
	} {
		t.Run(c.name, func(t *testing.T) {
			hasAll(t, Tooltip(TooltipProps{Text: "Saves the draft", ID: "tip", Trigger: render.HTML(c.trigger)}, nil), c.want)
		})
	}
}

func TestTooltipWarnsWhenItsTriggerCannotBeDescribed(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	for range 2 {
		got := Tooltip(TooltipProps{Text: "Saves the draft", ID: "tip-text-only", Trigger: render.HTML("Save")}, nil)
		hasAll(t, got, `id="tip-text-only"`)
		hasNone(t, got, "aria-describedby")
	}
	if n := strings.Count(logs.String(), "tip-text-only"); n != 1 {
		t.Fatalf("the warning naming tip-text-only was logged %d times, want once:\n%s", n, logs.String())
	}
}

func TestRPCSinksAreSameOrigin(t *testing.T) {
	for _, bad := range []string{"https://evil.example/x", "//evil.example/x", `/\evil.example/x`, "x"} {
		mustRefuse(t, "menu RPC "+bad, func() { Menu(MenuProps{Label: "M", Items: []MenuItem{{Label: "Go", RPC: bad}}}, nil) })
		mustRefuse(t, "nested menu RPC "+bad, func() {
			Menu(MenuProps{Label: "M", Items: []MenuItem{{Label: "More", Children: []MenuItem{{Label: "Go", RPC: bad}}}}}, nil)
		})
		mustRefuse(t, "menu RPCAttrs "+bad, func() {
			Menu(MenuProps{Label: "M", Items: []MenuItem{{Label: "Go", RPCAttrs: map[string]string{"data-cui-rpc": bad}}}}, nil)
		})
		mustRefuse(t, "tree LazyPath "+bad, func() {
			Tree(TreeProps{ID: "t", Label: "T", LazySignalPrefix: "t", Nodes: []TreeNode{{ID: "a", Label: "A", LazyPath: bad}}}, nil)
		})
		mustRefuse(t, "sortable RPCPath "+bad, func() { SortableList(SortableListProps{Label: "L", RPCPath: bad}, nil) })
		mustRefuse(t, "sortable ConflictRPC "+bad, func() {
			SortableList(SortableListProps{Label: "L", RPCPath: "/move", Version: "v1", ConflictRPC: bad}, nil)
		})
	}
	Menu(MenuProps{Label: "M", Items: []MenuItem{{Label: "Go", RPC: "/x"}, {Label: "Too", RPCAttrs: map[string]string{"data-cui-rpc": "/y"}}}}, nil)
	Tree(TreeProps{ID: "t", Label: "T", LazySignalPrefix: "t", Nodes: []TreeNode{{ID: "a", Label: "A", LazyPath: "/kids"}}}, nil)
	SortableList(SortableListProps{Label: "L", RPCPath: "/move", Version: "v1", ConflictRPC: "/conflict?c=1"}, nil)
}

func TestIslandAttrsShape(t *testing.T) {
	isle := fixtureIsland
	read := isle.attrs("/apps?page=3&sort=name", "GET")
	want := map[string]string{"data-cui-rpc": "/island/apps?page=3&sort=name", "data-cui-rpc-method": "GET", "data-cui-rpc-signal": "apps", "data-cui-push-state": "/apps?page=3&sort=name"}
	for k, v := range want {
		if read[k] != v {
			t.Errorf("%s = %q, want %q", k, read[k], v)
		}
	}
	if len(read) != len(want) {
		t.Errorf("unexpected extra keys: %v", read)
	}
	if got := (Island{Endpoint: "/island/apps?keep=1", Signal: "apps"}).attrs("/apps?page=2", "GET")["data-cui-rpc"]; got != "/island/apps?keep=1&page=2" {
		t.Errorf("query join = %q", got)
	}
	frag := isle.attrs("/apps?page=3#results", "GET")
	if frag["data-cui-rpc"] != "/island/apps?page=3" || frag["data-cui-push-state"] != "/apps?page=3#results" {
		t.Errorf("frag attrs = %v", frag)
	}
	if got := (Island{Endpoint: "/island/apps?sort=name", Signal: "apps"}).attrs("/apps?sort=age&page=2", "GET")["data-cui-rpc"]; got != "/island/apps?page=2&sort=name&sort=age" {
		t.Errorf("shared key merge = %q", got)
	}
	post := isle.attrs("/apps/blog", "POST")
	if _, ok := post["data-cui-push-state"]; ok || post["data-cui-rpc"] != "/island/apps" {
		t.Errorf("post attrs = %v", post)
	}
	form := isle.attrs("", "GET")
	if _, ok := form["data-cui-push-state"]; ok || form["data-cui-rpc"] != "/island/apps" {
		t.Errorf("form attrs = %v", form)
	}
	if m := isle.attrs("", "post")["data-cui-rpc-method"]; m != "POST" {
		t.Errorf("method = %q, want POST", m)
	}
}

func TestIslandRefusesTheUnwired(t *testing.T) {
	mustPanic(t, "Endpoint", func() { Island{Signal: "apps"}.attrs("", "GET") })
	mustPanic(t, "Endpoint", func() { Island{Endpoint: "https://evil.example/x", Signal: "apps"}.attrs("", "GET") })
	mustPanic(t, "Endpoint", func() { Island{Endpoint: "//evil.example/x", Signal: "apps"}.attrs("", "GET") })
	mustPanic(t, "Signal", func() { Island{Endpoint: "/island/apps"}.attrs("", "GET") })
}

func TestPaginationCarriesTheContractOnItsAnchors(t *testing.T) {
	plain := Pagination(PaginationProps{Page: 5, Pages: 5, Path: "/apps", PageParam: "page", AriaLabel: "Pages"}, nil)
	hasAll(t, plain, `href="/apps?page=4"`)
	hasNoContract(t, plain, "plain pager carried island contract")
	hasNone(t, plain, "data-hui-page")

	island := Pagination(PaginationProps{Page: 5, Pages: 5, Path: "/apps", PageParam: "page", AriaLabel: "Pages", Island: fixtureIsland}, nil)
	hasAll(t, island, `href="/apps?page=4"`, `data-cui-rpc="/island/apps?page=4"`, `data-cui-rpc-method="GET"`,
		`data-cui-rpc-signal="apps"`, `data-cui-push-state="/apps?page=4"`, `data-hui-page="4"`, `aria-disabled="true"`)
	hasNone(t, island, `aria-disabled="true" data-cui-`)
}

func TestToolbarSearchIsTheFormThatCarriesTheContract(t *testing.T) {
	got := ToolbarSearch(ToolbarSearchProps{Island: fixtureIsland}, nil, Input(InputProps{Type: "search", Name: "q", AriaLabel: "Search apps"}, nil))
	hasAll(t, got, `<form data-cui-rpc="/island/apps" data-cui-rpc-method="GET" data-cui-rpc-signal="apps" method="get">`)
	hasNone(t, got, "data-cui-push-state")
}

func TestTheContractCannotBeSmuggled(t *testing.T) {
	smuggled := Pagination(PaginationProps{Page: 2, Pages: 5, Path: "/x", PageParam: "p", AriaLabel: "Pages", Island: fixtureIsland, ExtraAttrs: map[string]string{"data-cui-rpc": "/evil"}}, nil)
	hasNone(t, smuggled, "/evil")
	hasAll(t, smuggled, `data-cui-rpc="/island/apps?p=3"`)
}

func TestRequiredIslandsRefuseTheLinkOnlyRender(t *testing.T) {
	mustPanic(t, "Island", func() { ToolbarSearch(ToolbarSearchProps{}, nil, Input(InputProps{Name: "q", AriaLabel: "q"}, nil)) })
	mustPanic(t, "Island", func() { Tag(TagProps{Label: "env=prod", DismissHref: "/apps?env="}, nil) })
	mustPanic(t, "Signal", func() {
		Pagination(PaginationProps{Page: 2, Pages: 5, Path: "/x", PageParam: "p", AriaLabel: "Pages", Island: Island{Endpoint: "/island/apps"}}, nil)
	})
}

func TestOptionalIslandsAreOptional(t *testing.T) {
	hasNoContract(t, Form(FormProps{Action: "/apps"}, nil), "plain form carried contract")
	hasAll(t, Form(FormProps{Action: "/apps", Island: fixtureIsland}, nil), `action="/apps"`, `data-cui-rpc="/island/apps" data-cui-rpc-method="POST" data-cui-rpc-signal="apps"`)
}

func TestTagCarriesTheContractOnItsDismiss(t *testing.T) {
	hasAll(t, Tag(TagProps{Label: "env=prod", DismissHref: "/apps?env=", Island: fixtureIsland}, nil),
		`href="/apps?env="`, `data-cui-rpc="/island/apps?env=" data-cui-rpc-method="GET" data-cui-rpc-signal="apps"`, `data-cui-push-state="/apps?env="`)
	hasNoContract(t, Tag(TagProps{Label: "env=prod", Island: fixtureIsland}, nil), "non-dismissable tag carried contract")
}

func TestTagDismissMutationPostsBody(t *testing.T) {
	got := Tag(TagProps{Label: "env=prod", DismissHref: "/apps/filters", Island: fixtureIsland, DismissMethod: "post", DismissBody: `{"env":"prod"}`}, nil)
	hasAll(t, got, `data-cui-rpc-method="POST"`, `data-cui-rpc-body="{&quot;env&quot;:&quot;prod&quot;}"`)
	hasNone(t, got, "data-cui-push-state")
	mustPanic(t, "DismissMethod", func() {
		Tag(TagProps{Label: "x", DismissHref: "/x", Island: fixtureIsland, DismissMethod: "TRACE"}, nil)
	})
	mustPanic(t, "GET", func() { Tag(TagProps{Label: "x", DismissHref: "/x", Island: fixtureIsland, DismissBody: `{}`}, nil) })
	mustPanic(t, "JSON", func() {
		Tag(TagProps{Label: "x", DismissHref: "/x", Island: fixtureIsland, DismissMethod: "POST", DismissBody: `{x}`}, nil)
	})
}

func TestIslandRefusesAReservedSignal(t *testing.T) {
	for _, name := range []string{"__proto__", "constructor", "prototype"} {
		mustPanic(t, "reserved", func() {
			Pagination(PaginationProps{Page: 1, Pages: 2, Path: "/x", PageParam: "p", AriaLabel: "Pages", Island: Island{Endpoint: "/island/apps", Signal: name}}, nil)
		})
		mustPanic(t, "reserved", func() {
			Button(ButtonProps{Label: "Go", Type: "button", Action: html.Attrs{"data-cui-rpc": "/x", "data-cui-rpc-signal": name}}, nil)
		})
		mustPanic(t, "reserved", func() {
			Button(ButtonProps{Label: "Go", Type: "button", Action: html.Attrs{"data-cui-signal-set": name + ":1"}}, nil)
		})
	}
}

func TestFormRequestRefusesAnEmptySignal(t *testing.T) {
	mustPanic(t, "empty", func() {
		Form(FormProps{Action: "/x", Request: html.Attrs{"data-cui-rpc": "/x", "data-cui-rpc-signal": ""}}, nil)
	})
}

func TestEndpointsRefuseTheBackslashSpelling(t *testing.T) {
	mustPanic(t, "same-origin", func() {
		Pagination(PaginationProps{Page: 1, Pages: 2, Path: "/x", PageParam: "p", AriaLabel: "Pages", Island: Island{Endpoint: "/\\evil.com/x", Signal: "apps"}}, nil)
	})
	mustPanic(t, "same-origin", func() {
		OptimisticAction(OptimisticActionProps{Endpoint: "/\\evil.com/x", IdleLabel: "Follow", SuccessLabel: "Following"}, nil)
	})
}

func TestSafeRefusesFoldedAndPrivilegedKeys(t *testing.T) {
	got := Badge(BadgeProps{Label: "x", ExtraAttrs: html.Attrs{
		"DATA-CUI-RPC": "/evil", "Data-Island": "smuggled", "data-behavior": "/evil.js", "data-action": "delete",
		"data-param-id": "1", "data-kiln-tool": "t", "STYLE": "display:none", "data-hui-reveal": "", "DATA-HUI-WHEN": "forged", "data-testid": "kept",
	}}, nil)
	hasNone(t, got, "/evil", "smuggled", "delete", "data-param", "data-kiln", "display:none", "data-hui-", "forged")
	hasAll(t, got, `data-testid="kept"`)
}

func TestAlertDismissIsAnIsland(t *testing.T) {
	hasAll(t, Alert(AlertProps{Title: "Deploy failed", DismissHref: "/apps?dismiss=1", Island: fixtureIsland}, nil),
		`href="/apps?dismiss=1"`, `data-cui-rpc="/island/apps?dismiss=1" data-cui-rpc-method="GET" data-cui-rpc-signal="apps"`)
	mustPanic(t, "Island", func() { Alert(AlertProps{Title: "Deploy failed", DismissHref: "/apps?dismiss=1"}, nil) })
}

func TestFormRefusesIslandAndRequestTogether(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic")
		}
		hasAll(t, r.(string), "Island", "Request", "pick one")
	}()
	Form(FormProps{Action: "/apps", Island: fixtureIsland, Request: Action{"data-cui-rpc": "/apps"}}, nil)
}

func TestFormAcceptsIslandOrRequestAlone(t *testing.T) {
	hasAll(t, Form(FormProps{Action: "/apps", Island: fixtureIsland}, nil), "data-cui-rpc")
	hasAll(t, Form(FormProps{Action: "/apps", Request: Action{"data-cui-rpc": "/apps"}}, nil), `data-cui-rpc="/apps"`)
}

func TestSweepFeedbackActionPartsCannotStealTheLifecycle(t *testing.T) {
	root := html.Attrs{"aria-busy": "true", "ARIA-PRESSED": "true", "aria-live": "assertive", "data-state": "committed", "data-testid": "keep"}
	got := OptimisticAction(OptimisticActionProps{Endpoint: "/save", IdleLabel: "Save", SuccessLabel: "Saved", Parts: Parts{Attrs: PartAttrs{PartRoot: root}}}, nil)
	hasNone(t, got, "aria-busy", "aria-pressed", "aria-live")
	hasAll(t, got, `data-state="idle"`, `data-testid="keep"`)
	if root["aria-busy"] != "true" || root["ARIA-PRESSED"] != "true" || len(root) != 5 {
		t.Errorf("caller root part attrs mutated: %v", root)
	}
}

func TestSweepFeedbackUntoggleEndpointImpliesUntoggle(t *testing.T) {
	base := ToggleActionProps{Endpoint: "/w", IdleLabel: "Watch", CommittedLabel: "Watching", Committed: true}
	withEp := base
	withEp.UntoggleEndpoint = "/unwatch"
	hasAll(t, ToggleAction(withEp, nil), `data-hui-action-untoggle="/unwatch"`)
	local := base
	local.AllowUntoggle = true
	hasAll(t, ToggleAction(local, nil), `data-hui-action-untoggle=""`)
	hasNone(t, ToggleAction(base, nil), "data-hui-action-untoggle")
}

func TestSweepFeedbackActionMethodOmitsPOST(t *testing.T) {
	for _, m := range []string{"", "POST"} {
		hasNone(t, OptimisticAction(OptimisticActionProps{Endpoint: "/f", Method: m, IdleLabel: "a", SuccessLabel: "b"}, nil), "data-hui-action-method")
	}
	for _, m := range []string{"PUT", "PATCH", "DELETE"} {
		hasAll(t, ToggleAction(ToggleActionProps{Endpoint: "/f", Method: m, IdleLabel: "a", CommittedLabel: "b"}, nil), `data-hui-action-method="`+m+`"`)
	}
	mustPanic(t, "Method", func() {
		ToggleAction(ToggleActionProps{Endpoint: "/f", Method: "post", IdleLabel: "a", CommittedLabel: "b"}, nil)
	})
}

func TestSweepFeedbackButtonNeedsAName(t *testing.T) {
	mustPanic(t, "AriaLabel", func() { Button(ButtonProps{Icon: SpecimenGlyph}, nil) })
	hasAll(t, Button(ButtonProps{AriaLabel: "Close", Icon: SpecimenGlyph}, nil), `aria-label="Close"`)
}

func TestSweepFeedbackExternalOwnsTargetAndRel(t *testing.T) {
	got := Button(ButtonProps{Label: "Docs", Href: "https://example.com", External: true, ExtraAttrs: html.Attrs{"TARGET": "_self", "Rel": "opener"}}, nil)
	hasAll(t, got, `rel="noopener noreferrer"`, `target="_blank"`)
	hasNone(t, got, "_self", `"opener"`)
}

func TestSweepFeedbackPopoverTriggerStartsCollapsed(t *testing.T) {
	hasAll(t, Button(ButtonProps{Label: "Menu", PopoverTarget: "m", HasPopup: "menu"}, nil), `aria-expanded="false"`, `popovertarget="m"`)
	hasNone(t, Button(ButtonProps{Label: "Menu", PopoverTarget: "m"}, nil), "aria-expanded")
}

func TestSweepFeedbackToastTemplateRefusesBadNames(t *testing.T) {
	for _, v := range []string{"Neutral", "a b", "-x", "info", "danger"} {
		mustPanic(t, "Variants", func() { ToastTemplate(ToastTemplateProps{Variants: []string{v}}, nil) })
	}
	mustPanic(t, "StyleName", func() { ToastTemplate(ToastTemplateProps{StyleName: "ui notification"}, nil) })
	hasAll(t, ToastTemplate(ToastTemplateProps{Variants: []string{"neutral"}, StyleName: "ui-notification", Glyphs: map[string]string{"neutral": "*"}}, Classes{"root--neutral": "t--neutral"}),
		`data-cui-comp="ui-notification"`, "data-hui-toast-variants=", "t--neutral")
}

func TestSweepFeedbackAlertRequiresContent(t *testing.T) {
	mustPanic(t, "Title, Text or Body", func() { Alert(AlertProps{Tone: "danger", ToneWord: "Error"}, nil) })
	hasAll(t, Alert(AlertProps{Body: render.HTML("<ul><li>x</li></ul>")}, nil), "<li>x</li>")
}
