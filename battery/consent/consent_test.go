package consent

import (
	"bytes"
	"context"
	"crypto/tls"
	"html"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// No cookie, or a cookie that names another category, grants nothing:
// every optional category starts off.
func TestGrantedDefaultsOff(t *testing.T) {
	b := New(testConfig())
	r := reqWithCookie(cookieName, "")
	if c := b.Choice(r); c.Made {
		t.Errorf("no cookie: Choice = %+v, want not made", c)
	}
	if b.Granted(r, "analytics") || b.Granted(r, "ads") {
		t.Error("no cookie grants a category")
	}
	r = reqWithCookie(cookieName, cookieValue("v1", time.Now(), "ads"))
	if !b.Choice(r).Made {
		t.Fatal("a valid cookie reads as no choice")
	}
	if b.Granted(r, "analytics") {
		t.Error("analytics granted by a cookie that names only ads")
	}
	if !b.Granted(r, "ads") {
		t.Error("ads not granted by a cookie that names it")
	}
	r = reqWithCookie(cookieName, cookieValue("v1", time.Now(), "ads", "tracking"))
	if got := b.Choice(r).Granted; len(got) != 1 || got[0] != "ads" {
		t.Errorf("undeclared category kept: %v", got)
	}
	mustPanic(t, "undeclared category", func() { b.Granted(r, "tracking") })
	if b.Granted(nil, "analytics") {
		t.Error("nil request grants a category")
	}
}

// A choice made under another policy version is no choice: the banner
// asks again.
func TestChangedPolicyAsksAgain(t *testing.T) {
	b := New(testConfig())
	r := reqWithCookie(cookieName, cookieValue("v0", time.Now(), "analytics"))
	if c := b.Choice(r); c.Made {
		t.Errorf("old policy: Choice = %+v, want not made", c)
	}
	if b.Granted(r, "analytics") {
		t.Error("a grant under the old policy still holds")
	}
	ctx := coreapp.WithRequest(context.Background(), r)
	if out := string(b.Banner(ctx, coreapp.Match{})); !strings.Contains(out, Path) {
		t.Errorf("old policy: banner not shown:\n%s", out)
	}
	r = reqWithCookie(cookieName, "2.v1."+cookieValue("v1", time.Now())[5:])
	if b.Choice(r).Made {
		t.Error("another format version reads as a choice")
	}
}

// A choice older than MaxAge, or issued more than five minutes ahead
// of the clock, is no choice.
func TestChoiceExpires(t *testing.T) {
	cfg := testConfig()
	cfg.MaxAge = 48 * time.Hour
	b := New(cfg)
	for name, tc := range map[string]struct {
		issued time.Time
		made   bool
	}{
		"fresh":         {time.Now().Add(-time.Hour), true},
		"just in age":   {time.Now().Add(-47 * time.Hour), true},
		"too old":       {time.Now().Add(-49 * time.Hour), false},
		"slight future": {time.Now().Add(time.Minute), true},
		"far future":    {time.Now().Add(10 * time.Minute), false},
	} {
		r := reqWithCookie(cookieName, cookieValue("v1", tc.issued, "analytics"))
		if got := b.Choice(r).Made; got != tc.made {
			t.Errorf("%s: Made = %v, want %v", name, got, tc.made)
		}
	}
	r := reqWithCookie(cookieName, cookieValue("v1", time.Now().Add(-time.Hour), "analytics"))
	if at := b.Choice(r).At; time.Since(at) < 59*time.Minute || time.Since(at) > 61*time.Minute {
		t.Errorf("At = %v, want an hour ago", at)
	}
}

// Over HTTPS only the __Host- cookie counts; over plain HTTP only the
// unprefixed one.
func TestHTTPSReadsOnlyTheHostCookie(t *testing.T) {
	b := New(testConfig())
	v := cookieValue("v1", time.Now(), "analytics")
	if b.Choice(httpsReq(reqWithCookie(cookieName, v))).Made {
		t.Error("HTTPS read the unprefixed cookie")
	}
	if !b.Choice(httpsReq(reqWithCookie(secureCookieName, v))).Made {
		t.Error("HTTPS ignored the __Host- cookie")
	}
	if b.Choice(reqWithCookie(secureCookieName, v)).Made {
		t.Error("HTTP read the __Host- cookie")
	}
}

// A browser can send several cookies of one name; the newest valid one
// counts, in any order.
func TestNewestValidCookieCounts(t *testing.T) {
	b := New(testConfig())
	now := time.Now()
	values := []string{
		cookieValue("v1", now.Add(-time.Hour), "analytics"),
		cookieValue("v1", now.Add(-time.Minute)),
		cookieValue("v0", now, "ads"),
		"junk",
	}
	for i := range values {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		for j := range values {
			r.AddCookie(&http.Cookie{Name: cookieName, Value: values[(i+j)%len(values)]})
		}
		if c := b.Choice(r); !c.Made || len(c.Granted) != 0 {
			t.Errorf("order %d: Choice = %+v, want the newer Reject", i, c)
		}
	}
}

// Two choices saved in the same second: the one that grants less counts,
// in any order.
func TestSameSecondChoiceGrantsLess(t *testing.T) {
	b, now := New(testConfig()), time.Now()
	reject, accept := cookieValue("v1", now), cookieValue("v1", now, "analytics", "ads")
	for _, values := range [][]string{{reject, accept}, {accept, reject}} {
		r := reqWithCookie(cookieName, values[0])
		r.AddCookie(&http.Cookie{Name: cookieName, Value: values[1]})
		if c := b.Choice(r); !c.Made || len(c.Granted) != 0 {
			t.Errorf("%v: Choice = %+v, want the Reject", values, c)
		}
	}
}

// New copies its config: a caller that reuses the slices for a second
// battery changes nothing in the first.
func TestNewCopiesItsConfig(t *testing.T) {
	cfg := testConfig()
	b := New(cfg)
	cfg.Categories[0] = Category{Name: "social", Label: "Social"}
	cfg.Scripts[0].Name = "other"
	copy(cfg.Scripts[1].JS, "xxxxxx")
	if b.cfg.Categories[0].Name != "analytics" || b.cfg.Scripts[0].Name != "probe" || strings.HasPrefix(string(b.cfg.Scripts[1].JS), "x") {
		t.Errorf("the caller's slices changed the battery: %+v", b.cfg)
	}
}

// MaxAge defaults to 182 days and is bounded to 24 hours..395 days.
func TestMaxAgeBounded(t *testing.T) {
	if got := New(testConfig()).cfg.MaxAge; got != 182*24*time.Hour {
		t.Errorf("default MaxAge = %v", got)
	}
	for _, d := range []time.Duration{time.Hour, 23 * time.Hour, 396 * 24 * time.Hour, -time.Hour} {
		cfg := testConfig()
		cfg.MaxAge = d
		mustPanic(t, "MaxAge "+d.String(), func() { New(cfg) })
	}
	for _, d := range []time.Duration{24 * time.Hour, 395 * 24 * time.Hour} {
		cfg := testConfig()
		cfg.MaxAge = d
		New(cfg)
	}
}

// Config the battery cannot act on fails at New.
func TestConfigRefusesIneffective(t *testing.T) {
	for name, mut := range map[string]func(*Config){
		"notice with categories": func(c *Config) { c.Mode = NoticeOnly; c.Scripts = nil },
		"notice with scripts":    func(c *Config) { c.Mode = NoticeOnly; c.Categories = nil },
		"script unknown cat":     func(c *Config) { c.Scripts = []Script{{Category: "social", Name: "probe", JS: []byte(probeJS)}} },
		"script no js":           func(c *Config) { c.Scripts = []Script{{Category: "analytics", Name: "empty"}} },
		"script bad name":        func(c *Config) { c.Scripts = []Script{{Category: "analytics", Name: "Bad Name", JS: []byte(probeJS)}} },
		"bad category name":      func(c *Config) { c.Categories[0].Name = "Analytics" },
		"long category name":     func(c *Config) { c.Categories[0].Name = strings.Repeat("a", 25) },
		"necessary is reserved":  func(c *Config) { c.Categories[0].Name = "necessary" },
		"none is reserved":       func(c *Config) { c.Categories[0].Name = "none" },
		"duplicate category":     func(c *Config) { c.Categories[1].Name = "analytics" },
		"no label":               func(c *Config) { c.Categories[0].Label = "" },
		"session cookie":         func(c *Config) { c.Categories[0].Cookies = []string{"__Host-gofastr-session"} },
		"pattern over sessions":  func(c *Config) { c.Categories[0].Cookies = []string{"__*"} },
		"auth session cookie":    func(c *Config) { c.Categories[0].Cookies = []string{"__Host-session"} },
		"dev session cookie":     func(c *Config) { c.Categories[0].Cookies = []string{"session_id"} },
		"http csrf cookie":       func(c *Config) { c.Categories[0].Cookies = []string{"csrf_token"} },
		"desktop cookie":         func(c *Config) { c.Categories[0].Cookies = []string{"__gofastr_desktop*"} },
		"pattern over csrf":      func(c *Config) { c.Categories[0].Cookies = []string{"auth_*"} },
		"banner dismissals":      func(c *Config) { c.Categories[0].Cookies = []string{"gofastr.banner-dismiss.x"} },
		"not a cookie name":      func(c *Config) { c.Categories[0].Cookies = []string{"a b"} },
		"bare star":              func(c *Config) { c.Categories[0].Cookies = []string{"*"} },
		"star in the middle":     func(c *Config) { c.Categories[0].Cookies = []string{"_g*a"} },
		"no version":             func(c *Config) { c.PolicyVersion = "" },
		"bad version":            func(c *Config) { c.PolicyVersion = "1.0" },
		"long version":           func(c *Config) { c.PolicyVersion = strings.Repeat("1", 17) },
		"no policy href":         func(c *Config) { c.PolicyHref = "" },
		"relative policy href":   func(c *Config) { c.PolicyHref = "cookies" },
		"unsafe policy href":     func(c *Config) { c.PolicyHref = "javascript:alert(1)" },
		"consent no categories":  func(c *Config) { c.Categories = nil; c.Scripts = nil },
		"script declared twice":  func(c *Config) { c.Scripts = append(c.Scripts, c.Scripts[0]) },
		"33 categories": func(c *Config) {
			c.Categories = make([]Category, 33)
			for i := range c.Categories {
				c.Categories[i] = Category{Name: "c" + strconv.Itoa(i), Label: "C"}
			}
			c.Scripts = nil
		},
	} {
		cfg := testConfig()
		mut(&cfg)
		mustPanic(t, name, func() { New(cfg) })
	}
	New(noticeConfig())
	cfg := testConfig()
	cfg.Categories[0].Cookies = []string{"vendor+id", "session_recording", "_ga_*"}
	New(cfg)
}

// A gated script's tag renders only for a category the visitor granted,
// and never beside the banner.
func TestScriptOnlyWhenGranted(t *testing.T) {
	b := New(testConfig())
	render := func(v string) string {
		r := reqWithCookie(cookieName, v)
		return string(b.Banner(coreapp.WithRequest(context.Background(), r), coreapp.Match{}))
	}
	form := `action="` + Path + `"`
	none := render("")
	if strings.Contains(none, "<script") || !strings.Contains(none, form) {
		t.Errorf("no choice: want the banner and no script:\n%s", none)
	}
	granted := render(cookieValue("v1", time.Now(), "analytics"))
	if !strings.Contains(granted, probePath) || strings.Contains(granted, "adprobe") {
		t.Errorf("analytics granted: scripts wrong:\n%s", granted)
	}
	if strings.Contains(granted, form) {
		t.Errorf("banner rendered after a choice:\n%s", granted)
	}
	if rejected := render(cookieValue("v1", time.Now())); rejected != "" {
		t.Errorf("rejected: want nothing, got:\n%s", rejected)
	}
	if out := string(b.Banner(context.Background(), coreapp.Match{})); !strings.Contains(out, form) {
		t.Errorf("no request: want the banner:\n%s", out)
	}
}

// Nothing the battery renders needs a server, so a static export gets
// none of it: no banner posting to a missing endpoint, no scripts.
func TestRendersNothingInStaticExport(t *testing.T) {
	b := New(testConfig())
	_, host := consentSite(t, b)
	granted := reqWithCookie(cookieName, cookieValue("v1", time.Now(), "analytics"))
	for _, path := range []string{"/", "/cookies"} {
		for _, ctx := range []context.Context{context.Background(), coreapp.WithRequest(context.Background(), granted)} {
			page, err := host.RenderStaticPage(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			for _, bad := range []string{`action="` + Path + `"`, Path + "/", `name="choice"`} {
				if strings.Contains(page, bad) {
					t.Errorf("static %s carries %s", path, bad)
				}
			}
		}
	}
	page, err := host.RenderStaticPage(context.Background(), "/cookies")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page, "Our cookie policy.") {
		t.Error("static settings page dropped the policy text")
	}
}

func TestSettingsLinkNamesThePolicy(t *testing.T) {
	b := New(testConfig())
	if out := string(b.SettingsLink(context.Background())); !strings.Contains(out, `href="/cookies"`) {
		t.Errorf("SettingsLink = %s", out)
	}
}

// A choice sets the cookie and answers 303 to the page the visitor was
// on, uncached.
func TestChoiceRedirectsBack(t *testing.T) {
	b := New(testConfig())
	app, _ := consentSite(t, b, framework.WithoutDefaultMiddleware())
	rec := serve(app.Router(), formPost(url.Values{"choice": {"accept"}, "return": {"/pricing?plan=pro"}}))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	if loc := rec.Header().Get("Location"); loc != "/pricing?plan=pro" {
		t.Errorf("Location = %q", loc)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q", cc)
	}
	c := setCookie(t, rec)
	if !regexp.MustCompile(`^1\.v1\.\d+\.analytics_ads$`).MatchString(c.Value) {
		t.Errorf("cookie value = %q", c.Value)
	}
	page := pageWith(t, app.Router(), "/", c)
	if strings.Contains(page, `name="choice"`) {
		t.Error("the banner came back after a choice")
	}
	if !strings.Contains(page, probePath) {
		t.Error("the granted category's script is missing")
	}

	rec = serve(app.Router(), formPost(url.Values{"choice": {"save"}, "grant.ads": {"1"}, "grant.tracking": {"1"}, "return": {"/"}}))
	if c := setCookie(t, rec); !strings.HasSuffix(c.Value, ".ads") {
		t.Errorf("save: cookie value = %q, want only ads", c.Value)
	}
	rec = serve(app.Router(), formPost(url.Values{"choice": {"reject"}, "grant.ads": {"1"}}))
	if c := setCookie(t, rec); !strings.HasSuffix(c.Value, ".none") {
		t.Errorf("reject: cookie value = %q, want none", c.Value)
	}
	if loc := rec.Header().Get("Location"); loc != "/" {
		t.Errorf("no return: Location = %q, want /", loc)
	}
}

// A choice the mode does not offer, or a malformed body, is a 400, a body
// over the cap a 413 and any other media type a 415; none sets a cookie.
func TestBadChoiceRefused(t *testing.T) {
	b := New(testConfig())
	app, _ := consentSite(t, b, framework.WithoutDefaultMiddleware())
	n := New(noticeConfig())
	nApp, _ := consentSite(t, n, framework.WithoutDefaultMiddleware())
	asType := func(r *http.Request, ct string) *http.Request { r.Header.Set("Content-Type", ct); return r }
	for name, tc := range map[string]struct {
		h    http.Handler
		r    *http.Request
		want int
	}{
		"unknown choice":  {app.Router(), formPost(url.Values{"choice": {"all"}}), 400},
		"ack in consent":  {app.Router(), formPost(url.Values{"choice": {"ack"}}), 400},
		"accept in notic": {nApp.Router(), formPost(url.Values{"choice": {"accept"}}), 400},
		"two choices":     {app.Router(), formPost(url.Values{"choice": {"reject", "accept"}}), 400},
		"no choice":       {app.Router(), formPost(url.Values{}), 400},
		"over the cap":    {app.Router(), formPost(url.Values{"choice": {"accept"}, "return": {strings.Repeat("a", maxBodyBytes)}}), 413},
		"json":            {app.Router(), asType(formPost(url.Values{"choice": {"accept"}}), "application/json"), 415},
		"no media type":   {app.Router(), asType(formPost(url.Values{"choice": {"accept"}}), ""), 415},
	} {
		rec := serve(tc.h, tc.r)
		if rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d", name, rec.Code, tc.want)
		}
		if len(rec.Result().Cookies()) != 0 {
			t.Errorf("%s: set a cookie", name)
		}
	}
	rec := serve(nApp.Router(), formPost(url.Values{"choice": {"ack"}, "policy": {"1"}, "return": {"/"}}))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("notice ack = %d", rec.Code)
	}
	if c := setCookie(t, rec); !regexp.MustCompile(`^1\.1\.\d+\.none$`).MatchString(c.Value) {
		t.Errorf("notice cookie = %q", c.Value)
	}
}

