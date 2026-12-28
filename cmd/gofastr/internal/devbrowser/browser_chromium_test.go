//go:build chromium

package devbrowser

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

const testPage = `<!doctype html><html lang="en"><head><title>Test page</title><meta name="viewport" content="width=device-width"><style>
body { margin: 0; background: #fff; color: #000 }
@media (prefers-color-scheme: dark) { body { background: #000; color: #fff } }
#wide { width: 2000px; height: 10px } #long { height: 9000px }
</style></head><body><main><h1>Hello</h1>
<label>Name <input id="name"></label>
<select id="size"><option value="s">Small</option><option value="l">Large</option></select>
<button aria-label="Add one" onclick="document.getElementById('out').textContent = 'Hi ' + document.getElementById('name').value + ' ' + document.getElementById('size').value">+</button>
<button onclick="confirm('Sure?') && console.error('confirmed')">Ask</button>
<button onclick="fetch('/missing')">Fetch</button>
<button hidden>Secret</button>
<a href="/next">Next</a>
<p id="out"></p></main>BODY</body></html>`

func serveTest(t *testing.T) (*Browser, string) {
	t.Helper()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/missing", "/__livereload":
			http.NotFound(w, r)
		case "/hang":
			<-r.Context().Done()
		case "/away":
			http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
		case "/who":
			w.Header().Set("Content-Type", "text/html")
			who := "nobody"
			if c, err := r.Cookie("sid"); err == nil {
				who = c.Value
			}
			io.WriteString(w, "<!doctype html><title>who</title><p>"+who+"</p>")
		default:
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, strings.Replace(testPage, "BODY", r.URL.Query().Get("body"), 1))
		}
	}))
	b := New()
	t.Cleanup(func() { b.Close(); app.Close() })
	return b, app.URL
}

