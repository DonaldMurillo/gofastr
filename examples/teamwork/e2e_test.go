package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// Browser tests drive the app in headless Chrome. Each person gets an
// isolated browser context, so two people sit side by side with their
// own cookies and SSE streams.

var (
	desktop = [2]int{1280, 800}
	phone   = [2]int{375, 812}
)

type tab struct {
	t    *testing.T
	b    *booted
	ctx  context.Context
	net  *netLog
	name string
}

// open is a browser window of the given size, signed in as who ("" stays
// signed out), with the network log on.
func (b *booted) open(t *testing.T, who string, size [2]int) *tab {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.WindowSize(size[0], size[1]), chromedptest.Timeout(240*time.Second))
	tb := &tab{t: t, b: b, ctx: ctx, net: listen(ctx), name: who}
	chromedptest.MustDo(t, ctx, chromedptest.Send(network.Enable, network.EnableParams{}))
	if who == "" {
		return tb
	}
	var name string
	for _, u := range demoUsers {
		if u.Key == who {
			name = u.Name
		}
	}
	signedIn := `location.pathname === '/' && document.readyState === 'complete' && !!document.querySelector('main')`
	for attempt := 1; ; attempt++ {
		tb.visit("/sign-in")
		tb.do(fmt.Sprintf(`setTimeout(() => [...document.querySelectorAll('button')].find(b => b.textContent.includes(%q)).click())`, "Continue as "+name))
		err := chromedptest.Poll(ctx, signedIn, 15*time.Second)
		if err == nil {
			return tb
		}
		where := evalT[string](tb, `location.href + ' | ' + document.title`)
		if attempt == 2 {
			t.Fatalf("sign in as %s: %v; the page is %s", who, err, where)
		}
		t.Logf("sign in as %s stalled on %s; trying again", who, where)
	}
}

func (tb *tab) visit(path string) {
	tb.t.Helper()
	tb.collect()
	chromedptest.MustDof(tb.t, tb.ctx, "visit "+path, chromedp.Navigate(tb.b.base+path), axetest.WaitReady())
}

func (tb *tab) do(js string) {
	tb.t.Helper()
	chromedptest.MustDo(tb.t, tb.ctx, chromedp.Evaluate[chromedp.Void](js))
}

func evalT[T any](tb *tab, js string) T {
	tb.t.Helper()
	var v T
	chromedptest.MustDo(tb.t, tb.ctx, chromedptest.EvalInto(js, &v))
	return v
}

func (tb *tab) until(js string) {
	tb.t.Helper()
	if err := chromedptest.Poll(tb.ctx, js, 15*time.Second); err != nil {
		tb.t.Fatalf("%s: waiting for %s: %v", tb.name, js, err)
	}
}

// liveReady waits for the live module to open its stream and finish the
// page's first sync, so a later write reaches this tab over the bus.
func (tb *tab) liveReady() {
	tb.t.Helper()
	tb.until(`!!window.__gofastr?.loadedModules?.['live-region'] && document.querySelectorAll('[data-cui-live]').length > 0`)
	tb.net.waitSyncs(tb.t, 1)
}

// field is the JS for the text of an issue's live field.
func field(id, col string) string {
	return fmt.Sprintf(`[...document.querySelectorAll('[data-cui-live-field=%q][data-cui-live-id=%q]')].map(e => e.textContent.trim()).join()`, "issues."+col, id)
}

// pick opens an issue's dropdown for col and clicks the option for value.
func pick(id, col, value string) string {
	return fmt.Sprintf(`(() => {
  const d = document.getElementById(%q);
  d.querySelector('summary, button').click();
  d.querySelector('button[data-cui-live-value=%q]').click();
})()`, col+"-"+id, value)
}

const noOverflow = `document.documentElement.scrollWidth <= window.innerWidth + 1`

// --- network log -----------------------------------------------------

type netLog struct {
	mu       sync.Mutex
	urls     map[network.RequestID]string
	status   map[network.RequestID]int64
	finished []network.RequestID
	sse      []string
	read     map[network.RequestID]string
	syncs    int
}

