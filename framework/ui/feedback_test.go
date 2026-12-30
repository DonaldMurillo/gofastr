package ui

import (
	"context"
	"encoding/json"
	"fmt"
	stdhtml "html"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	corehtml "github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

func TestBannerSkipsRenderOnDismissCookie(t *testing.T) {
	t.Parallel()
	cfg := BannerConfig{Title: "Notice", Dismissible: true, DismissID: "test-note"}

	if h := string(Banner(cfg)); !strings.Contains(h, "Notice") {
		t.Fatalf("banner should render without the dismiss cookie:\n%s", h)
	}
	rNo := httptest.NewRequest("GET", "/", nil)
	cfg.Ctx = app.WithRequest(rNo.Context(), rNo)
	if h := string(Banner(cfg)); !strings.Contains(h, "Notice") {
		t.Fatalf("banner should render when request lacks the cookie:\n%s", h)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: "gofastr.banner-dismiss.test-note", Value: "1"})
	cfg.Ctx = app.WithRequest(r.Context(), r)
	mustEq(t, string(Banner(cfg)), "")
	r2 := httptest.NewRequest("GET", "/", nil)
	r2.AddCookie(&http.Cookie{Name: "gofastr.banner-dismiss.other", Value: "1"})
	cfg.Ctx = app.WithRequest(r2.Context(), r2)
	mustContainS(t, string(Banner(cfg)), "Notice")
}

func TestBannersRenderTheirID(t *testing.T) {
	t.Parallel()
	mustContainS(t, string(Banner(BannerConfig{Title: "T", ID: "promo"})), ` id="promo"`)
	mustContainS(t, string(NetworkRetryBanner(NetworkRetryBannerConfig{HealthEndpoint: "/health", ID: "offline"})), ` id="offline"`)
}

var tooltipPopID = regexp.MustCompile(`role="tooltip"[^>]*\sid="([^"]*)"|\sid="([^"]*)"[^>]*role="tooltip"`)

func tooltipID(t *testing.T, h render.HTML) string {
	t.Helper()
	m := tooltipPopID.FindStringSubmatch(string(h))
	fatalIf(t, m == nil, "no tooltip pop id in %s", h)
	id := m[1] + m[2]
	if !strings.Contains(string(h), `aria-describedby="`+id+`"`) {
		t.Fatalf("trigger does not name pop %q: %s", id, h)
	}
	return id
}

func TestTooltipsGetDistinctIDs(t *testing.T) {
	t.Parallel()
	page := render.WithIDScope(context.Background())
	trigger := render.HTML(`<button>?</button>`)
	a := tooltipID(t, Tooltip(TooltipConfig{Text: "Need help?", Ctx: page}, trigger))
	b := tooltipID(t, Tooltip(TooltipConfig{Text: "Need help?", Ctx: page}, trigger))
	mustTrue(t, a != b, "two tooltips with one Text on a page share id %q", a)
	if up, down := tooltipID(t, Tooltip(TooltipConfig{Text: "👍"}, trigger)), tooltipID(t, Tooltip(TooltipConfig{Text: "👎"}, trigger)); up == down {
		t.Errorf("tooltips with different Text share id %q", up)
	}
}

func TestBannerRequiresTitle(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Banner(BannerConfig{}) })
}

func TestBannerRejectsUnknownVariant(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		fatalIf(t, r == nil, "Banner with unknown Variant should panic")
		msg, _ := r.(string)
		mustContainS(t, msg, "bogus")
	}()
	Banner(BannerConfig{Title: "x", Variant: BannerVariant("bogus")})
}

func TestBannerVariantsRoleSemantics(t *testing.T) {
	t.Parallel()
	info := string(Banner(BannerConfig{Title: "x", Variant: BannerInfo}))
	mustContainS(t, info, `role="status"`)
	mustNotContainS(t, info, `role="alert"`)

	success := string(Banner(BannerConfig{Title: "x", Variant: BannerSuccess}))
	mustContainS(t, success, `role="status"`)

	warn := string(Banner(BannerConfig{Title: "x", Variant: BannerWarn}))
	mustContainS(t, warn, `role="status"`, "Warning: ")
	mustContain(t, Banner(BannerConfig{Title: "x", Variant: BannerDanger}), "Error: ")
}

func TestBannerDismissibleEmitsButtonAndMarker(t *testing.T) {
	t.Parallel()
	h := string(Banner(BannerConfig{Title: "x", Dismissible: true, DismissID: "feature-X-2026"}))
	mustContainS(t, h, "data-hui-system-dismiss", `data-hui-system-id="feature-X-2026"`, `aria-label="Dismiss"`)
}

func TestBannerNotDismissibleByDefault(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Banner(BannerConfig{Title: "x"}), "data-hui-system-dismiss")
}

func TestBannerActionRenders(t *testing.T) {
	t.Parallel()
	mustContain(t, Banner(BannerConfig{Title: "Heads up", Action: Link(LinkConfig{Href: "/x", Text: "Go"})}), "fui-banner__action", `href="/x"`)
}

func TestBannerCSSAvoidsDecorativeSideStripe(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&bannerStyle)
	mustNotContainS(t, css, "border-left:", "border-left-color")
	mustContainS(t, css, "--ui-banner-accent")
}

func TestBannerExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := Banner(BannerConfig{Title: "Heads up", ExtraAttrs: map[string]string{"data-test": "hook", "role": "evil", "Class": "evil"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`, `role="status"`)
	mustNotContainS(t, root, "evil", `role="alert"`)
}

func TestBannerCSSStacksTheActionInNarrowContainers(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&bannerStyle)
	i := strings.Index(css, "@container fui-banner (inline-size <= 30rem)")
	fatalIf(t, i < 0, "bannerCSS has no narrow-container rule:\n%s", css)
	narrow := css[i:]
	mustContainS(t, narrow, ".fui-banner__action) { grid-column: 2 / 4; }", ".fui-banner__action {\n    grid-row: 3;", ".fui-banner__dismiss {\n    grid-row: 1 / span 3;")
}

func checkBellTriggerCombo(t *testing.T, ctx context.Context, cfg NotificationBellConfig, countWord string) {
	t.Helper()
	for _, count := range []int{0, 23} {
		for _, signal := range []string{"", "inbox.unread"} {
			cfg.UnreadCount, cfg.SignalUnread = count, signal
			trigger := string(NotificationBellTrigger(ctx, cfg))
			mustContainS(t, trigger,
				fmt.Sprintf(`aria-label="Inbox {{n}} &amp; news: %d %s"`, count, countWord),
				`data-hui-notification-count-fmt="{{n}} `+countWord+`"`,
				`data-hui-notification-label="Inbox {{n}} &amp; news"`, `data-cui-open="inbox"`)
			if got, want := strings.Contains(trigger, `fui-notification-bell__badge"`), count > 0 || signal != ""; got != want {
				t.Errorf("count %d signal %q: badge = %t, want %t", count, signal, got, want)
			}
		}
	}
}

func TestBellTriggerRequestLocale(t *testing.T) {
	french := frenchWords(map[i18n.Phrase]string{i18nui.HuiNotificationCount: "{{n}} notifications non lues", i18nui.NotificationEmpty: "Aucune notification"})
	cfg := NotificationBellConfig{Name: "inbox", Href: "/inbox", Label: "Inbox {{n}} & news", Ctx: french}
	mountedTrigger, body := NotificationBell(cfg)
	fatalIf(t, NotificationBellTrigger(french, cfg) != mountedTrigger, "constructor and request renderer disagree for the same context")
	for _, req := range []struct {
		ctx          context.Context
		count, empty string
	}{
		{context.Background(), "unread notifications", "No new notifications"},
		{french, "notifications non lues", "Aucune notification"},
		{nil, "unread notifications", "No new notifications"},
	} {
		checkBellTriggerCombo(t, req.ctx, cfg, req.count)
		mustContainS(t, renderBody(t, body, req.ctx), req.empty)
	}
}

func TestBellTriggerKeepsCallerText(t *testing.T) {
	t.Parallel()
	cfg := NotificationBellConfig{Name: "inbox", Href: "/inbox", Label: "Delivery alerts", EmptyText: "All delivered"}
	ctx := frenchWords(map[i18n.Phrase]string{i18nui.NotificationEmpty: "Aucune notification"})
	_, body := NotificationBell(cfg)
	mustContainS(t, string(NotificationBellTrigger(ctx, cfg)), `aria-label="Delivery alerts: 0 unread notifications"`)
	if rendered := renderBody(t, body, ctx); !strings.Contains(rendered, ">Delivery alerts<") || !strings.Contains(rendered, ">All delivered<") {
		t.Errorf("request body discarded caller text: %s", rendered)
	}
}