func open(t *testing.T, b *Browser, v View) Report {
	t.Helper()
	r, err := b.Open(t.Context(), v)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestBrowserUsesAPageAsAPersonWould(t *testing.T) {
	b, url := serveTest(t)
	if _, err := b.Read(t.Context()); err != ErrNoPage {
		t.Errorf("Read before Open: %v", err)
	}
	r := open(t, b, View{URL: url + "/"})
	if r.Status != 200 || r.Title != "Test page" || r.Overflow != 0 || len(r.Console) != 0 || r.Note != "" {
		t.Errorf("report = %+v", r)
	}
	checkOutline(t, r)
	useThePage(t, b, r)
	refuseBadSteps(t, b)
	readThePage(t, b)
}

func checkOutline(t *testing.T, r Report) {
	t.Helper()
	for _, want := range []string{`heading "Hello"`, `button "Add one" [e`, `link "Next"`, " url=/next\n"} {
		if !strings.Contains(r.Outline, want) {
			t.Errorf("outline lacks %q:\n%s", want, r.Outline)
		}
	}
	if strings.Contains(r.Outline, "Secret") {
		t.Errorf("the outline shows a hidden button:\n%s", r.Outline)
	}
}

func useThePage(t *testing.T, b *Browser, r Report) {
	t.Helper()
	_, ref, _ := strings.Cut(r.Outline, `button "Add one" [`)
	ref, _, _ = strings.Cut(ref, "]")
	r, err := b.Act(t.Context(), []Step{
		{Do: "fill", Target: "#name", Value: "Ada"}, {Do: "select", Target: "#size", Value: "Large"}, {Do: "click", Target: ref}, {Do: "wait_text", Value: "Hi Ada l"},
	})
	if err != nil || !strings.Contains(r.Outline, "Hi Ada l") {
		t.Fatalf("%v\n%s", err, r.Outline)
	}
	if r, err = b.Act(t.Context(), []Step{{Do: "click", Target: "text=add one"}, {Do: "click", Target: "text=Ask"}, {Do: "click", Target: "text=Fetch"}}); err != nil {
		t.Fatal(err)
	}
	console := strings.Join(r.Console, "\n")
	if !strings.Contains(console, `"Sure?" was accepted`) || !strings.Contains(console, "confirmed") {
		t.Errorf("console = %s", console)
	}
	if len(r.FailedRequests) != 1 || !strings.HasSuffix(r.FailedRequests[0].URL, "/missing") || r.FailedRequests[0].Status != 404 {
		t.Errorf("failed requests = %+v", r.FailedRequests)
	}
	if again, err := b.Read(t.Context()); err != nil || len(again.Console) != 0 {
		t.Errorf("the console was reported twice: %v, %v", again.Console, err)
	}
}

func refuseBadSteps(t *testing.T, b *Browser) {
	t.Helper()
	for _, s := range []Step{{Do: "click", Target: "e999999"}, {Do: "select", Target: "#size", Value: "Huge"}, {Do: "press", Value: "Nokey"}, {Do: "fly", Target: "h1"}, {Do: "click"}} {
		if _, err := b.Act(t.Context(), []Step{s}); err == nil || !strings.HasPrefix(err.Error(), "step 1") {
			t.Errorf("%+v: %v", s, err)
		}
	}
}

func readThePage(t *testing.T, b *Browser) {
	t.Helper()
	if html, cut, err := b.HTML(t.Context(), "h1"); err != nil || cut || html != "<h1>Hello</h1>" {
		t.Errorf("html = %q %v %v", html, cut, err)
	}
	if v, err := b.Eval(t.Context(), "await Promise.resolve([1, 'a'])"); err != nil || len(v.([]any)) != 2 {
		t.Errorf("eval = %v, %v", v, err)
	}
	if _, err := b.Eval(t.Context(), "nope.foo"); err == nil || !strings.Contains(err.Error(), "nope is not defined") {
		t.Errorf("eval error = %v", err)
	}
	if v, err := b.Eval(t.Context(), fmt.Sprintf("'x'.repeat(%d)", valueBytes-2)); err != nil || len(v.(string)) != valueBytes-2 {
		t.Errorf("a value of the most bytes allowed: %v", err)
	}
	for _, js := range []string{fmt.Sprintf("'x'.repeat(%d)", valueBytes), "throw new Error('x'.repeat(1e6))"} {
		if v, err := b.Eval(t.Context(), js); err == nil || len(err.Error()) > keptLine+100 {
			t.Errorf("%s answered %T and %d bytes of error", js, v, len(fmt.Sprint(err)))
		}
	}
}

func shotSize(t *testing.T, b *Browser, target string, full bool) (width, height int) {
	t.Helper()
	data, err := b.Screenshot(t.Context(), target, full)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return img.Width, img.Height
}

func checkBackground(t *testing.T, b *Browser, want string) {
	t.Helper()
	if v, err := b.Eval(t.Context(), "getComputedStyle(document.body).backgroundColor"); err != nil || v != want {
		t.Errorf("background = %v, %v, want %s", v, err, want)
	}
}

func TestBrowserViewsAPageAsAsked(t *testing.T) {
	b, url := serveTest(t)
	open(t, b, View{URL: url + "/?body=<div+id=long></div>", Scheme: "dark"})
	checkBackground(t, b, "rgb(0, 0, 0)")
	if w, h := shotSize(t, b, "", false); w != defaultWidth || h != defaultHeight {
		t.Errorf("window = %dx%d", w, h)
	}
	if _, h := shotSize(t, b, "", true); h != shotHeight {
		t.Errorf("full page is %d high, want the cap", h)
	}
	if w, h := shotSize(t, b, "h1", false); w > defaultWidth || h > 200 {
		t.Errorf("element = %dx%d", w, h)
	}
	r := open(t, b, View{URL: url + "/?body=<div+id=wide></div>", Phone: true, Scheme: "light"})
	if r.Overflow == 0 {
		t.Error("a page wider than its window is not reported")
	}
	checkBackground(t, b, "rgb(255, 255, 255)")
	if found, err := b.Audit(t.Context()); err != nil || len(found) == 0 {
		t.Errorf("axe found nothing on a page with an unlabelled select: %v, %v", found, err)
	}
}

func TestBrowserSessionIsReplacedAndDropped(t *testing.T) {
	b, url := serveTest(t)
	for _, tc := range []struct {
		view View
		want string
	}{
		{View{}, "nobody"},
		{View{Cookie: &Cookie{Name: "sid", Value: "ada"}}, "ada"},
		{View{}, "ada"},
		{View{Cookie: &Cookie{Name: "sid", Value: "bob"}}, "bob"},
		{View{SignOut: true}, "nobody"},
	} {
		tc.view.URL = url + "/who"
		if r := open(t, b, tc.view); !strings.Contains(r.Outline, `"`+tc.want+`"`) {
			t.Errorf("want %s:\n%s", tc.want, r.Outline)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := b.Read(ctx); err == nil {
		t.Error("a cancelled call read the page")
	}
	if r := open(t, b, View{URL: url + "/who"}); !strings.Contains(r.Outline, "nobody") {
		t.Errorf("a cancelled call broke the tab:\n%s", r.Outline)
	}
}

func TestTheTabStaysOnTheApp(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<!doctype html><title>other</title><p>other site</p>")
	}))
	defer other.Close()
	b, url := serveTest(t)
	open(t, b, View{URL: url + "/"})
	for _, js := range []string{"location.href = " + quoteJS(other.URL), "location.href = " + quoteJS(url+"/away?to="+other.URL)} {
		if _, err := b.Eval(t.Context(), js); err != nil {
			t.Fatal(err)
		}
		r, err := b.Act(t.Context(), []Step{{Do: "press", Value: "Escape"}})
		if err != nil || !strings.HasPrefix(r.URL, url) || !strings.Contains(strings.Join(r.Console, "\n"), "is not this app") {
			t.Errorf("SECURITY: [browser-escape] after %s: %+v, %v", js, r, err)
		}
	}
	if _, err := b.Open(t.Context(), View{URL: url + "/away?to=" + other.URL}); err == nil || !strings.Contains(err.Error(), "is not this app") {
		t.Errorf("open a page that redirects away: %v", err)
	}
	local := strings.Replace(url, "127.0.0.1", "localhost", 1)
	open(t, b, View{URL: url + "/"})
	if _, err := b.Eval(t.Context(), "location.href = "+quoteJS(local+"/who")); err != nil {
		t.Fatal(err)
	}
	if r, err := b.Act(t.Context(), []Step{{Do: "wait_text", Value: "nobody"}}); err != nil || r.URL != local+"/who" {
		t.Errorf("the app by its other name: %+v, %v", r, err)
	}
	r := open(t, b, View{URL: url + "/?body=<iframe src=" + other.URL + "></iframe>"})
	if len(r.Console) != 0 || r.Note != "" {
		t.Errorf("a frame of another site: %+v", r)
	}
}

