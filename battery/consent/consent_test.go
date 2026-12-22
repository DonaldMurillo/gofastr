package consent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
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