func TestConfirmActionTrigger(t *testing.T) {
	t.Parallel()
	trigger, _ := ConfirmAction(ConfirmActionConfig{Name: "delete-user-1", TriggerLabel: "Delete", Title: "Delete user?", Body: "Permanent.", RPCPath: "/users/1/delete"})
	out := string(trigger)
	wants := []string{`<button`, `data-cui-open="delete-user-1"`, `fui-button fui-button--danger`, `>Delete</button>`}
	for _, w := range wants {
		mustContainS(t, out, w)
	}
}

func TestConfirmActionPanics(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cfg  ConfirmActionConfig
	}{
		{"no name", ConfirmActionConfig{TriggerLabel: "X", Title: "T", Body: "B", RPCPath: "/x"}},
		{"no trigger label", ConfirmActionConfig{Name: "n", Title: "T", Body: "B", RPCPath: "/x"}},
		{"no title", ConfirmActionConfig{Name: "n", TriggerLabel: "X", Body: "B", RPCPath: "/x"}},
		{"no body", ConfirmActionConfig{Name: "n", TriggerLabel: "X", Title: "T", RPCPath: "/x"}},
		{"no rpc", ConfirmActionConfig{Name: "n", TriggerLabel: "X", Title: "T", Body: "B"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mustPanic(t, func() { ConfirmAction(c.cfg) })
		})
	}
}

func TestConfirmActionVariant(t *testing.T) {
	t.Parallel()
	trigger, _ := ConfirmAction(ConfirmActionConfig{Name: "save-draft", TriggerLabel: "Save", TriggerVariant: "primary", Title: "Save?", Body: "Now?", RPCPath: "/save"})
	mustContain(t, trigger, "fui-button--primary")
}

func TestConfirmActionSlotRendersAlertdialog(t *testing.T) {
	t.Parallel()
	_, b := ConfirmAction(ConfirmActionConfig{Name: "delete-row-9", TriggerLabel: "Delete", Title: "Delete row?", Body: "This cannot be undone.", RPCPath: "/row/9"})
	d := b.Definition()
	mustTrue(t, d.Role == "alertdialog", "expected Role=alertdialog, got %q", d.Role)
	mustTrue(t, d.LabelledBy == "delete-row-9-title", "expected LabelledBy id, got %q", d.LabelledBy)
	mustTrue(t, d.DescribedBy == "delete-row-9-body", "expected DescribedBy id, got %q", d.DescribedBy)
	mustTrue(t, d.Hidden, "expected Hidden=true")
	mustTrue(t, d.Backdrop, "expected Backdrop=true (Modal default)")
	mustTrue(t, d.CloseOnEscape, "expected CloseOnEscape=true (Modal default)")
	fatalIf(t, len(d.Slots) != 1 || d.Slots[0].Name != "body", "expected one body slot, got %+v", d.Slots)
	body := string(d.Slots[0].Component.Render())
	wants := []string{
		`id="delete-row-9-title"`, `id="delete-row-9-body"`, `Delete row?`, `This cannot be undone.`, `data-cui-rpc-close="`, `data-cui-rpc="/row/9"`,
		`data-cui-rpc-method="POST"`, `fui-button--danger`, `fui-button--ghost`,
	}
	for _, w := range wants {
		mustContainS(t, body, w)
	}
	mustNotContainS(t, body, "autofocus")
}

func TestConfirmActionCancelUsesWidgetCloseAction(t *testing.T) {
	t.Parallel()
	_, modal := ConfirmAction(ConfirmActionConfig{Name: "delete-item", TriggerLabel: "Delete", Title: "Delete item?", Body: "Cannot undo.", RPCPath: "/items/1"})
	body := string(modal.Definition().Slots[0].Component.Render())
	cancelIdx := strings.Index(body, ">Cancel<")
	fatalIf(t, cancelIdx < 0, "Cancel button missing:\n%s", body)
	cancelTag := substringFromTag(body, "<button", cancelIdx)
	mustContainS(t, cancelTag, `data-cui-action="close"`)
	mustNotContainS(t, cancelTag, "data-cui-rpc-close")
}

func substringFromTag(html, tagOpen string, idx int) string {
	start := strings.LastIndex(html[:idx], tagOpen)
	if start < 0 {
		return ""
	}
	end := strings.Index(html[start:], ">")
	if end < 0 {
		return html[start:]
	}
	return html[start : start+end+1]
}

func TestConfirmActionAutofocusConfirm(t *testing.T) {
	t.Parallel()
	_, b := ConfirmAction(ConfirmActionConfig{
		Name: "apply-1", TriggerLabel: "Apply", TriggerVariant: "primary", Title: "Apply?", Body: "Looks good?",
		RPCPath: "/apply", AutofocusConfirm: true,
	})
	body := string(b.Definition().Slots[0].Component.Render())
	dangerTag := substringFromTag(body, "<button", strings.Index(body, "fui-button--danger"))
	ghostTag := substringFromTag(body, "<button", strings.Index(body, "fui-button--ghost"))
	mustContainS(t, dangerTag, "autofocus")
	mustNotContainS(t, ghostTag, "autofocus")
}

func TestConfirmActionSuccessSignal(t *testing.T) {
	t.Parallel()
	_, b := ConfirmAction(ConfirmActionConfig{
		Name: "delete-row-1", TriggerLabel: "Delete", Title: "Delete row?", Body: "Permanent.", RPCPath: "/row/1/delete",
		SuccessSignal: "row-list",
	})
	body := string(b.Definition().Slots[0].Component.Render())
	dangerTag := substringFromTag(body, "<button", strings.Index(body, "fui-button--danger"))
	mustContainS(t, dangerTag, `data-cui-rpc-signal="row-list"`)
	ghostTag := substringFromTag(body, "<button", strings.Index(body, "fui-button--ghost"))
	mustNotContainS(t, ghostTag, "data-cui-rpc-signal")
}

func TestConfirmActionNoSignalByDefault(t *testing.T) {
	t.Parallel()
	_, b := ConfirmAction(ConfirmActionConfig{Name: "fire-and-forget", TriggerLabel: "Go", Title: "Go?", Body: "Now?", RPCPath: "/go"})
	body := string(b.Definition().Slots[0].Component.Render())
	mustNotContainS(t, body, "data-cui-rpc-signal")
}

func TestConfirmActionSuccessSignalRejectedNames(t *testing.T) {
	t.Parallel()
	bad := []string{`x"],[data-cui-signal="secret`, `na"me`, `with space`, `hash#`, `dot.name`, `[bracket]`, `preserved"quote`, `non-ascii-é`, `back\slash`}
	for _, name := range bad {
		t.Run("bad/"+name, func(t *testing.T) {
			defer func() {
				mustTrue(t, recover() != nil, "expected panic for unsafe SuccessSignal name %q", name)
			}()
			ConfirmAction(ConfirmActionConfig{Name: "x", TriggerLabel: "Delete", Title: "T", Body: "B", RPCPath: "/x", SuccessSignal: name})
		})
	}
	good := []string{"row-list", "opt_delete_list", "a", "A1", "n4", "list-1", "_underscore", "dash-"}
	for _, name := range good {
		t.Run("good/"+name, func(t *testing.T) {
			_, _ = ConfirmAction(ConfirmActionConfig{Name: "x", TriggerLabel: "Delete", Title: "T", Body: "B", RPCPath: "/x", SuccessSignal: name})
		})
	}
}

func TestConfirmActionExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	_, b := ConfirmAction(ConfirmActionConfig{
		Name: "delete-x", TriggerLabel: "Delete", Title: "Delete?", Body: "Sure?", RPCPath: "/x",
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	body := string(b.Definition().Slots[0].Component.Render())
	root := body[:strings.Index(body, ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func consentTestConfig(ctx context.Context) ConsentBannerConfig {
	return ConsentBannerConfig{
		Ctx: ctx, Title: "Cookies on this site", Body: "We use optional cookies for analytics.", PolicyHref: "/cookies",
		PolicyLabel: "Cookie policy", Action: "/__gofastr/consent", Return: "/pricing?plan=pro",
		Categories: []ConsentCategory{
			{Name: "necessary", Label: "Strictly necessary", Help: "Keeps you signed in.", Checked: true, Locked: true},
			{Name: "analytics", Label: "Analytics", Help: "Counts visits."},
			{Name: "ads", Label: "Advertising", Help: "Shows ads."},
		},
	}
}

func parseConsent(t *testing.T, s string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(s))
	mustNoErr(t, err)
	return doc
}

func consentAttr(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val, true
		}
	}
	return "", false
}

func consentWalk(n *html.Node, fn func(*html.Node)) {
	fn(n)
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		consentWalk(c, fn)
	}
}

func consentInside(n *html.Node, tag string) bool {
	for p := n.Parent; p != nil; p = p.Parent {
		if p.Type == html.ElementNode && p.Data == tag {
			return true
		}
	}
	return false
}