// OnChoice hears every saved choice with what was granted.
func TestOnChoiceCalled(t *testing.T) {
	cfg := testConfig()
	var got []Choice
	cfg.OnChoice = func(_ context.Context, c Choice) { got = append(got, c) }
	b := New(cfg)
	app, _ := consentSite(t, b, framework.WithoutDefaultMiddleware())
	serve(app.Router(), formPost(url.Values{"choice": {"accept"}}))
	serve(app.Router(), formPost(url.Values{"choice": {"reject"}}))
	serve(app.Router(), formPost(url.Values{"choice": {"bogus"}}))
	if len(got) != 2 {
		t.Fatalf("OnChoice calls = %d, want 2", len(got))
	}
	if !got[0].Made || got[0].Policy != "v1" || strings.Join(got[0].Granted, ",") != "analytics,ads" || time.Since(got[0].At) > time.Minute {
		t.Errorf("accept choice = %+v", got[0])
	}
	if len(got[1].Granted) != 0 {
		t.Errorf("reject choice granted %v", got[1].Granted)
	}
}

// The browser has its answer, cookie included, before OnChoice runs: a
// slow consent log must not let an older save land after a later Reject.
func TestAnswerDoesNotWaitForOnChoice(t *testing.T) {
	cfg := testConfig()
	release := make(chan struct{})
	cfg.OnChoice = func(context.Context, Choice) { <-release }
	app, _ := consentSite(t, New(cfg))
	srv := httptest.NewServer(app.Router())
	defer srv.Close()
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, _ := http.NewRequest(http.MethodPost, srv.URL+Path, strings.NewReader("choice=accept&policy=v1"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := client.Do(r)
	if err == nil {
		res.Body.Close()
		client.CloseIdleConnections()
	}
	close(release)
	if err != nil {
		t.Fatalf("the answer waited for OnChoice: %v", err)
	}
	if res.StatusCode != http.StatusSeeOther || len(res.Cookies()) == 0 {
		t.Errorf("answer = %d, cookies %v", res.StatusCode, res.Cookies())
	}
}

// A visitor who leaves before OnChoice ends does not cancel its context.
func TestOnChoiceOutlivesTheRequest(t *testing.T) {
	cfg := testConfig()
	ctx, leave := context.WithCancel(context.Background())
	var err error
	bounded := false
	cfg.OnChoice = func(ctx context.Context, _ Choice) {
		leave()
		err = ctx.Err()
		_, bounded = ctx.Deadline()
	}
	app, _ := consentSite(t, New(cfg), framework.WithoutDefaultMiddleware())
	serve(app.Router(), formPost(url.Values{"choice": {"accept"}}).WithContext(ctx))
	if ctx.Err() == nil || err != nil {
		t.Errorf("OnChoice ran: %v, its context: %v", ctx.Err() != nil, err)
	}
	if !bounded {
		t.Error("a stalled OnChoice holds its request open for good")
	}
}

// The settings form comes back to its own address when a route parameter
// holds an escaped character.
func TestSettingsReturnKeepsEscapes(t *testing.T) {
	s := SettingsScreen(New(testConfig()), "").(interface {
		RenderCtx(context.Context) render.HTML
	})
	r := httptest.NewRequest(http.MethodGet, "/shops/acme%23west/cookies", nil)
	if out := string(s.RenderCtx(coreapp.WithRequest(context.Background(), r))); !strings.Contains(out, `value="/shops/acme%23west/cookies?saved=1"`) {
		t.Errorf("return path lost its escape:\n%s", out)
	}
	if got := savedPath("/shops/acme%23west/cookies?saved=1", savedStale); got != "/shops/acme%23west/cookies?saved=stale" {
		t.Errorf("savedPath = %q", got)
	}
}

// Under locale prefixes both forms name the localized page, so the
// answer does not switch the visitor's language.
func TestReturnKeepsTheLocale(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("es", phraseSettings.Key(), i18n.Message{Text: "Ajustes de cookies"})
	app, _ := consentSite(t, New(testConfig()),
		framework.WithI18n(i18n.NewTranslator(cat, "en")), framework.WithLocalePrefixes())
	for path, want := range map[string]string{"/es": "/es", "/es/pricing?plan=pro": "/es/pricing?plan=pro", "/es/cookies": "/es/cookies?saved=1", "/cookies": "/cookies?saved=1", "/es/cookies?source=footer": "/es/cookies?saved=1&amp;source=footer"} {
		page := pageWith(t, app.Router(), path, nil)
		if !strings.Contains(page, `value="`+want+`"`) {
			t.Errorf("%s: no form returns to %s", path, want)
			continue
		}
		rec := serve(app.Router(), formPost(url.Values{"choice": {"reject"}, "return": {html.UnescapeString(want)}}))
		if loc := rec.Header().Get("Location"); loc != html.UnescapeString(want) {
			t.Errorf("%s: Location = %q, want %q", path, loc, want)
		}
	}
}

// A cross-site form post cannot set anyone's consent.
func TestCrossSiteChoiceRefused(t *testing.T) {
	b := New(testConfig())
	app, _ := consentSite(t, b, framework.WithoutDefaultMiddleware())
	r := formPost(url.Values{"choice": {"accept"}})
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := serve(app.Router(), r)
	if rec.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rec.Code)
	}
	if v := rec.Header().Values("Set-Cookie"); len(v) != 0 {
		t.Errorf("Set-Cookie = %v", v)
	}
	r = formPost(url.Values{"choice": {"accept"}})
	r.Header.Del("Sec-Fetch-Site")
	r.Header.Set("Origin", "https://evil.example")
	if rec := serve(app.Router(), r); rec.Code != http.StatusForbidden || len(rec.Header().Values("Set-Cookie")) != 0 {
		t.Errorf("foreign Origin: %d %v", rec.Code, rec.Header().Values("Set-Cookie"))
	}
}

