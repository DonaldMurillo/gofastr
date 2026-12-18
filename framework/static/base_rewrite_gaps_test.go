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