func consentButtons(doc *html.Node) []*html.Node {
	var out []*html.Node
	consentWalk(doc, func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "button" {
			if name, _ := consentAttr(n, "name"); name == "choice" {
				out = append(out, n)
			}
		}
	})
	return out
}

func TestConsentRejectAsProminentAsAccept(t *testing.T) {
	t.Parallel()
	doc := parseConsent(t, string(ConsentBanner(consentTestConfig(context.Background()))))
	var reject, accept *html.Node
	order := []string{}
	for _, b := range consentButtons(doc) {
		v, _ := consentAttr(b, "value")
		order = append(order, v)
		switch v {
		case "reject":
			reject = b
		case "accept":
			accept = b
		}
	}
	fatalIf(t, reject == nil || accept == nil, "want reject and accept buttons, got values %v", order)
	failIf(t, order[0] != "reject" || order[1] != "accept", "button order = %v, want reject then accept first", order)
	rc, _ := consentAttr(reject, "class")
	ac, _ := consentAttr(accept, "class")
	mustTrue(t, rc == ac, "reject class %q differs from accept class %q", rc, ac)
	for _, b := range []*html.Node{reject, accept} {
		if ty, _ := consentAttr(b, "type"); ty != "submit" {
			t.Errorf("button %v type = %q, want submit", b.Attr, ty)
		}
		failIf(t, consentInside(b, "details"), "button %v sits inside a disclosure", b.Attr)
	}
	mustTrue(t, reject.Parent == accept.Parent, "reject and accept are not siblings in one row")
}

func TestConsentBannerIsANamedRegion(t *testing.T) {
	t.Parallel()
	out := string(ConsentBanner(consentTestConfig(context.Background())))
	doc := parseConsent(t, out)
	var section *html.Node
	consentWalk(doc, func(n *html.Node) {
		if section == nil && n.Type == html.ElementNode && n.Data == "section" {
			section = n
		}
	})
	fatalIf(t, section == nil, "no <section> region:\n%s", out)
	id, ok := consentAttr(section, "aria-labelledby")
	fatalIf(t, !ok || id == "", "section has no aria-labelledby:\n%s", out)
	var heading *html.Node
	consentWalk(doc, func(n *html.Node) {
		if v, _ := consentAttr(n, "id"); n.Type == html.ElementNode && v == id {
			heading = n
		}
	})
	failIf(t, heading == nil || !strings.Contains(consentText(heading), "Cookies on this site"), "aria-labelledby %q does not name the title heading", id)
	mustNotContainS(t, out, `role="dialog"`, `role="alertdialog"`, `aria-modal`, `role="alert"`, `role="status"`, `aria-live`, `autofocus`, `data-hui-focus-trap`)
}

func consentText(n *html.Node) string {
	var b strings.Builder
	consentWalk(n, func(c *html.Node) {
		if c.Type == html.TextNode {
			b.WriteString(c.Data)
		}
	})
	return b.String()
}

func TestConsentBannerFormWiring(t *testing.T) {
	t.Parallel()
	ctx, token := ctxWithCSRFToken(t)
	out := string(ConsentBanner(consentTestConfig(ctx)))
	for _, want := range []string{
		`name="_csrf"`, `action="/__gofastr/consent"`, `method="POST"`,
		`name="return"`, `value="/pricing?plan=pro"`,
		`name="grant.analytics"`, `name="grant.ads"`,
		`value="save"`, `href="/cookies"`,
	} {
		if !strings.Contains(strings.ReplaceAll(out, "&amp;", "&"), want) && !strings.Contains(out, want) {
			t.Errorf("missing %s in:\n%s", want, out)
		}
	}
	mustNotContainS(t, out, token)
}

func TestConsentPostsFrom(t *testing.T) {
	t.Parallel()
	cfg := consentTestConfig(context.Background())
	if out := string(ConsentBanner(cfg)); strings.Contains(out, `name="from"`) || strings.Contains(out, `name="policy"`) {
		t.Error("an empty From or Policy is posted")
	}
	cfg.From, cfg.Policy = "shown", "2026-01"
	for _, form := range []string{string(ConsentBanner(cfg)), string(ConsentSettings(cfg))} {
		mustContainS(t, form, `name="from"`, `value="shown"`)
		if n, want := strings.Count(form, `value="2026-01"`), strings.Count(form, "<form"); n != want || !strings.Contains(form, `name="policy"`) {
			t.Errorf("Policy is posted by %d of %d forms", n, want)
		}
	}
}

func TestConsentEnterSavesTheBoxes(t *testing.T) {
	t.Parallel()
	cfg := consentTestConfig(context.Background())
	for name, out := range map[string]render.HTML{"banner": ConsentBanner(cfg), "settings": ConsentSettings(cfg)} {
		forms := consentFormsWithBoxes(parseConsent(t, string(out)))
		fatalIf(t, len(forms) != 1, "%s: %d forms hold boxes, want 1", name, len(forms))
		if v, _ := consentAttr(consentButtons(forms[0])[0], "value"); v != "save" {
			t.Errorf("%s: Enter beside the boxes presses %q", name, v)
		}
	}
}

func consentFormsWithBoxes(root *html.Node) []*html.Node {
	var forms []*html.Node
	consentWalk(root, func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "form" && consentHasBox(n) {
			forms = append(forms, n)
		}
	})
	return forms
}

func consentHasBox(form *html.Node) bool {
	found := false
	consentWalk(form, func(n *html.Node) {
		ty, _ := consentAttr(n, "type")
		found = found || ty == "checkbox"
	})
	return found
}

func TestConsentSettingsRejectLooksLikeAccept(t *testing.T) {
	t.Parallel()
	class := map[string]string{}
	for _, b := range consentButtons(parseConsent(t, string(ConsentSettings(consentTestConfig(context.Background()))))) {
		v, _ := consentAttr(b, "value")
		class[v], _ = consentAttr(b, "class")
	}
	failIf(t, class["reject"] == "" || class["reject"] != class["accept"], "reject class %q, accept class %q", class["reject"], class["accept"])
}

func TestConsentOptionalBoxesStartOff(t *testing.T) {
	t.Parallel()
	doc := parseConsent(t, string(ConsentBanner(consentTestConfig(context.Background()))))
	var boxes []*html.Node
	consentWalk(doc, func(n *html.Node) {
		if ty, _ := consentAttr(n, "type"); n.Type == html.ElementNode && n.Data == "input" && ty == "checkbox" {
			boxes = append(boxes, n)
		}
	})
	fatalIf(t, len(boxes) != 3, "checkboxes = %d, want 3", len(boxes))
	if _, dis := consentAttr(boxes[0], "disabled"); !dis {
		t.Error("the necessary box is not locked")
	}
	if _, on := consentAttr(boxes[0], "checked"); !on {
		t.Error("the necessary box is not checked")
	}
	for _, b := range boxes[1:] {
		if _, on := consentAttr(b, "checked"); on {
			t.Errorf("optional box %v starts checked", b.Attr)
		}
		if v, _ := consentAttr(b, "value"); v != "1" {
			t.Errorf("optional box value = %q, want 1", v)
		}
		mustTrue(t, consentInside(b, "details"), "optional boxes belong in the Choose cookies disclosure")
	}
}

func TestConsentNoticeModeIsAStrip(t *testing.T) {
	t.Parallel()
	cfg := consentTestConfig(context.Background())
	cfg.Categories = nil
	cfg.Notice = true
	out := string(ConsentBanner(cfg))
	doc := parseConsent(t, out)
	btns := consentButtons(doc)
	fatalIf(t, len(btns) != 1, "notice buttons = %d, want 1:\n%s", len(btns), out)
	if v, _ := consentAttr(btns[0], "value"); v != "ack" {
		t.Errorf("notice button value = %q, want ack", v)
	}
	mustContainS(t, out, "fui-banner--strip", `href="/cookies"`)
	mustNotContainS(t, out, `type="checkbox"`, "<details")
}

func TestConsentPostsAsADocument(t *testing.T) {
	t.Parallel()
	cfg := consentTestConfig(context.Background())
	notice := cfg
	notice.Notice, notice.Categories = true, nil
	for _, out := range map[string]string{"banner": string(ConsentBanner(cfg)), "notice": string(ConsentBanner(notice)), "settings": string(ConsentSettings(cfg))} {
		mustNotContainS(t, out, "data-cui-rpc", "data-cui-signal")
	}
}

func TestConsentSettingsShowsCurrentChoice(t *testing.T) {
	t.Parallel()
	cfg := consentTestConfig(context.Background())
	cfg.Categories[1].Checked = true
	out := string(ConsentSettings(cfg))
	mustNotContainS(t, out, "<details")
	doc := parseConsent(t, out)
	checked := map[string]bool{}
	consentWalk(doc, func(n *html.Node) {
		if ty, _ := consentAttr(n, "type"); n.Type == html.ElementNode && ty == "checkbox" {
			name, _ := consentAttr(n, "name")
			_, on := consentAttr(n, "checked")
			checked[name] = on
		}
	})
	failIf(t, !checked["grant.analytics"] || checked["grant.ads"], "checked = %v, want analytics on and ads off", checked)
}