var csrfField = regexp.MustCompile(`name="_csrf" value="([^"]+)"`)

// Under middleware.CSRF the banner's form carries the token, and a post
// without it is refused.
func TestWorksUnderCSRF(t *testing.T) {
	b := New(testConfig())
	app, _ := consentSite(t, b, framework.WithoutDefaultMiddleware())
	app.Use(middleware.CSRF(middleware.CSRFConfig{SecretKey: []byte("consent-test-key-consent-test-key")}))
	rec := serve(app.Router(), httptest.NewRequest(http.MethodGet, "/", nil))
	m := csrfField.FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatalf("banner form has no _csrf:\n%s", rec.Body)
	}
	var csrf *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "csrf_token" {
			csrf = c
		}
	}
	if csrf == nil {
		t.Fatal("no CSRF cookie")
	}
	form := formPost(url.Values{"choice": {"reject"}, "return": {"/"}, "_csrf": {m[1]}})
	form.AddCookie(csrf)
	if rec := serve(app.Router(), form); rec.Code != http.StatusSeeOther {
		t.Errorf("form with _csrf = %d %s", rec.Code, rec.Body)
	}
	bare := formPost(url.Values{"choice": {"accept"}})
	bare.AddCookie(csrf)
	rec = serve(app.Router(), bare)
	if rec.Code != http.StatusForbidden || len(rec.Header().Values("Set-Cookie")) != 0 {
		t.Errorf("no token = %d %v, want 403 and no cookie", rec.Code, rec.Header().Values("Set-Cookie"))
	}
}

