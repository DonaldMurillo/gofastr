package consent

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// probeJS is the gated script every test battery declares.
const (
	probeJS   = "window.__probe = (window.__probe || 0) + 1;"
	probePath = Path + "/analytics/probe.js"
)

func testConfig() Config {
	return Config{
		PolicyVersion: "v1",
		PolicyHref:    "/cookies",
		Categories: []Category{
			{Name: "analytics", Label: "Analytics", Description: "Counts visits."},
			{Name: "ads", Label: "Advertising", Description: "Shows ads."},
		},
		Scripts: []Script{
			{Category: "analytics", Name: "probe", JS: []byte(probeJS)},
			{Category: "ads", Name: "adprobe", JS: []byte("window.__adprobe = 1;")},
		},
	}
}

func noticeConfig() Config {
	return Config{Mode: NoticeOnly, PolicyVersion: "1", PolicyHref: "/cookies"}
}

// consentSite mounts b on a site whose root layout renders the banner
// above the page, with /, /pricing and the settings screen at /cookies.
func consentSite(t testing.TB, b *Battery, opts ...framework.AppOption) (*framework.App, *uihost.UIHost) {
	t.Helper()
	site := coreapp.NewApp("consent-test")
	site.SetDefaultLayout(coreapp.NewLayout("main", coreapp.LayoutSpec{Areas: []coreapp.AreaSpec{{Name: "consent"}}}, func(ctx context.Context, l *coreapp.LayoutTree) render.HTML {
		return render.Join(l.RouteArea("consent", b.Banner), l.Primary(), render.Tag("footer", nil, b.SettingsLink(ctx)))
	}))
	site.Register("/", coreapp.NewStaticComponent(render.Join(render.Tag("h1", nil, render.Text("Home")), render.Tag("a", map[string]string{"href": "/pricing", "id": "to-pricing"}, render.Text("Pricing")))), nil)
	site.Register("/pricing", coreapp.NewStaticComponent(render.Tag("h1", nil, render.Text("Pricing"))), nil)
	site.Register("/cookies", SettingsScreen(b, render.Tag("p", nil, render.Text("Our cookie policy."))), nil)
	host := uihost.New(site)
	app := framework.NewApp(opts...).Mount(host)
	if err := app.Batteries.Register(b); err != nil {
		t.Fatal(err)
	}
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	return app, host
}

func cookieValue(policy string, issued time.Time, grants ...string) string {
	g := "none"
	if len(grants) > 0 {
		g = strings.Join(grants, "_")
	}
	return "1." + policy + "." + strconv.FormatInt(issued.Unix(), 10) + "." + g
}

func reqWithCookie(name, value string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if value != "" {
		r.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	return r
}

func httpsReq(r *http.Request) *http.Request {
	r.TLS = &tls.ConnectionState{}
	return r
}

// formPost posts values from a form that shows testConfig's policy.
func formPost(values url.Values) *http.Request {
	if !values.Has("policy") {
		values.Set("policy", "v1")
	}
	r := httptest.NewRequest(http.MethodPost, Path, strings.NewReader(values.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	return r
}

func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func setCookie(t testing.TB, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	cs := rec.Result().Cookies()
	if len(cs) != 1 {
		t.Fatalf("Set-Cookie count = %d (%v), want 1", len(cs), rec.Header().Values("Set-Cookie"))
	}
	return cs[0]
}

func pageWith(t testing.TB, h http.Handler, path string, cookie *http.Cookie) string {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	rec := serve(h, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d", path, rec.Code)
	}
	return rec.Body.String()
}

func mustPanic(t *testing.T, what string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s: want panic", what)
		}
	}()
	fn()
}