func TestConsentHasNoBespokeCSS(t *testing.T) {
	t.Parallel()
	for _, e := range registry.All() {
		mustNotContainS(t, e.Name, "consent")
	}
	for _, out := range []string{string(ConsentBanner(consentTestConfig(context.Background()))), string(ConsentSettings(consentTestConfig(context.Background())))} {
		mustNotContainS(t, out, "<style", " style=")
		if strings.Contains(out, "consent") && strings.Contains(out, `data-cui-comp="ui-consent`) {
			t.Errorf("consent markup names a sheet of its own:\n%s", out)
		}
		mustNotContainS(t, out, "fui-consent")
	}
}

func TestConsentConfigRefusesMissingFields(t *testing.T) {
	t.Parallel()
	for name, mut := range map[string]func(*ConsentBannerConfig){
		"no title":    func(c *ConsentBannerConfig) { c.Title = "" },
		"no action":   func(c *ConsentBannerConfig) { c.Action = "" },
		"no policy":   func(c *ConsentBannerConfig) { c.PolicyHref = "" },
		"notice+cats": func(c *ConsentBannerConfig) { c.Notice = true },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := consentTestConfig(context.Background())
			mut(&cfg)
			mustPanic(t, func() { ConsentBanner(cfg) })
		})
	}
}

func TestConsentForwardsExtraAttrs(t *testing.T) {
	t.Parallel()
	cfg := consentTestConfig(context.Background())
	cfg.ExtraAttrs = map[string]string{"data-track": "consent", "data-cui-rpc": "/evil", "style": "display:none"}
	notice := cfg
	notice.Notice, notice.Categories = true, nil
	for _, out := range map[string]string{"banner": string(ConsentBanner(cfg)), "notice": string(ConsentBanner(notice)), "settings": string(ConsentSettings(cfg))} {
		mustCount(t, out, `data-track="consent"`, 1)
		mustNotContainS(t, out, "display:none", "/evil")
	}
}

func TestConsentBodyCarriesThePolicyLink(t *testing.T) {
	t.Parallel()
	out := string(ConsentBanner(consentTestConfig(context.Background())))
	doc := parseConsent(t, out)
	var desc string
	consentWalk(doc, func(n *html.Node) {
		if c, _ := consentAttr(n, "class"); strings.Contains(c, "fui-section__description") {
			desc = consentText(n)
		}
	})
	mustContainS(t, desc, "Cookie policy")
}

func TestRetryBannerRequiresHealth(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic without HealthEndpoint")
		}
	}()
	NetworkRetryBanner(NetworkRetryBannerConfig{})
}

func TestRetryBannerRefusesUnsafeHealth(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic on a javascript: HealthEndpoint")
		}
	}()
	NetworkRetryBanner(NetworkRetryBannerConfig{HealthEndpoint: "javascript:alert(1)"})
}

func TestRetryBannerHiddenByDefault(t *testing.T) {
	t.Parallel()
	mustContain(t, NetworkRetryBanner(NetworkRetryBannerConfig{HealthEndpoint: "/health"}), "hidden=")
}

func TestRetryBannerAttrs(t *testing.T) {
	t.Parallel()
	got := string(NetworkRetryBanner(NetworkRetryBannerConfig{HealthEndpoint: "/health", Title: "Offline"}))
	mustContainS(t, got, `data-cui-comp="ui-network-retry-banner"`, `role="alert"`, `href="/health"`, `data-hui-network-retry=""`, `data-hui-system-offline=""`, `data-hui-system=""`, "Offline")
	mustNotContainS(t, got, "aria-live=")
}

func TestRetryBannerDefaults(t *testing.T) {
	t.Parallel()
	got := string(NetworkRetryBanner(NetworkRetryBannerConfig{HealthEndpoint: "/h"}))
	for _, want := range []string{
		`data-hui-system-offline=""`, // default
		"Connection lost",            // default title
		"Retry now",                  // default retry label
	} {
		mustContainS(t, got, want)
	}
}

func TestRetryBannerCustomRetryLabel(t *testing.T) {
	t.Parallel()
	mustContain(t, NetworkRetryBanner(NetworkRetryBannerConfig{HealthEndpoint: "/h", RetryLabel: "Try again"}), "Try again")
}

func TestRetryBannerExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := NetworkRetryBanner(NetworkRetryBannerConfig{HealthEndpoint: "/health", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "banner root")
}

func TestNotificationDismissIsGhost(t *testing.T) {
	t.Parallel()
	css := notificationCSS(style.DefaultTheme())
	sel := `[data-cui-comp="ui-notification"] .fui-notification__dismiss`
	body := ruleBody(t, css, sel)
	mustContainS(t, body, "border: 0;", "background: transparent;", "inline-size: var(--ui-notification-dismiss-size, 1.75rem);")
	mustNotContainS(t, body, "touch-target")
	hit := ruleBody(t, css, sel+"::after")
	mustContainS(t, hit, "var(--spacing-touch-target, 44px)")
}

func TestNotificationRequiresTitle(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Notification(NotificationConfig{}) })
}

func TestNotificationDefaultsToInfo(t *testing.T) {
	t.Parallel()
	h := string(Notification(NotificationConfig{Title: "Hello"}))
	mustContainS(t, h, "fui-notification--info")
	mustNotContainS(t, h, `role="alert"`)
}

func TestNotificationRejectsUnknownVariant(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Errorf("expected panic for unknown Notification Variant, got none")
		}
	}()
	_ = Notification(NotificationConfig{Title: "x", Variant: "succss"})
}

func TestNotificationDangerGetsAlertRole(t *testing.T) {
	t.Parallel()
	h := string(Notification(NotificationConfig{Title: "x", Variant: StatusDanger}))
	mustContainS(t, h, `role="alert"`)
	mustNotContainS(t, h, `aria-live=`)
	mustContainS(t, h, "fui-notification--danger")
}

func TestNotificationVariantsRenderClass(t *testing.T) {
	t.Parallel()
	for _, v := range []StatusVariant{StatusSuccess, StatusWarning, StatusInfo, StatusNeutral} {
		h := string(Notification(NotificationConfig{Title: "x", Variant: v}))
		want := "fui-notification--" + string(v)
		if v == StatusNeutral {
			want = "fui-notification--info"
		}
		mustContainS(t, h, want)
	}
}

func TestNotificationDismissLink(t *testing.T) {
	t.Parallel()
	h := string(Notification(NotificationConfig{
		Title: "Saved", Variant: StatusSuccess, DismissHref: "/notif/dismiss/123",
		Island: headless.Island{Endpoint: "/island/notifications", Signal: "notifications"},
	}))
	for _, want := range []string{`href="/notif/dismiss/123"`, `aria-label="Dismiss notification"`, "fui-notification__dismiss"} {
		_ = want
		mustContainS(t, h, want)
	}
}

func TestNotificationOmitsDismissWhenNoHref(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Notification(NotificationConfig{Title: "x"}), "fui-notification__dismiss")
}

func TestNotificationBodyRenders(t *testing.T) {
	t.Parallel()
	mustContain(t, Notification(NotificationConfig{Title: "Saved", Body: "All changes persisted."}), "All changes persisted.")
}

func TestNotificationPositionAddsFloatingClasses(t *testing.T) {
	t.Parallel()
	cases := map[NotificationPosition]string{
		NotificationTopRight: "fui-notification--at-top-right", NotificationTopLeft: "fui-notification--at-top-left",
		NotificationBottomRight: "fui-notification--at-bottom-right", NotificationBottomLeft: "fui-notification--at-bottom-left",
	}
	for pos, want := range cases {
		h := string(Notification(NotificationConfig{Title: "x", Position: pos}))
		mustContainS(t, h, "fui-notification--floating", want)
	}
}

func TestNotificationInlineHasNoFloatingClass(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Notification(NotificationConfig{Title: "x"}), "fui-notification--floating")
}

func TestNotificationGlyphPerVariant(t *testing.T) {
	t.Parallel()
	cases := map[StatusVariant]string{StatusSuccess: "✓", StatusWarning: "!", StatusDanger: "✕", StatusInfo: "i", StatusNeutral: "•"}
	for v, want := range cases {
		got := notificationGlyph(v)
		mustTrue(t, got == want, "glyph(%s) = %q, want %q", v, got, want)
	}
}

func TestNotificationExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := Notification(NotificationConfig{Title: "Saved", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "notification root")
}

func TestNotificationBellRequiresHref(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { NotificationBell(NotificationBellConfig{Name: "nb", Label: "x"}) })
}