func tabCount(t *testing.T, b *Browser) (n int) {
	t.Helper()
	targets, err := chromedp.Targets(b.tab)
	if err != nil {
		t.Fatal(err)
	}
	for _, on := range targets {
		if on.Type == "page" {
			n++
		}
	}
	return n
}

func TestTheBrowserKeepsToOneTab(t *testing.T) {
	var visits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { visits.Add(1) }))
	defer other.Close()
	b, url := serveTest(t)
	away := quoteJS(other.URL + "/popup")
	link := "const a = Object.assign(document.createElement('a'), {href: " + away + ", textContent: 'Out'}); document.body.append(a); "
	for name, js := range map[string]string{
		"window.open":          "void window.open(" + away + ")",
		"window.open noopener": "void window.open(" + away + ", '_blank', 'noopener')",
		"window.open sized":    "void window.open(" + away + ", 'w', 'width=300,height=300')",
		"blank first":          "const w = window.open(''); if (w) w.location = " + away + "; else window.open(" + away + ")",
		"target":               link + "a.target = '_blank'; a.click()",
		"ctrl click":           link + "a.dispatchEvent(new MouseEvent('click', {ctrlKey: true, bubbles: true, cancelable: true}))",
		"form":                 "const f = Object.assign(document.createElement('form'), {action: " + away + ", target: '_blank'}); document.body.append(f); f.submit()",
		"the app's own page":   "void window.open('/popup')",
	} {
		open(t, b, View{URL: url + "/"})
		if _, err := b.Eval(t.Context(), "{ "+js+" }"); err != nil {
			t.Fatal(err)
		}
		begun := time.Now()
		if _, err := b.Screenshot(t.Context(), "", false); err != nil || time.Since(begun) > 20*time.Second {
			t.Errorf("%s: a screenshot took %v: %v", name, time.Since(begun), err)
		}
		r, err := b.Read(t.Context())
		console := strings.Join(r.Console, "\n")
		if err != nil || !strings.Contains(console, " in a new window") || strings.Count(console, "/popup in a new window") > 1 {
			t.Errorf("%s: %+v, %v", name, r, err)
		}
		if tabs := tabCount(t, b); tabs != 1 || visits.Load() != 0 {
			t.Errorf("SECURITY: [browser-escape] %s: %d tabs, %d visits to another site", name, tabs, visits.Load())
		}
	}
}