// The redirect never leaves the origin.
func TestReturnStaysOnOrigin(t *testing.T) {
	b := New(testConfig())
	app, _ := consentSite(t, b, framework.WithoutDefaultMiddleware())
	for ret, want := range map[string]string{
		"/pricing?plan=pro":     "/pricing?plan=pro",
		"//evil.example/":       "/",
		"https://evil.example/": "/",
		`/\evil.example`:        "/",
		"javascript:alert(1)":   "/",
		"pricing":               "/",
		"":                      "/",
	} {
		rec := serve(app.Router(), formPost(url.Values{"choice": {"reject"}, "return": {ret}}))
		if loc := rec.Header().Get("Location"); loc != want {
			t.Errorf("return %q: Location = %q, want %q", ret, loc, want)
		}
	}
}

// The cookie is first-party, script-proof, sent on top-level
// navigation, Secure and __Host- over HTTPS, and lives MaxAge.
func TestCookieAttributes(t *testing.T) {
	cfg := testConfig()
	cfg.MaxAge = 30 * 24 * time.Hour
	b := New(cfg)
	app, _ := consentSite(t, b, framework.WithoutDefaultMiddleware())
	c := setCookie(t, serve(app.Router(), formPost(url.Values{"choice": {"reject"}})))
	if c.Name != cookieName || c.Secure || !c.HttpOnly || c.Path != "/" || c.SameSite != http.SameSiteLaxMode || c.MaxAge != 30*24*3600 || c.Domain != "" {
		t.Errorf("HTTP cookie = %+v", c)
	}
	c = setCookie(t, serve(app.Router(), httpsReq(formPost(url.Values{"choice": {"reject"}}))))
	if c.Name != secureCookieName || !c.Secure || !c.HttpOnly || c.Path != "/" || c.SameSite != http.SameSiteLaxMode || c.Domain != "" {
		t.Errorf("HTTPS cookie = %+v", c)
	}
	for proxy, want := range map[string]string{"192.0.2.0/24": secureCookieName, "10.0.0.0/8": cookieName} {
		app, _ := consentSite(t, New(cfg), framework.WithoutDefaultMiddleware(), framework.WithConfig(framework.AppConfig{TrustedProxies: []string{proxy}}))
		r := formPost(url.Values{"choice": {"reject"}})
		r.Header.Set("X-Forwarded-Proto", "https")
		if c := setCookie(t, serve(app.Router(), r)); c.Name != want || c.Secure != (want == secureCookieName) {
			t.Errorf("trusting %s, a post forwarded from HTTPS set %+v, want %s", proxy, c, want)
		}
	}
}

