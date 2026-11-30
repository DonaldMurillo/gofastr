package uihost

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/internal/redirecturl"
)

func TestRedirectChainWithQueryOrFragment(t *testing.T) {
	for _, c := range []struct{ name, middle, next, want string }{
		{"query", "/middle?view=all", "/new", "/new?view=all&lang=en"},
		{"fragment", "/middle#section", "/new", "/new?lang=en#section"},
		{"override", "/middle?la%6eg=first&view=all#section", "/new?lang=last#end", "/new?lang=last&view=all#end"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := app.NewApp("redirects")
			a.Redirect("/old", c.middle)
			a.Redirect("/middle", c.next)
			server := httptest.NewServer(New(a))
			t.Cleanup(server.Close)
			client := server.Client()
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			resp, err := client.Get(server.URL + "/old?lang=en")
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			got := fmt.Sprintf("%d Location: %s", resp.StatusCode, resp.Header.Get("Location"))
			want := fmt.Sprintf("%d Location: %s", http.StatusPermanentRedirect, c.want)
			if got != want {
				t.Errorf("GET /old?lang=en: got %s; want %s", got, want)
			} else {
				t.Log(got)
			}
		})
	}
}

// A declarative redirect dropped the query string on both arms, so
// /old-pricing?plan=pro&utm_source=x landed on a bare /pricing.
func TestRedirectKeepsQuery(t *testing.T) {
	a := app.NewApp("redirects")
	a.Register("/", &testHomeComp{}, nil)
	a.Register("/pricing", &testHomeComp{}, nil)
	a.Redirect("/old-pricing", "/pricing")
	a.Redirect("/promo", "/pricing?plan=team")
	ds := New(a)

	for _, c := range []struct{ url, want string }{
		{"/old-pricing?plan=pro&utm_source=x", "/pricing?plan=pro&utm_source=x"},
		{"/old-pricing", "/pricing"},
		// The target's own keys win; the request's other pairs follow.
		{"/promo?plan=pro&utm_source=x", "/pricing?plan=team&utm_source=x"},
	} {
		rec := httptest.NewRecorder()
		ds.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, c.url, nil))
		if rec.Code != http.StatusPermanentRedirect {
			t.Fatalf("GET %s: got %d, want 308", c.url, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != c.want {
			t.Errorf("GET %s: Location = %q, want %q", c.url, loc, c.want)
		}

		req := httptest.NewRequest(http.MethodGet, c.url, nil)
		req.Header.Set("X-Gofastr-Navigate", "1")
		rec = httptest.NewRecorder()
		ds.ServeHTTP(rec, req)
		if got := rec.Header().Get("X-Gofastr-Location"); got != c.want {
			t.Errorf("nav %s: X-Gofastr-Location = %q, want %q", c.url, got, c.want)
		}
	}
}

func TestRedirectChainMatchesEscapedPathLikeDirectGET(t *testing.T) {
	for _, slug := range []string{"a%2Fb", "a%2fb", "a%20b", "a%25b"} {
		t.Run(slug, func(t *testing.T) {
			a := app.NewApp("redirects")
			middle := "/legacy/" + slug
			a.Redirect("/old", middle+"?x=1")
			a.Redirect("/plain", middle)
			a.RedirectPattern("/legacy/{slug}", "/posts/{slug}")
			ds := New(a)
			location := func(path string) string {
				t.Helper()
				rec := httptest.NewRecorder()
				ds.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
				got := rec.Header().Get("Location")
				t.Logf("GET %s: %d Location: %s", path, rec.Code, got)
				if rec.Code != http.StatusPermanentRedirect {
					t.Fatalf("GET %s: got %d, want %d", path, rec.Code, http.StatusPermanentRedirect)
				}
				return got
			}
			direct := location(middle)
			if got := location("/plain"); got != direct {
				t.Errorf("plain chain = %q, want %q", got, direct)
			}
			if got := location("/old"); got != direct+"?x=1" {
				t.Errorf("query chain = %q, want %q", got, direct+"?x=1")
			}
		})
	}
}

func TestRedirectChainMatchesEscapedExactSource(t *testing.T) {
	a := app.NewApp("redirects")
	a.Redirect("/plain", "/caf%C3%A9")
	a.Redirect("/old", "/caf%C3%A9?x=1")
	a.Redirect("/caf%C3%A9", "/new")
	ds := New(a)
	for _, c := range []struct{ path, target string }{
		{"/plain", "/new"},
		{"/old", "/new?x=1"},
		{"/caf%C3%A9", "/new"},
	} {
		rec := httptest.NewRecorder()
		ds.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, c.path, nil))
		got := rec.Header().Get("Location")
		t.Logf("GET %s: %d Location: %s", c.path, rec.Code, got)
		if rec.Code != http.StatusPermanentRedirect || got != c.target {
			t.Errorf("GET %s: want %d Location: %s", c.path, http.StatusPermanentRedirect, c.target)
		}
	}
}

func TestCarryQueryKeepsFragmentLast(t *testing.T) {
	if got := redirecturl.CarryQuery("/pricing#plans", "a=1"); got != "/pricing?a=1#plans" {
		t.Errorf("carryQuery = %q, want /pricing?a=1#plans", got)
	}
}
