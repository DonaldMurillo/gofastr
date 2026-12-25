package ui

import (
	"context"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func consentTestConfig(ctx context.Context) ConsentBannerConfig {
	return ConsentBannerConfig{
		Ctx:         ctx,
		Title:       "Cookies on this site",
		Body:        "We use optional cookies for analytics.",
		PolicyHref:  "/cookies",
		PolicyLabel: "Cookie policy",
		Action:      "/__gofastr/consent",
		Return:      "/pricing?plan=pro",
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
	if err != nil {
		t.Fatal(err)
	}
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

// Reject all sits beside Accept all, before it, in the same variant
// and size, both submit buttons outside any disclosure: refusing is
// never harder to find or press than accepting.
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
	if reject == nil || accept == nil {
		t.Fatalf("want reject and accept buttons, got values %v", order)
	}
	if order[0] != "reject" || order[1] != "accept" {
		t.Errorf("button order = %v, want reject then accept first", order)
	}
	rc, _ := consentAttr(reject, "class")
	ac, _ := consentAttr(accept, "class")
	if rc != ac {
		t.Errorf("reject class %q differs from accept class %q", rc, ac)
	}
	for _, b := range []*html.Node{reject, accept} {
		if ty, _ := consentAttr(b, "type"); ty != "submit" {
			t.Errorf("button %v type = %q, want submit", b.Attr, ty)
		}
		if consentInside(b, "details") {
			t.Errorf("button %v sits inside a disclosure", b.Attr)
		}
	}
	if reject.Parent != accept.Parent {
		t.Error("reject and accept are not siblings in one row")
	}
}

// The consent banner is a region named by its heading. It is not a
// dialog, carries no live role, traps nothing and takes no focus.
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
	if section == nil {
		t.Fatalf("no <section> region:\n%s", out)
	}
	id, ok := consentAttr(section, "aria-labelledby")
	if !ok || id == "" {
		t.Fatalf("section has no aria-labelledby:\n%s", out)
	}
	var heading *html.Node
	consentWalk(doc, func(n *html.Node) {
		if v, _ := consentAttr(n, "id"); n.Type == html.ElementNode && v == id {
			heading = n
		}
	})
	if heading == nil || !strings.Contains(consentText(heading), "Cookies on this site") {
		t.Errorf("aria-labelledby %q does not name the title heading", id)
	}
	for _, bad := range []string{`role="dialog"`, `role="alertdialog"`, `aria-modal`, `role="alert"`, `role="status"`, `aria-live`, `autofocus`, `data-hui-focus-trap`} {
		if strings.Contains(out, bad) {
			t.Errorf("consent banner carries %s:\n%s", bad, out)
		}
	}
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

// The form posts the choice as a document: CSRF token, return path,
// button values, one grant field per optional category.
func TestConsentBannerFormWiring(t *testing.T) {
	t.Parallel()
	ctx, token := ctxWithCSRFToken(t)
	out := string(ConsentBanner(consentTestConfig(ctx)))
	for _, want := range []string{
		`name="_csrf"`,
		`action="/__gofastr/consent"`,
		`method="POST"`,
		`name="return"`, `value="/pricing?plan=pro"`,
		`name="grant.analytics"`, `name="grant.ads"`,
		`value="save"`,
		`href="/cookies"`,
	} {
		if !strings.Contains(strings.ReplaceAll(out, "&amp;", "&"), want) && !strings.Contains(out, want) {
			t.Errorf("missing %s in:\n%s", want, out)
		}
	}
	if strings.Contains(out, token) {
		t.Error("raw CSRF token rendered")
	}
}

// From and Policy are posted when they are set, and only then.
func TestConsentPostsFrom(t *testing.T) {
	t.Parallel()
	cfg := consentTestConfig(context.Background())
	if out := string(ConsentBanner(cfg)); strings.Contains(out, `name="from"`) || strings.Contains(out, `name="policy"`) {
		t.Error("an empty From or Policy is posted")
	}
	cfg.From, cfg.Policy = "shown", "2026-01"
	for _, form := range []string{string(ConsentBanner(cfg)), string(ConsentSettings(cfg))} {
		if !strings.Contains(form, `name="from"`) || !strings.Contains(form, `value="shown"`) {
			t.Errorf("From is not posted:\n%s", form)
		}
		if n, want := strings.Count(form, `value="2026-01"`), strings.Count(form, "<form"); n != want || !strings.Contains(form, `name="policy"`) {
			t.Errorf("Policy is posted by %d of %d forms", n, want)
		}
	}
}

// Enter in a form presses its first submit button: with a box in the form
// that button saves the boxes.
func TestConsentEnterSavesTheBoxes(t *testing.T) {
	t.Parallel()
	cfg := consentTestConfig(context.Background())
	for name, out := range map[string]render.HTML{"banner": ConsentBanner(cfg), "settings": ConsentSettings(cfg)} {
		forms := consentFormsWithBoxes(parseConsent(t, string(out)))
		if len(forms) != 1 {
			t.Fatalf("%s: %d forms hold boxes, want 1", name, len(forms))
		}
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

// The settings form keeps Reject all and Accept all alike too.
func TestConsentSettingsRejectLooksLikeAccept(t *testing.T) {
	t.Parallel()
	class := map[string]string{}
	for _, b := range consentButtons(parseConsent(t, string(ConsentSettings(consentTestConfig(context.Background()))))) {
		v, _ := consentAttr(b, "value")
		class[v], _ = consentAttr(b, "class")
	}
	if class["reject"] == "" || class["reject"] != class["accept"] {
		t.Errorf("reject class %q, accept class %q", class["reject"], class["accept"])
	}
}

// The necessary box is ticked and locked; the optional ones start off
// inside the disclosure.
func TestConsentOptionalBoxesStartOff(t *testing.T) {
	t.Parallel()
	doc := parseConsent(t, string(ConsentBanner(consentTestConfig(context.Background()))))
	var boxes []*html.Node
	consentWalk(doc, func(n *html.Node) {
		if ty, _ := consentAttr(n, "type"); n.Type == html.ElementNode && n.Data == "input" && ty == "checkbox" {
			boxes = append(boxes, n)
		}
	})
	if len(boxes) != 3 {
		t.Fatalf("checkboxes = %d, want 3", len(boxes))
	}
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
		if !consentInside(b, "details") {
			t.Error("optional boxes belong in the Choose cookies disclosure")
		}
	}
}

// Notice mode is a strip banner with one acknowledging button and no
// categories.
func TestConsentNoticeModeIsAStrip(t *testing.T) {
	t.Parallel()
	cfg := consentTestConfig(context.Background())
	cfg.Categories = nil
	cfg.Notice = true
	out := string(ConsentBanner(cfg))
	doc := parseConsent(t, out)
	btns := consentButtons(doc)
	if len(btns) != 1 {
		t.Fatalf("notice buttons = %d, want 1:\n%s", len(btns), out)
	}
	if v, _ := consentAttr(btns[0], "value"); v != "ack" {
		t.Errorf("notice button value = %q, want ack", v)
	}
	for _, want := range []string{"fui-banner--strip", `href="/cookies"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in:\n%s", want, out)
		}
	}
	if strings.Contains(out, `type="checkbox"`) || strings.Contains(out, "<details") {
		t.Errorf("notice mode renders categories:\n%s", out)
	}
}

// Every form posts as a document in every mode. Sent through the runtime,
// a Reject queued behind a pending Accept is lost when the page navigates.
func TestConsentPostsAsADocument(t *testing.T) {
	t.Parallel()
	cfg := consentTestConfig(context.Background())
	notice := cfg
	notice.Notice, notice.Categories = true, nil
	for name, out := range map[string]string{
		"banner":   string(ConsentBanner(cfg)),
		"notice":   string(ConsentBanner(notice)),
		"settings": string(ConsentSettings(cfg)),
	} {
		if strings.Contains(out, "data-cui-rpc") || strings.Contains(out, "data-cui-signal") {
			t.Errorf("%s carries runtime wiring:\n%s", name, out)
		}
	}
}

// The settings form shows every category open, ticked as chosen.
func TestConsentSettingsShowsCurrentChoice(t *testing.T) {
	t.Parallel()
	cfg := consentTestConfig(context.Background())
	cfg.Categories[1].Checked = true
	out := string(ConsentSettings(cfg))
	if strings.Contains(out, "<details") {
		t.Errorf("settings hides the categories in a disclosure:\n%s", out)
	}
	doc := parseConsent(t, out)
	checked := map[string]bool{}
	consentWalk(doc, func(n *html.Node) {
		if ty, _ := consentAttr(n, "type"); n.Type == html.ElementNode && ty == "checkbox" {
			name, _ := consentAttr(n, "name")
			_, on := consentAttr(n, "checked")
			checked[name] = on
		}
	})
	if !checked["grant.analytics"] || checked["grant.ads"] {
		t.Errorf("checked = %v, want analytics on and ads off", checked)
	}
}

// The consent components compose kit components and register no sheet
// of their own.
func TestConsentHasNoBespokeCSS(t *testing.T) {
	t.Parallel()
	for _, e := range registry.All() {
		if strings.Contains(e.Name, "consent") {
			t.Errorf("a consent sheet %q is registered", e.Name)
		}
	}
	for _, out := range []string{
		string(ConsentBanner(consentTestConfig(context.Background()))),
		string(ConsentSettings(consentTestConfig(context.Background()))),
	} {
		if strings.Contains(out, "<style") || strings.Contains(out, " style=") {
			t.Errorf("consent markup carries inline CSS:\n%s", out)
		}
		if strings.Contains(out, "consent") && strings.Contains(out, `data-cui-comp="ui-consent`) {
			t.Errorf("consent markup names a sheet of its own:\n%s", out)
		}
		if strings.Contains(out, "fui-consent") {
			t.Errorf("consent markup uses a class no kit sheet styles:\n%s", out)
		}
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
			defer func() {
				if recover() == nil {
					t.Error("want panic")
				}
			}()
			ConsentBanner(cfg)
		})
	}
}

// ExtraAttrs reach one element in every mode, and cannot plant wiring.
func TestConsentForwardsExtraAttrs(t *testing.T) {
	t.Parallel()
	cfg := consentTestConfig(context.Background())
	cfg.ExtraAttrs = map[string]string{"data-track": "consent", "data-cui-rpc": "/evil", "style": "display:none"}
	notice := cfg
	notice.Notice, notice.Categories = true, nil
	for name, out := range map[string]string{
		"banner":   string(ConsentBanner(cfg)),
		"notice":   string(ConsentBanner(notice)),
		"settings": string(ConsentSettings(cfg)),
	} {
		if n := strings.Count(out, `data-track="consent"`); n != 1 {
			t.Errorf("%s: data-track rendered %d times, want 1", name, n)
		}
		if strings.Contains(out, "display:none") {
			t.Errorf("%s: ExtraAttrs hid the component with a style", name)
		}
		if strings.Contains(out, "/evil") {
			t.Errorf("%s: ExtraAttrs planted RPC wiring", name)
		}
	}
}

// The policy link ends the banner's own sentence, not a line of its own
// against the buttons.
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
	if !strings.Contains(desc, "Cookie policy") {
		t.Errorf("the banner's description %q lacks the policy link", desc)
	}
}