// The settings page saves through a plain form and comes back to
// itself saying so.
func TestSettingsSavesAndReturns(t *testing.T) {
	b := New(testConfig())
	app, _ := consentSite(t, b, framework.WithoutDefaultMiddleware())
	page := pageWith(t, app.Router(), "/cookies", nil)
	if !strings.Contains(page, `value="/cookies?saved=1"`) || !strings.Contains(page, "Our cookie policy.") {
		t.Fatalf("settings page:\n%s", page)
	}
	rec := serve(app.Router(), formPost(url.Values{"choice": {"save"}, "grant.analytics": {"1"}, "return": {"/cookies?saved=1"}}))
	if loc := rec.Header().Get("Location"); loc != "/cookies?saved=1" {
		t.Fatalf("Location = %q", loc)
	}
	page = pageWith(t, app.Router(), "/cookies?saved=1", setCookie(t, rec))
	if !strings.Contains(page, "Your choice is saved.") {
		t.Errorf("no saved note:\n%s", page)
	}
	if !regexp.MustCompile(`checked=""[^>]*name="grant.analytics"`).MatchString(page) {
		t.Errorf("saved grant not ticked:\n%s", page)
	}
	if page := pageWith(t, app.Router(), "/cookies?saved=1", nil); strings.Contains(page, "Your choice is saved.") || !strings.Contains(page, "Your choice was not saved.") {
		t.Error("a browser that kept no cookie is told its choice is saved")
	}
}

