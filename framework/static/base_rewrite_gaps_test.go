package static

import (
	"strings"
	"testing"
)

func TestBasePrefixesPollAndActionEndpoint(t *testing.T) {
	b := &Builder{BasePath: "/gofastr"}
	in := `<div data-cui-poll-src="/feed/latest"></div><form data-hui-action-endpoint="/__actions/save"></form>`
	out := b.rewriteBaseURLs(in)
	for _, want := range []string{
		`data-cui-poll-src="/gofastr/feed/latest"`,
		`data-hui-action-endpoint="/gofastr/__actions/save"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in %s", want, out)
		}
	}
}

func TestBasePrefixesInterceptFrom(t *testing.T) {
	b := &Builder{BasePath: "/gofastr"}
	in := `<script type="application/json" id="gofastr-routes">[{"path":"/examples/catalog"},` +
		`{"path":"/examples/catalog/:id","intercept":{"from":"/examples/catalog","also":["/tour"],"as":"drawer"}},` +
		`{"path":"/x","layouts":["from \"/not-a-path\""]}]</script>`
	out := b.rewriteBaseURLs(in)
	for _, want := range []string{
		`"path":"/gofastr/examples/catalog"`,
		`"from":"/gofastr/examples/catalog"`,
		`"also":["/gofastr/tour"]`,
		`"as":"drawer"`,
		`from \"/not-a-path\"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in %s", want, out)
		}
	}
}

// The route graph's docScripts and redirect are site paths too, and a
// /__gofastr/ path in it is prefixed once, not twice.
func TestBasePrefixesRouteGraphScriptsAndRedirect(t *testing.T) {
	b := &Builder{BasePath: "/gofastr"}
	in := `<script type="application/json" id="gofastr-routes">[{"path":"/old","redirect":"/new"},` +
		`{"path":"/docs","docScripts":["/static/a.js","/__gofastr/b.js"]},{"path":"/__gofastr/x"}]</script>`
	out := b.rewriteBaseURLs(in)
	for _, want := range []string{
		`"redirect":"/gofastr/new"`,
		`"docScripts":["/gofastr/static/a.js","/gofastr/__gofastr/b.js"]`,
		`"path":"/gofastr/__gofastr/x"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in %s", want, out)
		}
	}
	if strings.Contains(out, "/gofastr/gofastr/") {
		t.Errorf("a path was prefixed twice: %s", out)
	}
}

func TestBasePrefixesRuntimeURLAttributes(t *testing.T) {
	b := &Builder{BasePath: "/gofastr"}
	in := `<button data-hui-action-untoggle="/api/unlike"></button>` +
		`<button data-cui-rpc="/api/save" data-cui-rpc-navigate="/done"></button>` +
		`<main data-cui-intercept-panel="/records/7"></main><form data-search-page="/search"></form>`
	out := b.rewriteBaseURLs(in)
	for _, want := range []string{
		`data-hui-action-untoggle="/gofastr/api/unlike"`,
		`data-cui-rpc="/gofastr/api/save"`,
		`data-cui-rpc-navigate="/gofastr/done"`,
		`data-cui-intercept-panel="/gofastr/records/7"`,
		`data-search-page="/gofastr/search"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in %s", want, out)
		}
	}
}