func listen(ctx context.Context) *netLog {
	nl := &netLog{urls: map[network.RequestID]string{}, read: map[network.RequestID]string{}, status: map[network.RequestID]int64{}}
	chromedp.Listen(ctx, func(ev any) {
		nl.mu.Lock()
		defer nl.mu.Unlock()
		switch e := ev.(type) {
		case *network.EventRequestWillBeSent:
			nl.urls[e.RequestID] = e.Request.URL
		case *network.EventResponseReceived:
			nl.status[e.RequestID] = e.Response.Status
		case *network.EventLoadingFinished:
			nl.finished = append(nl.finished, e.RequestID)
			if strings.HasSuffix(nl.urls[e.RequestID], "/__gofastr/live") {
				nl.syncs++
			}
		case *network.EventEventSourceMessageReceived:
			nl.sse = append(nl.sse, e.Data)
		}
	})
	return nl
}

func (nl *netLog) syncCount() int {
	nl.mu.Lock()
	defer nl.mu.Unlock()
	return nl.syncs
}

func (nl *netLog) waitSyncs(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for nl.syncCount() < n {
		if time.Now().After(deadline) {
			t.Fatalf("saw %d live syncs, want %d", nl.syncCount(), n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// statuses lists the statuses of requests whose URL holds part.
func (nl *netLog) statuses(part string) []int64 {
	nl.mu.Lock()
	defer nl.mu.Unlock()
	var out []int64
	for id, u := range nl.urls {
		if strings.Contains(u, part) {
			out = append(out, nl.status[id])
		}
	}
	return out
}

// collect reads the bodies of the app's responses that finished since the
// last call. DevTools drops a page's bodies when the tab navigates, so a
// tab that records bodies collects before every navigation.
func (tb *tab) collect() {
	tb.t.Helper()
	tb.net.mu.Lock()
	var ids []network.RequestID
	urls := map[network.RequestID]string{}
	for _, id := range tb.net.finished {
		if _, done := tb.net.read[id]; !done && strings.HasPrefix(tb.net.urls[id], tb.b.base) {
			ids = append(ids, id)
			urls[id] = tb.net.urls[id]
		}
	}
	tb.net.mu.Unlock()
	for _, id := range ids {
		var body string
		err := chromedp.Do(tb.ctx, chromedp.Func(func(c context.Context, _ *chromedp.Target) error {
			raw, err := chromedp.Call(c, network.GetResponseBody, network.GetResponseBodyParams{RequestID: id})
			if err != nil {
				return err
			}
			body = string(raw.Body)
			return nil
		}))
		tb.net.mu.Lock()
		if err == nil {
			tb.net.read[id] = urls[id] + "\n" + body
		} else {
			tb.net.read[id] = "" // a redirect has no body
		}
		tb.net.mu.Unlock()
	}
}

// bodies is every response body the tab collected, keyed by URL and
// request, plus the SSE frames under "sse".
func (tb *tab) bodies() map[string]string {
	tb.t.Helper()
	tb.collect()
	tb.net.mu.Lock()
	defer tb.net.mu.Unlock()
	out := map[string]string{"sse": strings.Join(tb.net.sse, "\n")}
	for id, b := range tb.net.read {
		if b != "" {
			u, body, _ := strings.Cut(b, "\n")
			out[u+"#"+string(id)] = body
		}
	}
	return out
}

// requireBodies fails unless a collected body came from each path, so a
// scan of the bodies is never a scan of nothing.
func requireBodies(t *testing.T, bodies map[string]string, base string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		found := false
		for u, body := range bodies {
			if strings.HasPrefix(u, base+p+"#") && len(body) > 0 {
				found = true
			}
		}
		if !found {
			t.Errorf("no response body collected for %s", p)
		}
	}
}

// --- tests -----------------------------------------------------------

func skipShort(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("browser test")
	}
}

// A priority change in one session shows in another person's open page
// without a reload.
func TestE2E_PriorityChangeReachesAnotherSession(t *testing.T) {
	skipShort(t)
	b := boot(t)
	api := b.projectByKey(t, "API")
	api4 := b.issueByKey(t, "API-4")
	ana, ben := b.open(t, "ana", desktop), b.open(t, "ben", desktop)
	ana.visit(boardPath(api))
	ben.visit(projectPath(api))
	ana.liveReady()
	ben.liveReady()
	ben.do(`window.__stay = 1`)
	if got := evalT[string](ben, field(api4.ID, "priority")); got != "Medium" {
		t.Fatalf("Ben sees API-4 at %q before, want Medium", got)
	}
	ana.do(pick(api4.ID, "priority", "urgent"))
	ana.until(field(api4.ID, "priority") + ` === 'Urgent'`)
	ben.until(field(api4.ID, "priority") + ` === 'Urgent'`)
	if !evalT[bool](ben, `window.__stay === 1`) {
		t.Fatal("Ben's page reloaded to show the change")
	}
	if got := str(b.row(t, "ben", "API-4")["priority"]); got != "urgent" {
		t.Fatalf("stored priority %q, want urgent", got)
	}
}

// A lead removing someone from a team empties that person's open list of
// the team's project, without a reload.
func TestE2E_RevocationEmptiesTheOpenList(t *testing.T) {
	skipShort(t)
	b := boot(t)
	onb := b.projectByKey(t, "ONB")
	cleo, ben := b.open(t, "cleo", desktop), b.open(t, "ben", desktop)
	cleo.visit(projectPath(onb))
	cleo.liveReady()
	cleo.do(`window.__stay = 1`)
	cleo.until(`document.querySelector('[data-test="issue-list"]')?.textContent.includes('Welcome checklist')`)

	ben.visit("/teams")
	ben.do(`setTimeout(() => document.querySelector('[data-test="team-Growth"] button[aria-label*="Cleo"]').click())`)
	ben.until(`location.pathname === '/teams' && document.readyState === 'complete' && !document.querySelector('[data-test="team-Growth"] button[aria-label*="Cleo"]')`)

	cleo.until(`document.body.textContent.includes('You no longer have access to this project')`)
	got := evalT[string](cleo, `[...document.querySelectorAll('[data-cui-live]')].map(e => e.textContent).join(' ')`)
	for _, it := range demoIssues {
		if it.Project == "ONB" && strings.Contains(got, it.Title) {
			t.Errorf("Cleo's open page still shows %q", it.Title)
		}
	}
	if !evalT[bool](cleo, `window.__stay === 1`) {
		t.Error("Cleo's page reloaded")
	}

	// The region stayed subscribed (lostAccess, not a gone region), so
	// restoring the membership fills the same open page again. Ben can no
	// longer see Cleo to add her back, so the restore is a system write.
	growth, _ := teamVersion(t, b.as("ben"), "Growth")
	if _, err := theApp.MustCrudHandler("team_memberships").CreateOne(context.Background(), map[string]any{
		"team_id": growth, "user_id": b.users["cleo"], "role": "member",
	}); err != nil {
		t.Fatal(err)
	}
	cleo.until(`(document.querySelector('[data-test="issue-list"]')?.textContent ?? '').includes('Welcome checklist')`)
	if !evalT[bool](cleo, `window.__stay === 1`) {
		t.Error("Cleo's page reloaded to regain the project")
	}
}

// Ana cannot read Onboarding. ONB-2 blocks API-3; no response her browser
// receives, before or after Ben closes ONB-2, names it.
func TestE2E_HiddenBlockerNeverReachesTheBrowser(t *testing.T) {
	skipShort(t)
	b := boot(t)
	api := b.projectByKey(t, "API")
	api3, onb2 := b.issueByKey(t, "API-3"), b.issueByKey(t, "ONB-2")
	ana, ben := b.open(t, "ana", desktop), b.open(t, "ben", desktop)

	ana.visit(projectPath(api) + "?view=all")
	ana.liveReady()
	ana.visit(issuePath(api, api3.ID))
	ana.liveReady()
	ana.visit(boardPath(api))
	ana.liveReady()
	ana.until(`[...document.querySelectorAll('[data-test="blocked"]')].some(e => e.textContent.includes('Blocked by 1 issue'))`)

	// Ben closes ONB-2; the change marks Ana's board, which resyncs.
	before := ana.net.syncCount()
	ben.visit(issuePath(b.projectByKey(t, "ONB"), onb2.ID))
	ben.liveReady()
	ben.do(pick(onb2.ID, "status", "done"))
	ben.until(field(onb2.ID, "status") + `.startsWith('Done')`)
	ana.net.waitSyncs(t, before+1)

	got := ana.bodies()
	requireBodies(t, got, b.base, projectPath(api)+"?view=all", issuePath(api, api3.ID), boardPath(api), "/__gofastr/live")
	for url, body := range got {
		for _, secret := range []string{onb2.ID, onb2.Title, "Onboarding"} {
			if strings.Contains(body, secret) {
				t.Errorf("Ana received %q in %s", secret, url)
			}
		}
	}
	// Ben sees ONB-5's blocker count without DS-1, which he cannot read.
	ds1 := b.issueByKey(t, "DS-1")
	ben.visit(projectPath(b.projectByKey(t, "ONB")) + "?view=all")
	ben.liveReady()
	gotBen := ben.bodies()
	requireBodies(t, gotBen, b.base, projectPath(b.projectByKey(t, "ONB"))+"?view=all", "/__gofastr/live")
	for url, body := range gotBen {
		for _, secret := range []string{ds1.ID, ds1.Title} {
			if strings.Contains(body, secret) {
				t.Errorf("Ben received %q in %s", secret, url)
			}
		}
	}
}

// A write the page never heard about makes the next click stale: the
// optimistic value shows, the server answers 409, and the field settles
// on the stored value.
func TestE2E_OptimisticWriteRollsBackOnConflict(t *testing.T) {
	skipShort(t)
	b := boot(t)
	api := b.projectByKey(t, "API")
	api3 := b.issueByKey(t, "API-3")
	ana := b.open(t, "ana", desktop)
	ana.visit(issuePath(api, api3.ID))
	ana.liveReady()
	if got := evalT[string](ana, field(api3.ID, "priority")); got != "High" {
		t.Fatalf("API-3 priority before = %q", got)
	}
	// Bypass every write path that reports to live: the page keeps the
	// old version.
	if _, err := b.app.DB.Exec(`UPDATE issues SET priority = 'low', version = version + 1, updated_at = $1 WHERE id = $2`,
		time.Now().Add(time.Minute).UTC(), api3.ID); err != nil {
		t.Fatal(err)
	}
	ana.do(`window.__seen = []; new MutationObserver(() => window.__seen.push(` + field(api3.ID, "priority") + `)).observe(document.body, {subtree: true, childList: true, characterData: true})`)
	ana.do(pick(api3.ID, "priority", "urgent"))
	ana.until(field(api3.ID, "priority") + ` === 'Low'`)
	if !evalT[bool](ana, `window.__seen.some(s => s.includes('Urgent'))`) {
		t.Error("the optimistic value never showed")
	}
	if got := ana.net.statuses("/__gofastr/live/m/issue-priority"); len(got) != 1 || got[0] != 409 {
		t.Errorf("mutation statuses = %v, want one 409", got)
	}
	if got := str(b.row(t, "ana", "API-3")["priority"]); got != "low" {
		t.Errorf("stored priority %q, want low", got)
	}
}

// The list, the board and the drawer work at desktop and phone widths
// without sideways scrolling.
func TestE2E_ListBoardDrawerSmoke(t *testing.T) {
	skipShort(t)
	b := boot(t)
	api := b.projectByKey(t, "API")
	api3 := b.issueByKey(t, "API-3")
	for name, size := range map[string][2]int{"desktop": desktop, "phone": phone} {
		t.Run(name, func(t *testing.T) {
			ana := b.open(t, "ana", size)
			ana.visit(projectPath(api))
			ana.until(`document.querySelectorAll('[data-test="issue-list"] a').length >= 5`)
			if !evalT[bool](ana, noOverflow) {
				t.Error("list scrolls sideways")
			}
			// A list row opens the issue in a drawer over the list.
			ana.do(fmt.Sprintf(`document.querySelector('[data-test="issue-list"] a[href$=%q]').click()`, api3.ID))
			ana.until(fmt.Sprintf(`location.pathname.endsWith(%q) && !!document.querySelector('[data-test="issue-detail"] [data-cui-live]')`, api3.ID))
			if !evalT[bool](ana, `!!document.querySelector('[data-test="issue-list"]')`) {
				t.Error("the drawer replaced the list instead of opening over it")
			}
			if !evalT[bool](ana, `document.querySelector('[data-test="issue-detail"]').textContent.includes('Ship the v2 auth handshake')`) {
				t.Error("drawer is missing the issue")
			}
			if !evalT[bool](ana, noOverflow) {
				t.Error("drawer scrolls sideways")
			}
			// The saved views filter on the server.
			ana.visit(projectPath(api) + "?view=blocked")
			if got := evalT[int](ana, `document.querySelectorAll('[data-test="issue-list"] [data-test="blocked"]').length`); got != 1 {
				t.Errorf("blocked view shows %d blocked rows, want 1", got)
			}
			ana.visit(boardPath(api))
			ana.until(`document.querySelectorAll('[data-hui-sortable-item]').length >= 7`)
			if got := evalT[int](ana, `document.querySelectorAll('[data-hui-sortable-list], [data-hui-sortable]').length`); got < 3 {
				t.Errorf("board shows %d columns, want 3", got)
			}
			if !evalT[bool](ana, noOverflow) {
				t.Error("board scrolls sideways")
			}
		})
	}
}

// Every screen passes axe in both schemes, with nothing allowlisted.
func TestE2E_Axe(t *testing.T) {
	skipShort(t)
	b := boot(t)
	api := b.projectByKey(t, "API")
	api3 := b.issueByKey(t, "API-3")
	scan := func(tb *tab, label string) {
		t.Helper()
		vs, err := axetest.ScanSchemes(tb.ctx, axetest.Schemes, nil, axetest.WithEnabledRules("target-size"))
		if err != nil {
			t.Errorf("axe %s: %v", label, err)
		}
		for _, v := range vs {
			t.Errorf("axe %s [%s, %s scheme] %s", label, v.ID, v.Scheme, v.Help)
			for _, n := range v.Nodes {
				t.Errorf("    %v %s", n.Target, n.FailureSummary)
			}
		}
	}
	anon := b.open(t, "", desktop)
	anon.visit("/sign-in")
	scan(anon, "/sign-in")
	ana := b.open(t, "ana", desktop)
	for _, p := range []string{"/", "/teams", projectPath(api), boardPath(api), issuePath(api, api3.ID)} {
		ana.visit(p)
		scan(ana, p)
	}
	ana.visit(projectPath(api))
	ana.do(fmt.Sprintf(`document.querySelector('[data-test="issue-list"] a[href$=%q]').click()`, api3.ID))
	ana.until(`!!document.querySelector('[data-test="issue-detail"] [data-cui-live]')`)
	ana.do(fmt.Sprintf(`document.getElementById(%q).querySelector('summary, button').click()`, "priority-"+api3.ID))
	scan(ana, "drawer with the priority dropdown open")
}

// TestE2E_Screenshots writes every screen at desktop and phone width in
// both schemes to $TEAMWORK_SHOTS.
func TestE2E_Screenshots(t *testing.T) {
	dir := os.Getenv("TEAMWORK_SHOTS")
	if dir == "" {
		t.Skip("set TEAMWORK_SHOTS to a directory")
	}
	b := boot(t)
	api := b.projectByKey(t, "API")
	api3 := b.issueByKey(t, "API-3")
	for name, size := range map[string][2]int{"desktop": desktop, "phone": phone} {
		anon := b.open(t, "", size)
		ana := b.open(t, "ana", size)
		screens := []struct {
			name string
			tb   *tab
			go_  func(*tab)
		}{
			{"sign-in", anon, func(tb *tab) { tb.visit("/sign-in") }},
			{"home", ana, func(tb *tab) { tb.visit("/") }},
			{"teams", ana, func(tb *tab) { tb.visit("/teams") }},
			{"list", ana, func(tb *tab) { tb.visit(projectPath(api)) }},
			{"board", ana, func(tb *tab) { tb.visit(boardPath(api)) }},
			{"drawer", ana, func(tb *tab) {
				tb.visit(projectPath(api))
				tb.do(fmt.Sprintf(`document.querySelector('[data-test="issue-list"] a[href$=%q]').click()`, api3.ID))
				tb.until(`!!document.querySelector('[data-test="issue-detail"] [data-cui-live]')`)
				time.Sleep(400 * time.Millisecond)
			}},
			{"detail", ana, func(tb *tab) { tb.visit(issuePath(api, api3.ID)) }},
		}
		for _, s := range screens {
			for _, scheme := range axetest.Schemes {
				s.go_(s.tb)
				var png []byte
				chromedptest.MustDo(t, s.tb.ctx, axetest.Prepare(scheme), chromedptest.Into(&png, chromedp.FullScreenshot(100)))
				path := filepath.Join(dir, fmt.Sprintf("%s-%s-%s.png", s.name, name, scheme))
				if err := os.WriteFile(path, png, 0o644); err != nil {
					t.Fatal(err)
				}
				t.Log(path)
			}
		}
	}
}
