package urlprefix

//gofastr:test-reads framework/docs/content/runtime-contract.md

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var es = Rule{Prefix: "/es", Locales: []string{"en", "es", "fr-ca"}}

var notRewritten = map[string]string{
	"data-cui-bundle-href": "asset",
}

func TestURLAttrsAllCovered(t *testing.T) {
	doc, err := os.ReadFile("../../framework/docs/content/runtime-contract.md")
	if err != nil {
		t.Fatal(err)
	}
	rows := regexp.MustCompile("(?m)^\\| `(data-cui-[a-z-]+)=\"<(?:path|url)>\"`").FindAllSubmatch(doc, -1)
	if len(rows) < 5 {
		t.Fatalf("found %d URL-valued rows: table format changed", len(rows))
	}
	for _, m := range rows {
		name := string(m[1])
		if _, skip := notRewritten[name]; !skip && !slices.Contains(URLAttrs, name) {
			t.Errorf("%s takes a URL but urlprefix.URLAttrs does not rewrite it", name)
		}
	}
}

func TestPathRule(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"/pricing", "/es/pricing"}, {"/", "/es"}, {"/?q=1", "/es?q=1"}, {"/#top", "/es#top"},
		{"/a?q=1#f", "/es/a?q=1#f"}, {"/es/pricing", "/es/pricing"}, {"/es", "/es"}, {"/es?q=1", "/es?q=1"},
		{"/en/pricing", "/en/pricing"}, {"/fr-ca", "/fr-ca"}, {"/espresso", "/es/espresso"},
		{"/__gofastr/action", "/__gofastr/action"}, {"/__gofastr", "/__gofastr"},
		{"//cdn.example/x", "//cdn.example/x"}, {"https://other.example/x", "https://other.example/x"},
		{"#top", "#top"}, {"?page=2", "?page=2"}, {"relative/x", "relative/x"}, {"", ""}, {"mailto:a@b.c", "mailto:a@b.c"},
	} {
		if got := Path(c.in, es); got != c.want {
			t.Errorf("Path(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := Path("/x", Rule{}); got != "/x" {
		t.Errorf("empty rule changed %q", got)
	}
	if got := Path("/base/x", Rule{Prefix: "/base"}); got != "/base/x" {
		t.Errorf("Path(/base/x) under /base = %q", got)
	}
}

func TestPathKeep(t *testing.T) {
	r := es
	r.Origins = []string{"https://shop.example"}
	var asked []string
	r.Keep = func(p string) bool {
		asked = append(asked, p)
		return strings.HasPrefix(p, "/files/")
	}
	for in, want := range map[string]string{
		"/files/report.pdf": "/files/report.pdf", "/files/report.pdf?v=2#p3": "/files/report.pdf?v=2#p3",
		"https://shop.example/files/a.pdf": "https://shop.example/files/a.pdf",
		"/pricing":                         "/es/pricing", "/es/files/report.pdf": "/es/files/report.pdf",
	} {
		if got := Path(in, r); got != want {
			t.Errorf("Path(%q) = %q, want %q", in, got, want)
		}
	}
	for _, p := range asked {
		if strings.ContainsAny(p, "?#") {
			t.Errorf("Keep asked about %q with query/fragment", p)
		}
	}
	if got, want := string(HTML([]byte(`<a href="/files/x.pdf">x</a><a href="/about">a</a>`), r)), `<a href="/files/x.pdf">x</a><a href="/es/about">a</a>`; got != want {
		t.Errorf("HTML = %s, want %s", got, want)
	}
}

func TestPathOnOrigin(t *testing.T) {
	r := es
	r.Origins = []string{"https://shop.example"}
	for in, want := range map[string]string{
		"https://shop.example/x": "https://shop.example/es/x", "https://shop.example": "https://shop.example/es",
		"https://shop.example?q=1": "https://shop.example/es?q=1", "https://shop.example#top": "https://shop.example/es#top",
		"https://shop.example/es/": "https://shop.example/es/", "https://shop.examplex/x": "https://shop.examplex/x",
		"https://other.example/x": "https://other.example/x",
	} {
		if got := Path(in, r); got != want {
			t.Errorf("Path(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPathTriesAllOrigins(t *testing.T) {
	rule := Rule{Prefix: "/es", Origins: []string{"https://shop.example", "https://shop.example.test"}}
	if got := Path("https://shop.example.test/menu", rule); got != "https://shop.example.test/es/menu" {
		t.Errorf("Path = %q", got)
	}
}

func TestEncodedLocaleNotPrefixedTwice(t *testing.T) {
	rule := Rule{Prefix: "/es", Locales: []string{"en", "es"}}
	for _, u := range []string{"/%65s/about", "/%65n/about", "/%65s", "/__%67ofastr/runtime.js", "/es%2Fpricing", "/es%2Fpricing?q=1"} {
		if got := Path(u, rule); got != u {
			t.Errorf("Path(%q) = %q, want unchanged", u, got)
		}
	}
	if got := Path("/about%2Fx", rule); got != "/es/about%2Fx" {
		t.Errorf("Path(/about%%2Fx) = %q, want /es/about%%2Fx", got)
	}
}

func TestPageLinksKeepPrefix(t *testing.T) {
	in := `<nav><a href="/pricing" class="x">P</a><a href='/about?x=1&amp;y=2'>A</a></nav>` +
		`<form action="/search"><button formaction="/save">S</button></form>` +
		`<div data-cui-rpc="/cart/add" data-cui-poll-src="/stats" data-cui-push-state="/list?page=2" data-cui-rpc-navigate="/done" data-cui-intercept-panel="/orders/7"></div>` +
		`<a href="/docs/start" data-cui-match-prefix="/docs">D</a><a href="/blog" data-cui-match-prefix="">B</a>`
	got := string(HTML([]byte(in), es))
	for _, want := range []string{
		`href="/es/pricing"`, `href="/es/about?x=1&amp;y=2"`, `action="/es/search"`, `formaction="/es/save"`,
		`data-cui-rpc="/es/cart/add"`, `data-cui-poll-src="/es/stats"`, `data-cui-push-state="/es/list?page=2"`,
		`data-cui-rpc-navigate="/es/done"`, `data-cui-intercept-panel="/es/orders/7"`,
		`data-cui-match-prefix="/es/docs"`, `data-cui-match-prefix=""`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in\n%s", want, got)
		}
	}
}

func TestRewriteLeavesAssetsAndSwitchers(t *testing.T) {
	in := `<link rel="stylesheet" href="/__gofastr/app.css"><link rel="canonical" href="/x">` +
		`<script src="/__gofastr/runtime.js"></script><img src="/logo.png" srcset="/logo2.png 2x">` +
		`<a href="/" hreflang="en">English</a><a href="/report.pdf" download>R</a>` +
		`<a href="https://other.example/">o</a><a href="#main">skip</a>` +
		`<script type="application/json" id="gofastr-routes">[{"path":"/pricing"}]</script>` +
		`<style>a[href="/x"]{color:red}</style>`
	if got := string(HTML([]byte(in), es)); got != in {
		t.Fatalf("rewrote what it must leave:\n%s", got)
	}
}

func TestPrefixedURLNotDoubled(t *testing.T) {
	in := `<a href="/es/pricing">x</a>`
	if got := string(HTML([]byte(in), es)); got != in {
		t.Fatalf("got %s", got)
	}
}

func TestTemplateFillsKeepPrefix(t *testing.T) {
	if got := string(HTML([]byte(`<template data-cui-fill="main"><a href="/next">n</a></template>`), es)); !strings.Contains(got, `href="/es/next"`) {
		t.Fatalf("template content not rewritten: %s", got)
	}
}

func TestHTMLPrefixesRequestAttributeOnImage(t *testing.T) {
	got := string(HTML([]byte(`<img src="/photo.png" data-cui-poll-src="/status">`), es))
	if !strings.Contains(got, `src="/photo.png"`) || !strings.Contains(got, `data-cui-poll-src="/es/status"`) {
		t.Errorf("HTML = %q", got)
	}
}

func TestHTMLKeepsUnfinishedMarkup(t *testing.T) {
	in := []byte(`<a href="/menu">Menu</a><div class="`)
	if got := HTML(in, es); string(got) != string(in) {
		t.Errorf("HTML = %q, want unchanged", got)
	}
}

var refreshCases = []struct{ in, want string }{
	{"0;url=/orders/7", "0;url=/es/orders/7"}, {"0; url=/orders/7", "0; url=/es/orders/7"},
	{"0; URL=/orders/7", "0; URL=/es/orders/7"}, {"0;Url = /orders/7", "0;Url = /es/orders/7"},
	{"0,url=/orders/7", "0,url=/es/orders/7"}, {"0 url=/orders/7", "0 url=/es/orders/7"},
	{"3.5;url=/orders/7", "3.5;url=/es/orders/7"}, {" 0;url=/orders/7", " 0;url=/es/orders/7"},
	{"0;/orders/7", "0;/es/orders/7"}, {"0; /orders/7", "0; /es/orders/7"}, {"0 /orders/7", "0 /es/orders/7"},
	{"0;url='/orders/7'", "0;url='/es/orders/7'"}, {`0; url="/orders/7"`, `0; url="/es/orders/7"`},
	{"0;url='/a b' ignored", "0;url='/es/a b' ignored"}, {"0;url=/?next=%2Fx", "0;url=/es?next=%2Fx"},
	{"0;url=/", "0;url=/es"}, {"0;url=/a?x=1&y=2#f", "0;url=/es/a?x=1&y=2#f"},
	{"0;url=http://example.com/orders", "0;url=http://example.com/es/orders"},
	{"0;url=/es/orders/7", "0;url=/es/orders/7"}, {"0; url='/es/orders/7'", "0; url='/es/orders/7'"},
	{"0;url=/%65s/orders", "0;url=/%65s/orders"}, {"0;url=/en/orders", "0;url=/en/orders"},
	{"0;url=http://example.com/es/orders", "0;url=http://example.com/es/orders"},
	{"0;url=https://idp.example/login", "0;url=https://idp.example/login"},
	{"0;url=//evil.example/x", "0;url=//evil.example/x"}, {"0;url=orders", "0;url=orders"},
	{"0;url=?page=2", "0;url=?page=2"}, {"0;url=/__gofastr/sse", "0;url=/__gofastr/sse"},
	{"0;url=", "0;url="}, {"0;url", "0;url"}, {"5", "5"}, {"5;", "5;"}, {"", ""},
	{"0;url /orders", "0;url /orders"}, {"url=/orders", "url=/orders"},
	{"/orders", "/orders"}, {"0x;url=/orders", "0x;url=/orders"},
}

func TestRefreshRule(t *testing.T) {
	r := es
	r.Origins = []string{"http://example.com"}
	for _, c := range refreshCases {
		if got := Refresh(c.in, r); got != c.want {
			t.Errorf("Refresh(%q) = %q, want %q", c.in, got, c.want)
		}
		if got := Refresh(c.in, Rule{}); got != c.in {
			t.Errorf("empty rule changed %q to %q", c.in, got)
		}
	}
}

func TestRefreshRuleIdempotent(t *testing.T) {
	for _, c := range refreshCases {
		once := Refresh(c.in, es)
		if twice := Refresh(once, es); twice != once {
			t.Errorf("Refresh(Refresh(%q)) = %q, want %q", c.in, twice, once)
		}
	}
}

func TestMetaRefreshGainsPrefix(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`<meta http-equiv="refresh" content="0;url=/orders?a=1&amp;b=2">`, `content="0;url=/es/orders?a=1&amp;b=2"`},
		{`<META HTTP-EQUIV="Refresh" CONTENT="0; URL='/orders'">`, `content="0; URL=&#39;/es/orders&#39;"`},
		{`<meta content="2;/orders" http-equiv=refresh>`, `content="2;/es/orders"`},
	} {
		if got := string(HTML([]byte(c.in), es)); !strings.Contains(got, c.want) {
			t.Errorf("HTML(%s) = %s, want %s", c.in, got, c.want)
		}
	}
	for _, in := range []string{
		`<meta http-equiv="refresh" content="0;url=/es/orders">`,
		`<meta http-equiv="refresh" content="0; url='/es/orders'">`,
		`<meta http-equiv="refresh" content="0;url=https://idp.example/x">`,
		`<meta http-equiv="refresh" content="0;url=//evil.example/x">`,
		`<meta http-equiv="refresh" content="30">`,
		`<meta name="description" content="0;url=/orders">`,
		`<meta http-equiv="content-security-policy" content="default-src /orders">`,
		`<meta property="og:url" content="/orders">`,
	} {
		if got := string(HTML([]byte(in), es)); got != in {
			t.Errorf("HTML(%s) = %s, want unchanged", in, got)
		}
	}
}

var benchRule = Rule{Prefix: "/es", Locales: []string{"en", "es", "pt-br"}}

func benchPage() []byte {
	var b strings.Builder
	b.WriteString(`<!doctype html><html><head><link rel="stylesheet" href="/__gofastr/app.css"><style>.x{color:red}</style></head><body><nav><a href="/">Home</a><a href="/orders">Orders</a><a href="/es/orders" hreflang="es">ES</a></nav><table>`)
	for i := range 200 {
		n := strings.Repeat("x", i%7+1)
		b.WriteString(`<tr><td><a href="/orders/` + n + `" data-cui-rpc="/orders/` + n + `/rpc">Order ` + n + `</a></td><td><img src="/static/` + n + `.png" alt=""></td><td><form action="/orders/` + n + `/delete" method="post"><button>Delete</button></form></td></tr>`)
	}
	b.WriteString(`</table><script>window.x = "/orders";</script></body></html>`)
	return []byte(b.String())
}

func BenchmarkHTML(b *testing.B) {
	page := benchPage()
	b.SetBytes(int64(len(page)))
	b.ReportAllocs()
	for b.Loop() {
		HTML(page, benchRule)
	}
}

func BenchmarkPath(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		Path("/orders/42?tab=items", benchRule)
	}
}
