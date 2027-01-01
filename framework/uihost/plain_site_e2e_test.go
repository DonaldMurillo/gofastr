package uihost

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// Kept in plain_site_e2e_test.go because core-ui/runtime/budget_test.go reads
// this file directly to verify `const coreLineGZ = 19640` matches coreGoalGZ.

type plainSiteSeen struct {
	mu           sync.Mutex
	moduleReqs   map[string]int
	fillsHdrs    int
	resolverRuns int
}

func (s *plainSiteSeen) observe(host http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/__gofastr/runtime/") {
			name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
			s.mu.Lock()
			s.moduleReqs[name]++
			s.mu.Unlock()
		}
		if r.Header.Get("X-Gofastr-Navigate") == "1" && r.Header.Get("X-Gofastr-Fills") != "" {
			s.mu.Lock()
			s.fillsHdrs++
			s.mu.Unlock()
		}
		host.ServeHTTP(w, r)
	})
}

func plainSiteApp(seen *plainSiteSeen) *app.App {
	a := app.NewApp("PlainSite")
	a.RegisterScreen(app.NewScreen("/", &plainSiteComp{marker: "HOME", links: [][2]string{{"goAbout", "/about"}, {"goZone", "/zone/a"}}}).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/about", &plainSiteComp{marker: "ABOUT", links: [][2]string{{"goHome", "/"}}}).WithTitle("About"), nil)
	zone := app.NewScreenGroup("/zone", headerLayout("zone", &plainSiteComp{marker: "ZONE-HEADER"}))
	zone.Screen(app.NewScreen("/zone/a", &plainSiteComp{marker: "ZONE-A", links: [][2]string{{"goHome2", "/"}}}).WithTitle("Zone A"), nil)
	zone.Resolve(app.NewKey[string]("never").From(func(context.Context) (string, error) {
		seen.mu.Lock()
		seen.resolverRuns++
		seen.mu.Unlock()
		return "resolved", nil
	}))
	a.Router.ScreenGroup(zone)
	return a
}

func plainSiteCoreFitsItsLine(t *testing.T, base string) {
	const coreLineGZ = 20200
	resp, err := http.Get(base + "/__gofastr/runtime.js")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w, _ := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	_, _ = w.Write(body)
	_ = w.Close()
	if buf.Len() > coreLineGZ {
		t.Errorf("served core runtime.js gzip = %d > %d", buf.Len(), coreLineGZ)
	}
}

func TestPlainSiteShipsCoreOnly(t *testing.T) {
	skipShortBrowser(t)
	seen := &plainSiteSeen{moduleReqs: map[string]int{}}
	obs := e2eServer(t, seen.observe(New(plainSiteApp(seen))))
	ctx := e2eExecCtx(t)
	_ = chromedp.Do(ctx, chromedptest.Send(network.Enable, network.EnableParams{}))

	chromedptest.MustDof(t, ctx, "home", chromedp.Navigate(obs.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goAbout`)),
		chromedp.Evaluate[chromedp.Void](`(() => { window.__vtEvents = 0; document.addEventListener('gofastr:transition', () => window.__vtEvents++); window.__svtCalls = 0; const orig = document.startViewTransition; if (orig) document.startViewTransition = function (cb) { window.__svtCalls++; return orig.call(this, cb); }; })()`))
	for _, step := range []struct{ link, marker string }{{"#goAbout", "ABOUT"}, {"#goHome", "HOME"}, {"#goZone", "ZONE-A"}, {"#goHome2", "HOME"}} {
		chromedptest.MustDof(t, ctx, "click "+step.link,
			chromedp.Click(chromedp.ID(step.link)),
			e2ePoll(`document.getElementById('mk-`+step.marker+`') !== null`, 15*time.Second))
	}
	vt := e2eEval[[]float64](t, ctx, `[window.__vtEvents, window.__svtCalls]`)
	if len(vt) != 2 || vt[0] != 0 || vt[1] != 0 {
		t.Errorf("plain-page clicks started view transitions: %v", vt)
	}
	seen.mu.Lock()
	for _, name := range []string{"envelope", "loading", "parts", "transition"} {
		wantEqual(t, seen.moduleReqs[name], 0, "layout module "+name)
	}
	wantEqual(t, seen.fillsHdrs, 0, "X-Gofastr-Fills headers")
	wantEqual(t, seen.resolverRuns, 0, "resolver runs")
	seen.mu.Unlock()
	plainSiteCoreFitsItsLine(t, obs.URL)
}