// A settings form left open in another tab must not bring back a grant
// the visitor has since withdrawn: its save is not kept, and the page
// comes back showing the current choice.
func TestStaleSettingsSaveIsNotKept(t *testing.T) {
	b := New(testConfig())
	app, _ := consentSite(t, b, framework.WithoutDefaultMiddleware())
	granted := &http.Cookie{Name: cookieName, Value: cookieValue("v1", time.Now().Add(-time.Minute), "analytics")}
	withdrawn := &http.Cookie{Name: cookieName, Value: cookieValue("v1", time.Now())}
	form := func(page string) url.Values {
		m := regexp.MustCompile(`name="from"[^>]*value="([^"]+)"|value="([^"]+)"[^>]*name="from"`).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("the settings form does not say which choice it shows:\n%s", page)
		}
		return url.Values{"choice": {"save"}, "grant.analytics": {"1"}, "from": {m[1] + m[2]}, "return": {"/cookies?saved=1"}}
	}
	post := func(v url.Values, c *http.Cookie) *httptest.ResponseRecorder {
		r := formPost(v)
		if c != nil {
			r.AddCookie(c)
		}
		return serve(app.Router(), r)
	}
	for what, shown := range map[string]*http.Cookie{"a grant": granted, "no choice": nil} {
		rec := post(form(pageWith(t, app.Router(), "/cookies", shown)), withdrawn)
		if rec.Code != http.StatusSeeOther || len(rec.Result().Cookies()) != 0 {
			t.Errorf("form showing %s: %d, Set-Cookie %v; want a 303 and no cookie", what, rec.Code, rec.Result().Cookies())
		}
		page := pageWith(t, app.Router(), rec.Header().Get("Location"), withdrawn)
		if !strings.Contains(page, "Nothing was saved") || strings.Contains(page, "Your choice is saved.") {
			t.Errorf("form showing %s: %s does not say nothing was saved", what, rec.Header().Get("Location"))
		}
	}
	if rec := post(form(pageWith(t, app.Router(), "/cookies", granted)), granted); !strings.HasSuffix(setCookie(t, rec).Value, ".analytics") {
		t.Error("a save from the current form was not kept")
	}
	stale := form(pageWith(t, app.Router(), "/cookies", granted))
	stale.Set("choice", "reject")
	if rec := post(stale, withdrawn); !strings.HasSuffix(setCookie(t, rec).Value, ".none") {
		t.Error("a Reject all from an old form was not kept")
	}
}

// A form shows one policy. A grant sent from it after the policy changed is
// not kept, whichever form it was; a refusal is.
func TestGrantCountsForThePolicyShown(t *testing.T) {
	cfg := testConfig()
	cfg.PolicyVersion = "v2"
	app, _ := consentSite(t, New(cfg), framework.WithoutDefaultMiddleware())
	notice, _ := consentSite(t, New(noticeConfig()), framework.WithoutDefaultMiddleware())
	for name, tc := range map[string]struct {
		h    http.Handler
		form url.Values
		to   string
		kept bool
	}{
		"accept":              {app.Router(), url.Values{"choice": {"accept"}}, "/pricing", false},
		"save a grant":        {app.Router(), url.Values{"choice": {"save"}, "grant.ads": {"1"}}, "/pricing", false},
		"settings accept":     {app.Router(), url.Values{"choice": {"accept"}, "from": {"none"}}, "/pricing?saved=stale", false},
		"no policy named":     {app.Router(), url.Values{"choice": {"accept"}, "policy": {""}}, "/pricing", false},
		"save with no boxes":  {app.Router(), url.Values{"choice": {"save"}}, "/pricing", true},
		"settings all off":    {app.Router(), url.Values{"choice": {"save"}, "from": {"1.v1.1.analytics"}}, "/pricing", true},
		"grant since removed": {app.Router(), url.Values{"choice": {"save"}, "grant.video": {"1"}}, "/pricing", false},
		"accept this policy":  {app.Router(), url.Values{"choice": {"accept"}, "policy": {"v2"}}, "/pricing", true},
		"reject":              {app.Router(), url.Values{"choice": {"reject"}}, "/pricing", true},
		"notice, another one": {notice.Router(), url.Values{"choice": {"ack"}, "policy": {"0"}}, "/pricing", false},
	} {
		tc.form.Set("return", "/pricing")
		rec := serve(tc.h, formPost(tc.form))
		if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != tc.to {
			t.Errorf("%s: %d to %q, want 303 to %q", name, rec.Code, loc, tc.to)
		}
		if kept := len(rec.Result().Cookies()) > 0; kept != tc.kept {
			t.Errorf("%s: kept = %v, want %v", name, kept, tc.kept)
		}
	}
	for _, path := range []string{"/", "/cookies"} {
		if page := pageWith(t, app.Router(), path, nil); !regexp.MustCompile(`name="policy"[^>]*value="v2"`).MatchString(page) {
			t.Errorf("%s: the form does not name its policy", path)
		}
	}
}

// visitorPost is a form post to host, over plain http only on localhost.
func visitorPost(host string, values url.Values, cookies ...string) *http.Request {
	r := formPost(values)
	if host != "localhost" {
		r = httpsReq(r)
	}
	r.Host = host
	for _, n := range cookies {
		r.AddCookie(&http.Cookie{Name: n, Value: "1"})
	}
	return r
}

func jarOf(c *http.Cookie) string {
	if !c.Secure {
		return c.Domain + " insecure"
	}
	if c.Partitioned {
		return c.Domain + " partitioned"
	}
	return c.Domain
}