func TestNotificationBellRefusesHashHref(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { NotificationBell(NotificationBellConfig{Name: "nb", Label: "x", Href: "#"}) })
}

func TestNotificationBellRequiresName(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { NotificationBell(NotificationBellConfig{Label: "x"}) })
}

func TestNotificationBellRequiresLabel(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { NotificationBell(NotificationBellConfig{Name: "x"}) })
}

func TestBellRowHrefDropsUnsafeScheme(t *testing.T) {
	t.Parallel()
	for _, payload := range []string{"javascript:alert(1)", "data:text/html,<x>"} {
		h := string(renderBellRow(NotificationItem{Title: "T", Href: payload}))
		low := strings.ToLower(h)
		fatalIf(t, strings.Contains(low, "javascript:") || strings.Contains(low, "data:"), "unsafe scheme reached bell row href: %s", h)
		mustContainS(t, h, `href="#"`)
	}
	h := string(renderBellRow(NotificationItem{Title: "T", Href: "/inbox/1"}))
	mustContainS(t, h, `href="/inbox/1"`)
}

func TestNotificationBellEmitsButtonWithAnchorTrigger(t *testing.T) {
	t.Parallel()
	trigger, _ := NotificationBell(NotificationBellConfig{Name: "bell", Label: "Notifications", Href: "/notifications"})
	h := string(trigger)
	mustContainS(t, h, `<a `, `href="/notifications"`, `data-cui-open="bell"`, `data-cui-popover-anchor="bottom"`, `aria-label="Notifications: 0 unread notifications"`)
}

func TestNotificationBellBadgeHiddenAtZero(t *testing.T) {
	t.Parallel()
	trigger, _ := NotificationBell(NotificationBellConfig{Name: "bell", Label: "x", UnreadCount: 0, Href: "/notifications"})
	h := string(trigger)
	mustNotContainS(t, h, `fui-notification-bell__badge"`)
}

func TestNotificationBellBadgeRendersCount(t *testing.T) {
	t.Parallel()
	trigger, _ := NotificationBell(NotificationBellConfig{Name: "bell", Label: "x", UnreadCount: 7, Href: "/notifications"})
	h := string(trigger)
	mustContainS(t, h, `fui-notification-bell__badge"`, ">7<")
}

func TestNotificationBellBadgeOverflow(t *testing.T) {
	t.Parallel()
	trigger, _ := NotificationBell(NotificationBellConfig{Name: "bell", Label: "x", UnreadCount: 250, Href: "/notifications"})
	h := string(trigger)
	mustContainS(t, h, ">250<")
}

func TestNotificationBellSignalBindings(t *testing.T) {
	t.Parallel()
	trigger, _ := NotificationBell(NotificationBellConfig{Name: "bell", Label: "x", SignalUnread: "unread-count", SignalList: "notification-list", Href: "/notifications"})
	h := string(trigger)
	mustContainS(t, h, `data-cui-signal="unread-count"`)
}

func TestNotificationBellReturnsPopoverBuilder(t *testing.T) {
	t.Parallel()
	_, pop := NotificationBell(NotificationBellConfig{Name: "bell", Label: "x", Href: "/notifications"})
	fatalIf(t, pop == nil, "NotificationBell should return non-nil *widget.Builder")
	def := pop.Definition()
	mustTrue(t, def.Name == "bell", "popover name should match bell name, got %q", def.Name)
}

func TestNotificationBellExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	trigger, _ := NotificationBell(NotificationBellConfig{
		Name: "nb", Label: "Notifications", UnreadCount: 3, Href: "/notifications",
		ExtraAttrs: map[string]string{"data-test": "hook", "type": "evil", "Class": "evil"},
	})
	root := string(trigger)[:strings.Index(string(trigger), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
	mustContain(t, trigger, `href="/notifications"`, `aria-label="Notifications: 3 unread notifications"`)
	mustNotContainS(t, root, "evil")
}

func TestNotificationBellZeroUnreadDropsDescribedbyVariant(t *testing.T) {
	t.Parallel()
	trigger, _ := NotificationBell(NotificationBellConfig{Name: "nb", Label: "Notifications", Href: "/notifications", ExtraAttrs: map[string]string{"ARIA-DESCRIBEDBY": "evil"}})
	root := string(trigger)[:strings.Index(string(trigger), ">")+1]
	mustNotContainS(t, strings.ToLower(root), "aria-describedby")
}

func TestPollingIndicator_DefaultRendersLiveLabelAndDot(t *testing.T) {
	t.Parallel()
	got := string(PollingIndicator(PollingIndicatorConfig{}))
	checks := []string{
		"ui-polling-indicator", "fui-polling-indicator__dot",
		"Live", // default label
		`role="status"`, `aria-live="polite"`,
	}
	for _, want := range checks {
		mustContainS(t, got, want)
	}
}

func TestPollingIndicator_CustomLabel(t *testing.T) {
	t.Parallel()
	got := string(PollingIndicator(PollingIndicatorConfig{Label: "Syncing"}))
	mustContainS(t, got, "Syncing")
	mustNotContainS(t, got, ">Live<")
}

func TestPollingIndicator_PausedVariant(t *testing.T) {
	t.Parallel()
	mustClass(t, string(PollingIndicator(PollingIndicatorConfig{Paused: true})), "fui-polling-indicator--paused")
}

func TestPollingIndicator_CSSRegistered(t *testing.T) {
	t.Parallel()
	mustContainS(t, pollingIndicatorCSSText, ".fui-polling-indicator", ".fui-polling-indicator__dot", ".fui-polling-indicator--paused", "prefers-reduced-motion")
}

func TestPollingIndicatorExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := PollingIndicator(PollingIndicatorConfig{ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestSkeletonCard_RendersCardWithSkeletonLines(t *testing.T) {
	t.Parallel()
	got := string(SkeletonCard(SkeletonCardConfig{}))
	checks := []string{
		"fui-card",           // wrapped in a Card surface
		"fui-skeleton-card",  // preset-specific class
		"fui-skeleton__line", // the bars
		`role="status"`,      // the one announcement
		`aria-hidden="true"`, // every bar visual-only
	}
	for _, want := range checks {
		mustContainS(t, got, want)
	}
}

func TestSkeletonPresets_HiddenBarsOneAnnouncement(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]string{
		"card":   string(SkeletonCard(SkeletonCardConfig{BodyLines: 5, ShowFooter: true})),
		"row":    string(SkeletonRow(SkeletonRowConfig{})),
		"avatar": string(SkeletonAvatar(SkeletonAvatarConfig{})),
	} {
		mustCount(t, h, `role="status"`, 1)
		bars := strings.Count(h, "fui-skeleton__line")
		hidden := strings.Count(h, `aria-hidden="true"`)
		failIf(t, bars == 0 || hidden != bars, "%s: %d bars but %d hidden:\n%s", name, bars, hidden, h)
	}
}

func TestSkeletonCard_BodyLines(t *testing.T) {
	t.Parallel()
	got := string(SkeletonCard(SkeletonCardConfig{BodyLines: 4, ShowFooter: true}))
	if n := strings.Count(got, `class="fui-skeleton__line"`); n != 6 { // title + 4 body + footer
		t.Errorf("expected 6 bars (title + 4 body + footer), got %d:\n%s", n, got)
	}
	mustContainS(t, got, `data-hui-lines="6"`)
}

func TestSkeletonCard_FooterOptional(t *testing.T) {
	t.Parallel()
	withFooter := string(SkeletonCard(SkeletonCardConfig{ShowFooter: true}))
	withoutFooter := string(SkeletonCard(SkeletonCardConfig{}))
	mustContainS(t, withFooter, "data-hui-skeleton-last")
	mustCount(t, withoutFooter, "fui-skeleton__line", 3)
	css := skeletonPresetsCSS
	mustContainS(t, css, ".fui-skeleton-card > .fui-skeleton__line[data-hui-skeleton-last]:nth-child(n+3)", ".fui-skeleton-card--footed > .fui-skeleton__line[data-hui-skeleton-last]", ".fui-skeleton-card--footed > .fui-skeleton__line:nth-last-child(3)", "gap: var(--spacing-sm, 4px)")
}

func TestSkeletonPresets_LabelCustomAndLocalised(t *testing.T) {
	t.Parallel()
	custom := string(SkeletonCard(SkeletonCardConfig{Label: "Loading the invoice"}))
	mustContainS(t, custom, "Loading the invoice")
	mustNotContainS(t, custom, "Loading…")

	ctx := makeCtxWithLocale(i18nui.Loading, "Chargement…")
	localised := string(SkeletonRow(SkeletonRowConfig{Ctx: ctx}))
	mustContainS(t, localised, "Chargement…")
	for _, h := range map[string]string{"custom": custom, "localised": localised} {
		mustCount(t, h, `role="status"`, 1)
	}
}

func TestSkeletonCard_RespectsCustomClass(t *testing.T) {
	t.Parallel()
	mustContain(t, SkeletonCard(SkeletonCardConfig{Class: "my-custom"}), "my-custom")
}

func TestSkeletonRow_RendersLabelValueChevron(t *testing.T) {
	t.Parallel()
	got := string(SkeletonRow(SkeletonRowConfig{}))
	checks := []string{
		"fui-skeleton-row",
		"fui-skeleton-row--chevron", // the sheet draws the chevron column
		"fui-skeleton__line",        // label + value
		`role="status"`,
	}
	for _, want := range checks {
		mustContainS(t, got, want)
	}
	mustCount(t, got, `class="fui-skeleton__line"`, 2)
}

func TestSkeletonRow_NoChevron(t *testing.T) {
	t.Parallel()
	mustNotContain(t, SkeletonRow(SkeletonRowConfig{HideChevron: true}), "fui-skeleton-row--chevron")
}

func TestSkeletonAvatar_RendersCircleAndLines(t *testing.T) {
	t.Parallel()
	got := string(SkeletonAvatar(SkeletonAvatarConfig{}))
	if n := strings.Count(got, `class="fui-skeleton__line"`); n != 3 { // circle + name + sub
		t.Errorf("expected 3 bars (circle, name, sub), got %d:\n%s", n, got)
	}
	if sub := string(SkeletonAvatar(SkeletonAvatarConfig{HideSubline: true})); strings.Count(sub, `class="fui-skeleton__line"`) != 2 {
		t.Errorf("HideSubline collapses to circle + one line:\n%s", sub)
	}
}

func TestSkeletonCardExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := SkeletonCard(SkeletonCardConfig{ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestSkeletonRowExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := SkeletonRow(SkeletonRowConfig{ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestSkeletonAvatarExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := SkeletonAvatar(SkeletonAvatarConfig{ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestSkeletonPresets_CSSCarriesThePatternPins(t *testing.T) {
	t.Parallel()
	mustContainS(t, skeletonPresetsCSS, "@keyframes fui-skeleton-shimmer", "prefers-reduced-motion", ".fui-skeleton-avatar > .fui-skeleton__line:first-child")
	circle := ".fui-skeleton-avatar > .fui-skeleton__line:first-child"
	at := strings.Index(skeletonPresetsCSS, circle)
	block := skeletonPresetsCSS[at : at+220]
	mustContainS(t, block, "inline-size: var(--ui-skeleton-avatar-size, 2.5rem)", "block-size: var(--ui-skeleton-avatar-size, 2.5rem)")
}

func TestSkeletonCardKeepsThePatternWidths(t *testing.T) {
	t.Parallel()
	css := skeletonPresetsCSS
	mustContainS(t, css, ".fui-skeleton-card > .fui-skeleton__line[data-hui-skeleton-last]:nth-child(n+3) { inline-size: 65%;", ".fui-skeleton-card--footed > .fui-skeleton__line[data-hui-skeleton-last] { inline-size: 35%;")
}

func TestSkeletonTimelineRowsAndRail(t *testing.T) {
	t.Parallel()
	got := string(SkeletonTimeline(SkeletonTimelineConfig{}))
	mustContainS(t, got, `data-hui-lines="12"`)
	mustCount(t, got, `class="fui-skeleton__line`, 12)
	mustContainS(t, got, "fui-skeleton-timeline")
	custom := string(SkeletonTimeline(SkeletonTimelineConfig{Rows: 2, Label: "Loading activity"}))
	mustContainS(t, custom, `data-hui-lines="8"`, "Loading activity")
	mustContainS(t, skeletonPresetsCSS, ".fui-skeleton-timeline > .fui-skeleton__line:nth-child(4n+1)", "grid-row: span 3", "grid-template-columns: var(--spacing-lg, 16px) 1fr")
}

func TestSkeletonRowChevronFollowsDirection(t *testing.T) {
	t.Parallel()
	rule := `.fui-skeleton-row--chevron:dir(rtl)::after { transform: rotate(-45deg); }`
	mustContainS(t, skeletonPresetsCSS, rule)
}

func TestSpinnerDefaultsRingMd(t *testing.T) {
	t.Parallel()
	h := Spinner(SpinnerConfig{})
	mustContain(t, h, `data-cui-comp="ui-spinner"`, `role="status"`, "fui-spinner__ring", "Loading…")
	mustNotContain(t, h, "fui-spinner--md")
}

func TestSpinnerCustomLabel(t *testing.T) {
	t.Parallel()
	h := Spinner(SpinnerConfig{Label: "Saving"})
	mustContain(t, h, "Saving")
}

func TestSpinnerSizeAndInlineVariants(t *testing.T) {
	t.Parallel()
	h := Spinner(SpinnerConfig{Size: SpinnerLg, Inline: true})
	mustContain(t, h, "fui-spinner--lg", "fui-spinner--inline")
}

func TestSpinnerDotsVariant(t *testing.T) {
	t.Parallel()
	h := Spinner(SpinnerConfig{Variant: SpinnerDots})
	mustContain(t, h, "fui-spinner__dots", "fui-spinner__dot")
	mustNotContain(t, h, "fui-spinner__ring")
}

func TestSpinnerGridVariantRendersNineCells(t *testing.T) {
	t.Parallel()
	h := Spinner(SpinnerConfig{Variant: SpinnerGrid})
	mustContain(t, h, "fui-spinner__grid")
	count := strings.Count(string(h), `class="fui-spinner__cell"`)
	fatalIf(t, count != 9, "SpinnerGrid should emit exactly 9 cells, got %d:\n%s", count, h)
	fatalIf(t, strings.Contains(string(h), "fui-spinner__ring") || strings.Contains(string(h), "fui-spinner__dots"), "grid variant should not render ring or dots elements:\n%s", h)
}

func TestSpinnerExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := Spinner(SpinnerConfig{ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestSpinnerWritesNoLiveOrBusy(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Spinner(SpinnerConfig{}), "aria-live", "aria-busy")
}

func TestStatusPillRendersLabelAndMarker(t *testing.T) {
	t.Parallel()
	h := StatusPill(StatusPillConfig{Label: "Get started · v0.0.4"})
	mustContain(t, h, `data-cui-comp="ui-status-pill"`, "Get started · v0.0.4")
}

func TestStatusPillDotOptIn(t *testing.T) {
	t.Parallel()
	with := string(StatusPill(StatusPillConfig{Label: "x", Dot: true}))
	mustContainS(t, with, "fui-status-pill__dot")
	mustNotContain(t, StatusPill(StatusPillConfig{Label: "x"}), "fui-status-pill__dot")
}

func TestStatusPillAccentToneModifier(t *testing.T) {
	t.Parallel()
	h := string(StatusPill(StatusPillConfig{Label: "x", Tone: StatusPillAccent}))
	mustContainS(t, h, "fui-status-pill--accent")
	mustNotContain(t, StatusPill(StatusPillConfig{Label: "x"}), "fui-status-pill--accent")
}

func TestStatusPillRequiresLabel(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("StatusPill with neither Label nor Slice should panic")
		}
	}()
	StatusPill(StatusPillConfig{})
}

func TestStatusPillRejectsUnknownTone(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("StatusPill with unknown Tone should panic")
		}
	}()
	StatusPill(StatusPillConfig{Label: "x", Tone: "glow"})
}

func TestStatusPillExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := StatusPill(StatusPillConfig{Label: "v0.1.0", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "StatusPill root")
}

func TestStatusPillHonorsHidden(t *testing.T) {
	t.Parallel()
	css := flatCSS(sheetCSS(&statusPillStyle))
	mustContainS(t, css, `[data-cui-comp="ui-status-pill"][hidden]:not([hidden="until-found"]) { display: none; }`)
}

func TestStatusPillAndFactBoxKeepTheirHostKnobs(t *testing.T) {
	t.Parallel()
	pill := sheetCSS(&statusPillStyle)
	mustContainS(t, pill, "var(--ui-status-pill-accent-border,")
	box := sheetCSS(&factBoxStyle)
	mustContainS(t, box, "var(--ui-fact-box-value-size,", "var(--ui-fact-box-value-color,")
}

var (
	statusPillStore    = store.New("statuspilltest")
	statusPillState    = statusPillStore.String("state", "Idle")
	statusPillDerived  = store.Computed[string](statusPillStore, "derived", "statuspilltest.derived", "statuspilltest.state")
	statusPillBoundRe  = regexp.MustCompile(`<span class="fui-status-pill__label"[^>]*>([^<]*)</span>`)
	statusPillSignalRe = regexp.MustCompile(`data-cui-signal="([^"]*)"`)
)

func TestStatusPillSliceBindsTheLabel(t *testing.T) {
	t.Parallel()
	ctx := store.WithValues(context.Background())
	statusPillState.Seed(ctx, "Degraded")
	h := string(StatusPill(StatusPillConfig{Slice: statusPillState, Ctx: ctx, Dot: true, Tone: StatusPillAccent}))
	m := statusPillBoundRe.FindStringSubmatch(h)
	fatalIf(t, m == nil, "no label span in a bound pill:\n%s", h)
	mustTrue(t, m[1] == "Degraded", "bound label paints %q, want the request's Degraded:\n%s", m[1], h)
	mustContainS(t, m[0], `data-cui-signal="statuspilltest.state"`)
	sigs := statusPillSignalRe.FindAllStringSubmatch(h, -1)
	mustTrue(t, len(sigs) == 1, "bound pill carries %d signal bindings, want exactly the label's:\n%s", len(sigs), h)
	mustContainS(t, h, `data-cui-comp="ui-status-pill"`, "fui-status-pill--accent")
	dot := strings.Index(h, "fui-status-pill__dot")
	failIf(t, dot < 0 || dot > strings.Index(h, "fui-status-pill__label"), "the dot must render before the bound label, outside it:\n%s", h)
}

func TestStatusPillComputedSliceKeepsItsReducer(t *testing.T) {
	t.Parallel()
	ctx := store.WithValues(context.Background())
	statusPillDerived.Seed(ctx, "All clear")
	h := string(StatusPill(StatusPillConfig{Slice: statusPillDerived, Ctx: ctx, Label: "ignored"}))
	mustContainS(t, h, `data-cui-signal="statuspilltest.derived"`, `data-cui-computed="statuspilltest.derived"`, `data-cui-computed-deps="statuspilltest.state"`, ">All clear</span>")
	mustNotContainS(t, h, "ignored")
}

func TestStatusPillSliceRefusesExtraAttrWiring(t *testing.T) {
	t.Parallel()
	h := string(StatusPill(StatusPillConfig{Slice: statusPillState, ExtraAttrs: corehtml.Attrs{"data-cui-signal": "other", "aria-live": "polite"}}))
	mustNotContainS(t, h, `data-cui-signal="other"`)
	mustContainS(t, h, `aria-live="polite"`)
	if m := statusPillBoundRe.FindStringSubmatch(h); m == nil || m[1] != "Idle" {
		t.Errorf("a pill with no request seed paints %v, want the default Idle:\n%s", m, h)
	}
}

func bannerSystemID(t *testing.T, h render.HTML) string {
	t.Helper()
	s := string(h)
	const key = `data-hui-system-id="`
	i := strings.Index(s, key)
	fatalIf(t, i < 0, "banner carries no data-hui-system-id:\n%s", s)
	s = s[i+len(key):]
	return s[:strings.IndexByte(s, '"')]
}

func TestSweepFeedbackDismissCookieMatchesTheModule(t *testing.T) {
	t.Parallel()
	js, err := os.ReadFile("../headless/behavior.js")
	mustNoErr(t, err)
	mustContainS(t, string(js), `'`+bannerDismissCookiePrefix+`' + encodeURIComponent(id)`)
}

func TestSweepFeedbackBannerIdentityIsStable(t *testing.T) {
	t.Parallel()
	base := BannerConfig{Title: "Maintenance", Body: "Tonight at nine"}
	first := bannerSystemID(t, Banner(base))
	if again := bannerSystemID(t, Banner(base)); again != first {
		t.Fatalf("the same banner rendered twice has two identities: %q, %q", first, again)
	}
	for name, other := range map[string]BannerConfig{
		"title":   {Title: "Outage", Body: base.Body},
		"body":    {Title: base.Title, Body: "Tomorrow"},
		"variant": {Title: base.Title, Body: base.Body, Variant: BannerWarn},
	} {
		if got := bannerSystemID(t, Banner(other)); got == first {
			t.Errorf("a banner differing in %s shares the identity %q", name, got)
		}
	}
	if a, b := bannerSystemID(t, Banner(BannerConfig{Title: "a:b", Body: "c"})), bannerSystemID(t, Banner(BannerConfig{Title: "a", Body: "b:c"})); a == b {
		t.Errorf("moving text between Title and Body kept the identity %q", a)
	}
	mustEq(t, bannerSystemID(t, Banner(BannerConfig{Title: "x", ID: "b1"})), "b1")
	mustEq(t, bannerSystemID(t, Banner(BannerConfig{Title: "x", ID: "b1", DismissID: "d1"})), "d1")
}

func TestSweepFeedbackNotificationIDKeepsItsClasses(t *testing.T) {
	t.Parallel()
	h := string(Notification(NotificationConfig{Title: "x", ID: "n1", Class: "mine", Position: NotificationTopRight}))
	root := h[:strings.IndexByte(h, '>')+1]
	mustContainS(t, root, `id="n1"`, "mine", "fui-notification--floating", "fui-notification--at-top-right")
}

func TestSweepFeedbackNotificationRegisteredVariantKeepsTheInfoTone(t *testing.T) {
	t.Parallel()
	h := string(Notification(NotificationConfig{Title: "Beta", Variant: testBetaStatus}))
	root := h[:strings.IndexByte(h, '>')+1]
	mustContainS(t, root, "fui-notification--info", "fui-notification--beta", `role="status"`)
	mustContainS(t, h, "Information: ", "β")
}

func TestSweepFeedbackNotificationWarningInterrupts(t *testing.T) {
	t.Parallel()
	for v, role := range map[StatusVariant]string{StatusWarning: "alert", StatusDanger: "alert", StatusInfo: "status", StatusSuccess: "status", StatusNeutral: "status"} {
		h := string(Notification(NotificationConfig{Title: "x", Variant: v}))
		mustContainS(t, h, `role="`+role+`"`)
	}
}

func TestSweepFeedbackToastTriggerFieldsMatchTheModule(t *testing.T) {
	t.Parallel()
	js, err := os.ReadFile("../headless/feedback.js")
	mustNoErr(t, err)
	typ := reflect.TypeFor[ToastTrigger]()
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		mustContainS(t, string(js), "cfg."+name)
	}
}

func toastHeader(t *testing.T, existing string, add ToastTrigger) []ToastTrigger {
	t.Helper()
	rec := httptest.NewRecorder()
	rec.Header().Set("X-Gofastr-Toast", existing)
	AddToast(rec, add)
	var got []ToastTrigger
	mustNoErr(t, json.Unmarshal([]byte(rec.Header().Get("X-Gofastr-Toast")), &got))
	return got
}

func TestSweepFeedbackAddToastKeepsAManualObject(t *testing.T) {
	t.Parallel()
	got := toastHeader(t, `{"title":"manual"}`, ToastTrigger{Title: "mine"})
	fatalIf(t, len(got) != 2 || got[0].Title != "manual" || got[1].Title != "mine", "a single-object header was not kept before the new toast: %+v", got)
}

func TestSweepFeedbackAddToastDropsAMalformedArray(t *testing.T) {
	t.Parallel()
	got := toastHeader(t, `[{"title":"half"},{"title":5}]`, ToastTrigger{Title: "mine"})
	fatalIf(t, len(got) != 1 || got[0].Title != "mine", "a malformed array header was not dropped whole: %+v", got)
}

func TestSweepFeedbackToastTemplateCarriesEveryVariant(t *testing.T) {
	t.Parallel()
	tpl := string(toastTemplate(context.Background()))
	const key = `data-hui-toast-variants="`
	i := strings.Index(tpl, key)
	fatalIf(t, i < 0, "toast template carries no variants:\n%s", tpl)
	raw := tpl[i+len(key):]
	raw = stdhtml.UnescapeString(raw[:strings.IndexByte(raw, '"')])
	var variants map[string]struct{ Class, Glyph string }
	if err := json.Unmarshal([]byte(raw), &variants); err != nil {
		t.Fatalf("variants are not JSON: %v\n%s", err, raw)
	}
	for name, want := range map[string][2]string{"neutral": {"fui-notification--neutral", "•"}, "beta": {"fui-notification--beta", "β"}} {
		if got := variants[name]; got.Class != want[0] || got.Glyph != want[1] {
			t.Errorf("toast template variant %s = %+v, want class %q glyph %q", name, got, want[0], want[1])
		}
	}
}

func TestSweepFeedbackTooltipSkipsLeadingComments(t *testing.T) {
	t.Parallel()
	h := string(Tooltip(TooltipConfig{Text: "x", Ctx: render.WithIDScope(context.Background())}, render.HTML(` <!-- a > b --><button>Hi</button>`)))
	mustContainS(t, h, `<!-- a > b --><button aria-describedby="tip-x">`)
}

func TestSweepFeedbackTooltipSplicesBeforeASelfClose(t *testing.T) {
	t.Parallel()
	mustContain(t, Tooltip(TooltipConfig{Text: "x", Ctx: render.WithIDScope(context.Background())}, render.HTML(`<input type="text"/>`)), `<input type="text" aria-describedby="tip-x"/>`)
}

func TestSweepFeedbackPollingIndicatorOwnsItsLiveRegion(t *testing.T) {
	t.Parallel()
	h := string(PollingIndicator(PollingIndicatorConfig{ExtraAttrs: map[string]string{"role": "alert", "aria-live": "assertive", "data-test": "hook"}}))
	root := h[:strings.IndexByte(h, '>')+1]
	mustContainS(t, root, `role="status"`, `aria-live="polite"`, `data-test="hook"`)
}

func TestSweepFeedbackBellSignalListSwapsTheList(t *testing.T) {
	t.Parallel()
	h := string((&notificationBellSlot{name: "bell", label: "Inbox", emptyText: "none", signalList: "inbox.list"}).Render())
	if !strings.Contains(h, `class="fui-notification-bell__body" data-cui-signal="inbox.list" data-cui-signal-mode="html"`) {
		t.Fatalf("SignalList did not bind the list body as html:\n%s", h)
	}
	plain := string((&notificationBellSlot{name: "bell", label: "Inbox", emptyText: "none"}).Render())
	mustNotContainS(t, plain, "data-cui-signal")
}

func TestSweepFeedbackSkeletonModifiersMarkTheShape(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, html, class string
		want              bool
	}{
		{"footed card", string(SkeletonCard(SkeletonCardConfig{ShowFooter: true})), "fui-skeleton-card--footed", true},
		{"plain card", string(SkeletonCard(SkeletonCardConfig{})), "fui-skeleton-card--footed", false},
		{"row", string(SkeletonRow(SkeletonRowConfig{})), "fui-skeleton-row--chevron", true},
		{"plain row", string(SkeletonRow(SkeletonRowConfig{HideChevron: true})), "fui-skeleton-row--chevron", false},
	} {
		root := c.html[:strings.IndexByte(c.html, '>')+1]
		mustEq(t, strings.Contains(root, c.class), c.want)
	}
}

func TestSweepFeedbackSkeletonLineIsOneBar(t *testing.T) {
	t.Parallel()
	h := string(SkeletonLine(SkeletonLineConfig{}))
	if n := strings.Count(h, `class="fui-skeleton__line"`); n != 1 {
		t.Fatalf("SkeletonLine draws %d bars, want 1:\n%s", n, h)
	}
}

func TestTooltipRequiresText(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Tooltip(TooltipConfig{}, render.Text("x")) })
}

func TestTooltipWrapsTriggerAndAddsAriaDescribedBy(t *testing.T) {
	t.Parallel()
	trigger := render.HTML(`<button class="fui-button">Help</button>`)
	h := Tooltip(TooltipConfig{Text: "Need help?", Ctx: render.WithIDScope(context.Background())}, trigger)
	mustContain(t, h, `data-cui-comp="ui-tooltip"`, `role="tooltip"`, "Need help?", `aria-describedby="tip-need-help"`)
}

func TestTooltipPlacementVariantClass(t *testing.T) {
	t.Parallel()
	h := Tooltip(TooltipConfig{Text: "x", Placement: TooltipBottom}, render.Text("trigger"))
	mustContain(t, h, "fui-tooltip--bottom")
}

func TestTooltipDefaultPlacementOmitsModifier(t *testing.T) {
	t.Parallel()
	h := Tooltip(TooltipConfig{Text: "x"}, render.Text("trigger"))
	mustNotClass(t, string(h), "fui-tooltip--top")
}

func TestTooltipCustomIDOverridesSlug(t *testing.T) {
	t.Parallel()
	h := Tooltip(TooltipConfig{Text: "Hello", ID: "my-id"}, render.HTML(`<span>x</span>`))
	mustContain(t, h, `aria-describedby="my-id"`, `id="my-id"`)
}

func TestTooltipExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := Tooltip(TooltipConfig{Text: "tip", ExtraAttrs: map[string]string{"data-test": "hook"}}, render.Text("trigger"))
	wantRootHook(t, string(h), "wrapper span")
}

