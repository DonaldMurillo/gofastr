package sitesearch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// Property: the anonymous sitesearch index contains only pages an anonymous
// visitor is allowed to open (DecisionAllow); a gated screen whose policy
// answers DecisionRenderAlt (e.g. a sign-in prompt), Block, or Redirect never
// enters the live index, JSON query API, static shards, search screen, or
// static export index.
func TestRenderAltGatedPageExcluded(t *testing.T) {
	app, bat := newGatedSite(t)
	gated := []string{"/admin/payroll", "/internal/billing", "/blocked", "/redirected"}

	idx, err := bat.Index(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	hits := idx.Search("gatekeeperpass", 10)
	if len(hits) != 1 || hits[0].URL != "/" {
		t.Fatalf("Index.Search returned %q, want only \"/\"", urls(hits))
	}

	assertNoGatedInBody(t, "JSON query", get(t, app.Router(), Root+"query?q=gatekeeperpass"), gated)
	assertNoGatedInBody(t, "HTML /search", get(t, app.Router(), "/search?q=gatekeeperpass"), gated)
	assertNoGatedInLiveShards(t, app.Router(), idx.Len(), gated)
	assertNoGatedInExport(t, app, gated)
}

func newGatedSite(t *testing.T) (*framework.App, *Battery) {
	t.Helper()
	altGate := func(msg string) coreapp.Policy {
		return coreapp.PolicyFunc(func(context.Context) coreapp.Decision {
			return decide.RenderAlt(func() component.Component {
				return htmlScreen(`<main><h1>Sign in</h1><p>` + msg + `</p></main>`)
			})
		})
	}
	site := coreapp.NewApp("sitesearch-gated-test")
	site.Register("/", htmlScreen(`<main><h1>Public Home</h1><p>Welcome gatekeeperpass public guide.</p></main>`), nil)
	site.RegisterScreen(coreapp.NewScreen("/admin/payroll", htmlScreen(`<main><h1>Payroll</h1><p>Secret salary.</p></main>`)).
		WithTitle("Admin Payroll").WithPolicy(altGate("Authenticate with gatekeeperpass to view.")), nil)
	grp := coreapp.NewScreenGroup("/internal", nil, altGate("Group gatekeeperpass prompt."))
	grp.Screen(coreapp.NewScreen("billing", htmlScreen(`<main><h1>Billing</h1><p>Secret invoices.</p></main>`)).
		WithTitle("Internal Billing"), nil)
	site.Router.ScreenGroup(grp)
	site.RegisterScreen(coreapp.NewScreen("/blocked", htmlScreen(`<main><h1>Blocked</h1><p>gatekeeperpass</p></main>`)).
		WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision { return decide.Block(http.StatusForbidden) })), nil)
	site.RegisterScreen(coreapp.NewScreen("/redirected", htmlScreen(`<main><h1>Redirected</h1><p>gatekeeperpass</p></main>`)).
		WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision { return decide.Redirect("/login") })), nil)

	bat := New(Config{})
	site.Register("/search", Screen(bat), nil)
	app := framework.NewApp(framework.WithoutDefaultMiddleware()).Mount(uihost.New(site))
	if err := app.Batteries.Register(bat); err != nil {
		t.Fatal(err)
	}
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	return app, bat
}

func assertNoGatedInBody(t *testing.T, surface string, rec *httptest.ResponseRecorder, gated []string) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("%s status = %d", surface, rec.Code)
	}
	for _, p := range gated {
		if strings.Contains(rec.Body.String(), p) {
			t.Fatalf("%s leaked gated route %q: %s", surface, p, rec.Body.String())
		}
	}
}
func assertNoGatedInLiveShards(t *testing.T, h http.Handler, count int, gated []string) {
	t.Helper()
	mrec := get(t, h, Root+"manifest.json")
	if mrec.Code != http.StatusOK {
		t.Fatalf("manifest status = %d", mrec.Code)
	}
	var m manifest
	if err := json.Unmarshal(mrec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	for n := range count {
		prec := get(t, h, Root+pageFile(m, n))
		for _, p := range gated {
			if strings.Contains(prec.Body.String(), p) {
				t.Fatalf("live shard %s leaked gated route %q: %s", pageFile(m, n), p, prec.Body.String())
			}
		}
	}
}

func assertNoGatedInExport(t *testing.T, app *framework.App, gated []string) {
	t.Helper()
	dir := t.TempDir()
	if err := app.ExportStatic(context.Background(), dir, ""); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "__gofastr", "search", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var em manifest
	if err := json.Unmarshal(raw, &em); err != nil {
		t.Fatal(err)
	}
	for n := 0; ; n++ {
		frag, err := os.ReadFile(filepath.Join(dir, "__gofastr", "search", pageFile(em, n)))
		if err != nil {
			break
		}
		for _, p := range gated {
			if strings.Contains(string(frag), p) {
				t.Fatalf("exported shard %s leaked gated route %q: %s", pageFile(em, n), p, frag)
			}
		}
	}
}