// However many cookies or host labels a request names, the answer keeps the
// choice, stays small and logs nothing.
func TestRefusalAnswerIsBounded(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	cfg := testConfig()
	cfg.Categories[0].Cookies = []string{"_ga_*"}
	b := New(cfg)
	names := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "_ga_" + strconv.Itoa(i)
		}
		return out
	}
	for name, tc := range map[string]struct {
		host     string
		cookies  []string
		min, max int
	}{
		"a visitor's cookies":     {"www.shop.example", names(12), 12 * 6, 12 * 6},
		"many cookies":            {"www.shop.example", names(300), 60, 200},
		"many labels":             {strings.Repeat("a.", 120) + "example", names(5), 0, 0},
		"host too long":           {strings.Repeat("a.", 300) + "example", names(10), 0, 0},
		"host no domain name":     {"a_b.shop.example", names(10), 40, 40},
		"parent no domain":        {"shop.1.2", names(1), 4, 4},
		"a long name comes first": {"www.shop.example", append([]string{"_ga_" + strings.Repeat("x", 20000)}, names(12)...), 12 * 6, 12 * 6},
	} {
		app, _ := consentSite(t, b, framework.WithoutDefaultMiddleware())
		r := visitorPost(tc.host, url.Values{"choice": {"reject"}}, tc.cookies...)
		rec := serve(app.Router(), r)
		sent, size := rec.Header().Values("Set-Cookie"), 0
		for _, v := range sent[1:] {
			size += len("Set-Cookie: \r\n") + len(v)
		}
		if n := len(sent) - 1; n < tc.min || n > tc.max || size > maxDeleteBytes {
			t.Errorf("%s: %d deletions in %d bytes, want %d to %d in at most %d", name, n, size, tc.min, tc.max, maxDeleteBytes)
		}
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(sent[0], cookieNameFor(r)+"=") {
			t.Errorf("%s: answer %d, first cookie %.60q, want the choice", name, rec.Code, sent[0])
		}
	}
	if logged.Len() > 0 {
		t.Errorf("%d bytes logged, starting %.200q", logged.Len(), logged.String())
	}
}

// What one answer has no room for, the next ones delete.
func TestRepeatedRefusalsDeleteTheRest(t *testing.T) {
	cfg := testConfig()
	cfg.Categories[0].Cookies = []string{"_ga_*"}
	b := New(cfg)
	kept := []string{"_ga_" + strings.Repeat("x", 2000)}
	for i := range 40 {
		kept = append(kept, "_ga_"+strconv.Itoa(i))
	}
	for range 3 {
		app, _ := consentSite(t, b, framework.WithoutDefaultMiddleware())
		jars := map[string]int{}
		for _, c := range serve(app.Router(), visitorPost("www.shop.example", url.Values{"choice": {"reject"}}, kept...)).Result().Cookies() {
			jars[c.Name]++
		}
		kept = slices.DeleteFunc(kept, func(n string) bool { return jars[n] == 6 })
	}
	if len(kept) != 1 || len(kept[0]) < 2000 {
		t.Errorf("%d cookies kept after three refusals, want only the one too long to delete: %.80q", len(kept), kept)
	}
}

// Refusing a category deletes the cookies it names, partitioned or not, on
// every domain a script could have set them for, and leaves all others.
func TestRefusingDeletesTheCategorysCookies(t *testing.T) {
	cfg := testConfig()
	cfg.Categories[0].Cookies = []string{"_ga", "_ga_*", "shared"}
	cfg.Categories[1].Cookies = []string{"ad", "shared"}
	b := New(cfg)
	deleted := func(host string, values url.Values) map[string][]string {
		app, _ := consentSite(t, b, framework.WithoutDefaultMiddleware())
		r := visitorPost(host, values, "_ga", "_ga_X1", "_gat", "shared", "ad", "session")
		out := map[string][]string{}
		for _, c := range serve(app.Router(), r).Result().Cookies() {
			if c.Name == cookieNameFor(r) {
				continue
			}
			if c.MaxAge >= 0 || c.Path != "/" {
				t.Errorf("%s is not deleted by %+v", c.Name, c)
			}
			out[c.Name] = append(out[c.Name], jarOf(c))
		}
		return out
	}
	all := []string{"", " partitioned", "www.shop.example", "www.shop.example partitioned", "shop.example", "shop.example partitioned"}
	address, plain := all[:2], []string{" insecure", "", " partitioned"}
	for _, tc := range []struct {
		name, host string
		form       url.Values
		want       map[string][]string
	}{
		{"reject", "www.shop.example:8443", url.Values{"choice": {"reject"}}, map[string][]string{"_ga": all, "_ga_X1": all, "shared": all, "ad": all}},
		{"grant ads only", "www.shop.example", url.Values{"choice": {"save"}, "grant.ads": {"1"}}, map[string][]string{"_ga": all, "_ga_X1": all}},
		{"accept", "www.shop.example", url.Values{"choice": {"accept"}}, map[string][]string{}},
		{"reject over http", "localhost", url.Values{"choice": {"reject"}}, map[string][]string{"_ga": plain, "_ga_X1": plain, "shared": plain, "ad": plain}},
		{"reject on an address", "192.0.2.7:80", url.Values{"choice": {"reject"}}, map[string][]string{"_ga": address, "_ga_X1": address, "shared": address, "ad": address}},
	} {
		if got := deleted(tc.host, tc.form); !maps.EqualFunc(got, tc.want, slices.Equal[[]string]) {
			t.Errorf("%s: deleted %v, want %v", tc.name, got, tc.want)
		}
	}
}