func TestTooltipWiresTheRootWhenADescendantCarriesDescribedBy(t *testing.T) {
	t.Parallel()
	trigger := render.HTML(`<button class="fui-button"><svg aria-label="info" aria-describedby="icon-note"></svg>Help</button>`)
	h := Tooltip(TooltipConfig{Text: "Need help?", Ctx: render.WithIDScope(context.Background())}, trigger)
	s := string(h)
	mustContainS(t, s, `<button class="fui-button" aria-describedby="tip-need-help">`, `aria-describedby="icon-note"`)
}

func TestTooltipSplicesPastAGtInsideAQuotedValue(t *testing.T) {
	t.Parallel()
	trigger := render.HTML(`<button type="button" title="small > large">Sort</button>`)
	h := Tooltip(TooltipConfig{Text: "Sort order", Ctx: render.WithIDScope(context.Background())}, trigger)
	mustContain(t, h, `<button type="button" title="small > large" aria-describedby="tip-sort-order">`)
	mustNotContain(t, h, `title="small aria-describedby=`)
}

func TestTooltipIdempotentWhenRootCarriesDescribedBy(t *testing.T) {
	t.Parallel()
	trigger := render.HTML(`<button aria-describedby="tip-x">Help</button>`)
	h := Tooltip(TooltipConfig{Text: "Need help?", ID: "tip-x"}, trigger)
	mustEq(t, strings.Count(string(h), `aria-describedby="tip-x"`), 1)
}

