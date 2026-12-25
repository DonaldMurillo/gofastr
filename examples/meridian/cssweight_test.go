package main

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/testkit/cssweight"
)

// meridianCSSCap is the most CSS, gzip-compressed, one Meridian page may
// ship. After the v0.101 component additions (Selection items/custom bar,
// collapsible Toolbar, ActionList variants, and mobile input sizing), the
// heaviest page is /admin/entities/customers at about 18,753 B.
const meridianCSSCap = 19 << 10

// meridianCSSFloor is the least CSS a styled page can ship: the theme
// alone is several times this. A page under it lost its stylesheets, and
// a cap-only gate would pass it.
const meridianCSSFloor = 1 << 10

// TestCSSWeightMeridian weighs the CSS of the signed-out pages the axe
// gate scans, then of the signed-in app and admin screens, against
// meridianCSSCap.
func TestCSSWeightMeridian(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds + boots the binary")
	}
	base := e2eBootApp(t)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	weigh := func(p string) {
		t.Helper()
		w, err := cssweight.Measure(client, base+p)
		if err != nil {
			t.Errorf("%s: %v", p, err)
			return
		}
		t.Logf("%-40s %s", p, w)
		if w.Gzip() > meridianCSSCap {
			t.Errorf("%s ships %d B of gzipped CSS, over the %d B cap", p, w.Gzip(), meridianCSSCap)
		}
		if w.Gzip() < meridianCSSFloor {
			t.Errorf("%s ships %s, under the %d B floor: its CSS went missing", p, w, meridianCSSFloor)
		}
	}
	for _, p := range meridianAnonPages {
		weigh(p)
	}
	resp, err := client.PostForm(base+"/auth/login", url.Values{
		"email": {"admin@meridian.dev"}, "password": {os.Getenv("ADMIN_SEED_PASSWORD")},
	})
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Request.URL.Path == "/auth/login" {
		t.Fatalf("login failed: status %d at %s", resp.StatusCode, resp.Request.URL)
	}
	signedIn := []string{
		"/app", "/app/customers", "/app/invoices", "/app/subscriptions",
		"/app/customers/create", "/admin", "/admin/queue", "/admin/audit", "/admin/revenue",
		"/admin/entities/customers", "/admin/entities/customers/create",
	}
	for _, p := range signedIn {
		weigh(p)
	}
}