// On the settings page the settings form asks; a second set of buttons in
// the banner would only repeat it. A notice has no settings form.
func TestSettingsPageHasOneForm(t *testing.T) {
	absolute, withPort, otherPort, elsewhere := testConfig(), testConfig(), testConfig(), testConfig()
	withPort.PolicyHref, otherPort.PolicyHref = "https://Example.com:0443/cookies", "https://example.com:8443/cookies"
	absolute.PolicyHref, elsewhere.PolicyHref = "https://example.com/cookies", "https://legal.example/cookies"
	relative := testConfig()
	relative.PolicyHref = "/legal/../cookies"
	for name, tc := range map[string]struct {
		cfg  Config
		path string
		want int
	}{
		"full address of here": {absolute, "/cookies", 1},
		"with its port":        {withPort, "/cookies", 1},
		"relative address":     {relative, "/cookies", 1},
		"policy on other port": {otherPort, "/cookies", 3},
		"policy on other host": {elsewhere, "/cookies", 3},
		"settings page":        {testConfig(), "/cookies", 1},
		"settings with query":  {testConfig(), "/cookies?saved=stale", 1},
		"notice's policy page": {noticeConfig(), "/cookies", 1},
		"another page":         {testConfig(), "/pricing", 2},
	} {
		app, _ := consentSite(t, New(tc.cfg), framework.WithoutDefaultMiddleware())
		if got := strings.Count(pageWith(t, app.Router(), tc.path, nil), `action="`+Path+`"`); got != tc.want {
			t.Errorf("%s: %d consent forms, want %d", name, got, tc.want)
		}
	}
}

// A policy address may name a locale; the router takes the prefix off the
// page's own path.
func TestSettingsPageHasOneFormInEveryLocale(t *testing.T) {
	cfg := testConfig()
	cfg.PolicyHref = "/es/cookies"
	cat := i18n.NewMapCatalog()
	cat.Set("es", phraseSettings.Key(), i18n.Message{Text: "Ajustes de cookies"})
	app, _ := consentSite(t, New(cfg), framework.WithI18n(i18n.NewTranslator(cat, "en")), framework.WithLocalePrefixes())
	for _, path := range []string{"/es/cookies", "/cookies"} {
		if got := strings.Count(pageWith(t, app.Router(), path, nil), `action="`+Path+`"`); got != 1 {
			t.Errorf("%s: %d consent forms, want 1", path, got)
		}
	}
}

// A page names the exact script its visitor granted; a server that holds
// another version under that name does not answer with it.
func TestOutdatedScriptAddressIsNotServed(t *testing.T) {
	app, _ := consentSite(t, New(testConfig()), framework.WithoutDefaultMiddleware())
	s := testConfig().Scripts[0]
	for address, want := range map[string]int{
		uihost.ScriptURL(s.path(), s.JS):                http.StatusOK,
		uihost.ScriptURL(s.path(), []byte("/* old */")): http.StatusNotFound,
		s.path(): http.StatusNotFound,
	} {
		rec := serve(app.Router(), httptest.NewRequest(http.MethodGet, address, nil))
		if rec.Code != want || want != http.StatusOK && rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s = %d %q, want %d", address, rec.Code, rec.Header().Get("Cache-Control"), want)
		}
	}
}

// Gated scripts are served same-origin with a hash the page's URL names,
// and two batteries in one process serve and load only their own.
func TestEachBatteryServesItsOwnScripts(t *testing.T) {
	sites := map[string]http.Handler{}
	pages := map[string]string{}
	for _, name := range []string{"one", "two"} {
		cfg := testConfig()
		cfg.Scripts = []Script{{Category: "analytics", Name: name, JS: []byte("/* " + name + " */")}}
		b := New(cfg)
		app, _ := consentSite(t, b, framework.WithoutDefaultMiddleware())
		sites[name] = app.Router()
		pages[name] = pageWith(t, app.Router(), "/", &http.Cookie{Name: cookieName, Value: cookieValue("v1", time.Now(), "analytics")})
	}
	for name, other := range map[string]string{"one": "two", "two": "one"} {
		m := regexp.MustCompile(`<script defer="" src="(/__gofastr/consent/analytics/` + name + `\.js\?v=[^"]+)"></script>`).FindStringSubmatch(pages[name])
		if m == nil {
			t.Fatalf("site %s has no tag for its script:\n%s", name, pages[name])
		}
		if strings.Contains(pages[name], other+".js") {
			t.Errorf("site %s loads the script of site %s", name, other)
		}
		rec := serve(sites[name], httptest.NewRequest(http.MethodGet, m[1], nil))
		if rec.Body.String() != "/* "+name+" */" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/javascript") || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
			t.Errorf("%s = %d %v %q", m[1], rec.Code, rec.Header(), rec.Body)
		}
		if rec := serve(sites[name], httptest.NewRequest(http.MethodGet, uihost.ScriptURL(Path+"/analytics/"+other+".js", []byte("/* "+other+" */")), nil)); rec.Code != http.StatusNotFound {
			t.Errorf("site %s serves %s.js: %d", name, other, rec.Code)
		}
	}
}

// The banner re-renders with the route, so after a client navigation the
// form comes back to the page the visitor is on.
func TestBannerReturnsToTheCurrentPage(t *testing.T) {
	b := New(testConfig())
	app, _ := consentSite(t, b, framework.WithoutDefaultMiddleware())
	r := httptest.NewRequest(http.MethodGet, "/pricing?plan=pro", nil)
	r.Header.Set("X-Gofastr-Navigate", "1")
	r.Header.Set("X-Gofastr-From", "/")
	r.Header.Set("X-Gofastr-Fills", "2")
	if body := serve(app.Router(), r).Body.String(); !strings.Contains(body, `/pricing?plan=pro`) || !strings.Contains(body, "grant.analytics") {
		t.Errorf("the navigation did not refresh the banner's return path:\n%s", body)
	}
}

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