// readAfter opens the test page, runs js in it and reads what came of it.
func readAfter(t *testing.T, js string) Report {
	t.Helper()
	b, url := serveTest(t)
	open(t, b, View{URL: url + "/"})
	if _, err := b.Eval(t.Context(), js); err != nil {
		t.Fatal(err)
	}
	r, err := b.Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAPageThatNeverRestsIsReportedAsSuch(t *testing.T) {
	if r := readAfter(t, "void fetch('/hang')"); !strings.Contains(r.Note, "did not settle") {
		t.Errorf("report = %+v", r)
	}
}

// The tab learns of a restart when its stream drops, before it shows the new build.
func TestAReportWaitsForTheTabToCatchUp(t *testing.T) {
	r := readAfter(t, `void (() => {
		window.__gofastrLiveReload = { waiting: true };
		setTimeout(() => { document.querySelector('h1').textContent = 'New build'; window.__gofastrLiveReload.waiting = false; }, 1500);
	})()`)
	if !strings.Contains(r.Outline, "New build") || r.Note != "" {
		t.Errorf("report = %+v", r)
	}
	if r := readAfter(t, `void (window.__gofastrLiveReload = { waiting: true })`); !strings.Contains(r.Note, "still shows the last build") {
		t.Errorf("report of a tab that never catches up = %+v", r)
	}
}

func TestEveryToolWaitsForTheTabToCatchUp(t *testing.T) {
	b, url := serveTest(t)
	open(t, b, View{URL: url + "/"})
	for name, read := range map[string]func() (any, error){
		"eval": func() (any, error) { return b.Eval(t.Context(), `document.querySelector('h1').textContent`) },
		"html": func() (any, error) { html, _, err := b.HTML(t.Context(), "h1"); return html, err },
		"console": func() (any, error) {
			lines, _, err := b.Traffic(t.Context())
			return strings.Join(lines, "\n"), err
		},
		"act": func() (any, error) {
			_, err := b.Act(t.Context(), []Step{{Do: "click", Target: "h1"}})
			if err != nil {
				return nil, err
			}
			return b.Eval(t.Context(), `window.clicked`)
		},
	} {
		open(t, b, View{URL: url + "/"})
		if _, err := b.Eval(t.Context(), `void (() => {
			window.__gofastrLiveReload = { waiting: true };
			const h = document.querySelector('h1');
			h.onclick = () => { window.clicked = h.textContent; };
			setTimeout(() => { h.textContent = 'New build'; console.log('New build'); window.__gofastrLiveReload.waiting = false; }, 800);
		})()`); err != nil {
			t.Fatal(err)
		}
		if got, err := read(); err != nil || !strings.Contains(fmt.Sprint(got), "New build") {
			t.Errorf("%s = %v, %v", name, got, err)
		}
	}
}

// The page writes just before it answers what a tool asks last: for the console whether a new build is on its way, for a report its outline.
func TestTheConsoleIsReadToItsLastLine(t *testing.T) {
	b, url := serveTest(t)
	const write = `const write = () => { for (let i = 0; i < 500; i++) console.log('old', i); console.log('last'); };`
	run := func(js string) {
		t.Helper()
		if _, err := b.Eval(t.Context(), `void (() => { `+write+js+` })()`); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name string, lines []string, err error) {
		t.Helper()
		if err != nil || len(lines) == 0 || !strings.Contains(lines[len(lines)-1], "last") {
			t.Errorf("%s ends with %v, %v", name, lines[max(0, len(lines)-1):], err)
		}
	}
	open(t, b, View{URL: url + "/"})
	run(`Object.defineProperty(document, 'title', { get() {
		setTimeout(() => { write(); document.querySelector('h1').textContent = 'Changed'; });
		return 'Page';
	} });`)
	r, err := b.Read(t.Context())
	check("report", r.Console, err)
	if !strings.Contains(r.Outline, "Changed") {
		t.Errorf("outline = %s", r.Outline)
	}
	run(`window.__gofastrLiveReload = { get waiting() { write(); return false; } };`)
	lines, _, err := b.Traffic(t.Context())
	check("console", lines, err)

	run(`write();`)
	if r, err := b.Open(t.Context(), View{URL: url + "/"}); err != nil || strings.Contains(strings.Join(r.Console, "\n"), "old") {
		t.Errorf("the next page's report has %d lines of the page before, %v", len(r.Console), err)
	}
}

// Chrome does not say that a reload ended a request.
func TestARequestThatAReloadCutOffIsOver(t *testing.T) {
	b, url := serveTest(t)
	open(t, b, View{URL: url + "/"})
	for range 3 {
		if _, err := b.Eval(t.Context(), `void (fetch('/hang'), setTimeout(() => location.reload(), 50))`); err != nil {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond)
		if r, err := b.Read(t.Context()); err != nil || r.Note != "" {
			t.Errorf("report = %+v, %v", r, err)
		}
	}
}

func TestARestartIsNoErrorOfThePage(t *testing.T) {
	r := readAfter(t, `void await Promise.all(['/__livereload', '/missing'].map((path) => new Promise((ended) => { new EventSource(path).onerror = ended; })))`)
	if len(r.FailedRequests) != 1 || !strings.HasSuffix(r.FailedRequests[0].URL, "/missing") {
		t.Errorf("failed requests = %+v", r.FailedRequests)
	}
	if lines := strings.Join(r.Console, "\n"); strings.Contains(lines, "__livereload") || !strings.Contains(lines, "/missing") {
		t.Errorf("console = %s", lines)
	}
}

func TestACallerThatGaveUpLeavesNoBrowser(t *testing.T) {
	b := New()
	defer b.Close()
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(5*time.Millisecond, cancel)
	begun := time.Now()
	if err := b.start(ctx); err != context.Canceled || b.tab != nil {
		t.Errorf("start = %v, tab %v", err, b.tab)
	}
	if took := time.Since(begun); took > 10*time.Second {
		t.Errorf("a cancelled start took %v", took)
	}
	ctx, cancel = context.WithCancel(t.Context())
	if err := b.start(ctx); err != nil {
		t.Fatal(err)
	}
	if cancel(); b.tab.Err() != nil {
		t.Error("the call that started the browser took it along when it ended")
	}
}

func TestAuditPutsTheSchemeBackAfterAFailedScan(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	giveUp := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		cancel()
		time.Sleep(200 * time.Millisecond)
	}))
	defer giveUp.Close()
	b, url := serveTest(t)
	open(t, b, View{URL: url + "/"})
	// The scan waits in set until the call has been given up.
	if _, err := b.Eval(t.Context(), `void (window.__gofastr_colorScheme = {get: () => 'auto', set: s => {
		sessionStorage.scheme = s;
		if (s !== 'dark') return;
		const r = new XMLHttpRequest();
		r.open('GET', '`+giveUp.URL+`', false);
		try { r.send() } catch {}
	}})`); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Audit(ctx); err == nil {
		t.Error("the scan's error is lost")
	}
	if got, err := b.Eval(t.Context(), "sessionStorage.scheme"); err != nil || got != "auto" {
		t.Errorf("the scheme left behind is %v, %v", got, err)
	}
}

