package ui

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

func guardRefuses(f func()) (refused bool) {
	defer func() { refused = recover() != nil }()
	f()
	return false
}

func TestSameOriginPathGuardsAgree(t *testing.T) {
	t.Parallel()
	sites := map[string]func(p string){
		"CommandPalette FallbackHref": func(p string) {
			CommandPaletteTrigger(context.Background(), CommandPaletteConfig{RPCPath: "/s", FallbackHref: p})
		},
		"ShortcutSheet FallbackHref": func(p string) {
			ShortcutSheetTrigger(context.Background(), ShortcutSheetConfig{FallbackHref: p, Items: []ShortcutItem{{Chord: "?", Label: "Help"}}})
		},
		"InlineEdit Action": func(p string) {
			InlineEdit(InlineEditConfig{Display: "d", Label: "l", Control: "<input>", Action: p, Return: "/ok"})
		},
		"headless Island Endpoint": func(p string) {
			headless.Pagination(headless.PaginationProps{AriaLabel: "Pages", Page: 1, Pages: 1,
				Island: headless.Island{Endpoint: p, Signal: "s"}}, nil)
		},
	}
	for _, c := range []struct {
		path string
		ok   bool
	}{
		{"/ok", true}, {"/a/b?c=1", true}, {"/", true},
		{"", false}, {"#", false}, {"ok", false}, {"//evil.example", false},
		{`/\evil`, false}, {`/x\evil`, false}, {`/x?y=\z`, false},
		{"javascript:alert(1)", false}, {"https://x/y", false},
		{"/\t/x", false}, {"/\n/x", false}, {"/\r/x", false}, {"/%2F/x", false},
	} {
		for name, site := range sites {
			if refused := guardRefuses(func() { site(c.path) }); refused == c.ok {
				t.Errorf("%s %q: refused=%v, want refused=%v", name, c.path, refused, !c.ok)
			}
		}
	}
}

func TestSignalNameGuardsAgree(t *testing.T) {
	t.Parallel()
	sites := map[string]func(name string){
		"ConfirmAction SuccessSignal": func(n string) {
			ConfirmAction(ConfirmActionConfig{Name: "d", TriggerLabel: "Delete", Title: "T", Body: "B", RPCPath: "/d", SuccessSignal: n})
		},
		"interactive.SetSignal": func(n string) { interactive.SetSignal(n) },
		"interactive.SetLocal":  func(n string) { interactive.SetLocal("<button>x</button>", n, "1") },
		"headless Counter":      func(n string) { headless.Counter(headless.CounterProps{Signal: n}, nil) },
	}
	for _, c := range []struct {
		name string
		ok   bool
	}{
		{"count", true}, {"row-2_total", true}, {"Constructor", true}, {"proto", true},
		{"__proto__", false}, {"constructor", false}, {"prototype", false},
	} {
		for site, emit := range sites {
			if refused := guardRefuses(func() { emit(c.name) }); refused == c.ok {
				t.Errorf("%s %q: refused=%v, want refused=%v", site, c.name, refused, !c.ok)
			}
		}
	}
}

func TestShortcutSheetFallbackHrefStaysOnOrigin(t *testing.T) {
	t.Parallel()
	base, _ := url.Parse("https://app.example/page")
	hrefRe := regexp.MustCompile(`href="([^"]*)"`)
	browserStrip := strings.NewReplacer("\t", "", "\n", "", "\r", "")
	for _, p := range []string{"/help", "/help?x=1", "/\t/evil.example", "/\n/evil.example", "/\r\n/evil.example", "/%09/evil.example"} {
		var out string
		if guardRefuses(func() {
			out = string(ShortcutSheetTrigger(context.Background(), ShortcutSheetConfig{FallbackHref: p, Items: []ShortcutItem{{Chord: "?", Label: "Help"}}}))
		}) {
			continue
		}
		m := hrefRe.FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("FallbackHref %q: no href in %s", p, out)
		}
		ref, err := url.Parse(browserStrip.Replace(unescapeAttr(m[1])))
		if err != nil {
			t.Errorf("FallbackHref %q rendered an unparseable href %q", p, m[1])
			continue
		}
		if got := base.ResolveReference(ref); got.Host != base.Host {
			t.Errorf("FallbackHref %q rendered href %q, which a browser follows to %s", p, m[1], got.Host)
		}
	}
}

func unescapeAttr(s string) string {
	return strings.NewReplacer("&#9;", "\t", "&#10;", "\n", "&#13;", "\r", "&amp;", "&", "&#34;", `"`, "&#39;", "'").Replace(s)
}