func TestTooltipWiresTriggerWithDescribedByInTitle(t *testing.T) {
	t.Parallel()
	trigger := render.HTML(`<button title="example aria-describedby=help">Help</button>`)
	h := Tooltip(TooltipConfig{Text: "Need help?", ID: "tip-help"}, trigger)
	mustContain(t, h, `<button title="example aria-describedby=help" aria-describedby="tip-help">`)
}

func TestTooltipKeepsTextOnlyTrigger(t *testing.T) {
	t.Parallel()
	h := Tooltip(TooltipConfig{Text: "Need help?", ID: "tip-help"}, render.Text("Help & support"))
	mustContain(t, h, `>Help &amp; support<span`)
	mustNotContain(t, h, "aria-describedby=")
}

func TestTooltipsWithoutAScopeGetDistinctIDs(t *testing.T) {
	t.Parallel()
	trigger := render.HTML(`<button>?</button>`)
	for _, ctx := range []context.Context{nil, context.Background()} {
		a := tooltipID(t, Tooltip(TooltipConfig{Text: "Need help?", Ctx: ctx}, trigger))
		b := tooltipID(t, Tooltip(TooltipConfig{Text: "Need help?", Ctx: ctx}, trigger))
		failIf(t, a == b || !strings.HasPrefix(a, "tip-need-help-"), "ctx %v: unscoped same-text tooltips got ids %q and %q", ctx, a, b)
	}
}

func TestTooltipCSSNoHiddenOverflowAndPopoverBackdropNone(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&tooltipStyle)
	mustContainS(t, css, "display: none;", "display: block;", "block-size: max-content;", ".fui-tooltip__pop[popover]::backdrop {\n  display: none;")
}

func TestNotificationRowsLinkOnlyWhenTheyHaveSomewhereToGo(t *testing.T) {
	t.Parallel()
	h := string((&notificationBellSlot{name: "bell", label: "Inbox", items: []NotificationItem{
		{Title: "Build failed", Body: "main is red", Time: "2m ago", Href: "/b/1", Unread: true}, {Title: "Deployed"},
	}}).Render())
	mustContainS(t, h, `<ul class="fui-notification-bell__list"><li class="fui-notification-bell__row is-unread"><a class="fui-notification-bell__row-link" href="/b/1">`,
		`<span class="fui-notification-bell__row-time">2m ago</span></div><p class="fui-notification-bell__row-body">main is red</p></a></li>`,
		`<li class="fui-notification-bell__row"><div class="fui-notification-bell__row-link"><div class="fui-notification-bell__row-header"><span class="fui-notification-bell__row-title">Deployed</span></div></div></li>`)
	mustNotContainS(t, h, "fui-notification-bell__empty")
	fatalIf(t, strings.Count(h, "<a ") != 1 || strings.Count(h, "row-body") != 1, "rows = %s", h)
	mustPanicSub(t, "ui: NotificationItem requires Title", func() {
		(&notificationBellSlot{name: "bell", label: "Inbox", items: []NotificationItem{{Body: "untitled"}}}).Render()
	})
	_, popover := NotificationBell(NotificationBellConfig{Name: "bell", Href: "/inbox", Label: "Inbox", Pages: []string{"/app"}})
	fatalIf(t, popover == nil, "NotificationBell returned no popover")
}