// TestSignedInUntilKilled is the command that TestAKilledCommandsProfileIsRemoved kills.
func TestSignedInUntilKilled(t *testing.T) {
	url := os.Getenv("DEVBROWSER_KILLED_URL")
	if url == "" {
		t.Skip("run by TestAKilledCommandsProfileIsRemoved")
	}
	b := New()
	open(t, b, View{URL: url + "/who", Cookie: &Cookie{Name: "sid", Value: "ann"}})
	fmt.Println("signed in")
	select {}
}

func TestAKilledCommandsProfileIsRemoved(t *testing.T) {
	root := tempRoot(t)
	_, url := serveTest(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestSignedInUntilKilled$", "-test.v")
	cmd.Env = append(os.Environ(), "DEVBROWSER_KILLED_URL="+url)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer cmd.Process.Kill()
	lines := bufio.NewScanner(out)
	for lines.Scan() && lines.Text() != "signed in" {
	}
	profiles := func() []string {
		found, err := filepath.Glob(filepath.Join(root, "*", "Default"))
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	if SweepProfiles(); len(profiles()) != 1 {
		t.Fatalf("the profile of a running command: %q, want one", profiles())
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	// Its browser ends a moment after it.
	for deadline := time.Now().Add(20 * time.Second); len(profiles()) > 0 && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		SweepProfiles()
	}
	if left, _ := filepath.Glob(filepath.Join(root, profilePrefix+"*")); len(left) > 0 {
		t.Errorf("the killed command left %q", left)
	}
}

func TestClosingRemovesTheProfile(t *testing.T) {
	root := tempRoot(t)
	b, url := serveTest(t)
	open(t, b, View{URL: url + "/"})
	if made, _ := filepath.Glob(filepath.Join(root, profilePrefix+"*")); len(made) != 1 {
		t.Fatalf("profiles while the browser runs: %q, want one", made)
	}
	b.Close()
	if left, _ := filepath.Glob(filepath.Join(root, profilePrefix+"*")); len(left) > 0 {
		t.Errorf("closing left %q", left)
	}
}
