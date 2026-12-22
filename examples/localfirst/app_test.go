package main

import (
	"context"
	"database/sql"
	"net"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/wasmhost"
	"github.com/DonaldMurillo/gofastr/internal/wasmhost/wasmtest"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/serviceworker"
	"github.com/chromedp/chromedp"
)

// line is the server's connection to the world, which a test can cut.
type line struct {
	net.Listener
	mu    sync.Mutex
	down  bool
	conns []net.Conn
}

func (l *line) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		l.mu.Lock()
		down := l.down
		if !down {
			l.conns = append(l.conns, c)
		}
		l.mu.Unlock()
		if !down {
			return c, nil
		}
		c.Close()
	}
}

func (l *line) cut(down bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = down
	if down {
		for _, c := range l.conns {
			c.Close()
		}
		l.conns = nil
	}
}

func serve(t *testing.T, files map[string][]byte) (base string, l *line) {
	t.Helper()
	dir, build := t.TempDir(), fstest.MapFS{}
	for name, data := range files {
		build[name] = &fstest.MapFile{Data: data}
	}
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(filepath.Join(dir, "tasks.db")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	app, err := newApp(config{DB: db, Browser: build, KeyDir: dir, Every: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l = &line{Listener: ln}
	ready, ended := make(chan struct{}), make(chan error, 1)
	app.OnReady(func(string) { close(ready) })
	go func() { ended <- app.Serve(l) }()
	select {
	case <-ready:
	case err := <-ended:
		t.Fatalf("serve: %v", err)
	}
	t.Cleanup(func() {
		l.cut(true)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = app.Shutdown(ctx)
		<-ended
	})
	return "http://" + ln.Addr().String(), l
}

type tab struct {
	t    *testing.T
	ctx  context.Context
	base string
}

func (b *tab) visit(path string) {
	b.t.Helper()
	chromedptest.MustDof(b.t, b.ctx, "visit "+path, chromedp.Navigate(b.base+path))
}

func (b *tab) until(expr string) {
	b.t.Helper()
	if err := chromedptest.Poll(b.ctx, expr, 45*time.Second); err != nil {
		var page string
		_ = chromedp.Do(b.ctx, chromedptest.EvalInto(`location.pathname + ': ' + document.body.innerText`, &page))
		b.t.Fatalf("waiting for %s: %v; the page is %s", expr, err, page)
	}
}

func (b *tab) shows(text string) {
	b.t.Helper()
	b.until(`document.readyState === 'complete' && !!window.__gofastr && document.body.innerText.includes(` + quote(text) + `)`)
}

func (b *tab) press(label string) {
	b.t.Helper()
	button := `[...document.querySelectorAll('button')].find(b => b.innerText.trim().startsWith(` + quote(label) + `))`
	b.until(`!!window.__gofastr && !!` + button)
	chromedptest.MustDof(b.t, b.ctx, "press "+label, chromedptest.EvalInto(`setTimeout(() => `+button+`.click())`, nil))
}

func quote(s string) string { return "'" + s + "'" }

// signIn waits until pages come from the browser's own copy, which alone
// draws the status line.
func (b *tab) signIn(name string) {
	b.t.Helper()
	b.visit("/sign-in")
	b.press("Continue as " + name)
	b.until(`location.pathname === '/' && !!navigator.serviceWorker.controller`)
	for start := time.Now(); ; {
		b.visit("/")
		var copied bool
		chromedptest.MustDo(b.t, b.ctx, chromedptest.EvalInto(`!!document.querySelector('[data-localfirst-status]')`, &copied))
		if copied {
			return
		}
		if time.Since(start) > time.Minute {
			b.t.Fatal("the browser never got its copy")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestGoesOnWithoutAConnection adds a task with the server out of reach, finds
// it after the browser stopped the copy, and sees it arrive in another browser
// of the same person once the server is back. Signing out leaves nothing.
//
//gofastr:test-reads internal/wasmhost/
//gofastr:test-reads framework/internal/jshost/
//gofastr:test-reads sqlite/internal/wasmdriver/
//gofastr:test-reads internal/jspromise/
func TestGoesOnWithoutAConnection(t *testing.T) {
	files, err := wasmhost.Browser(wasmtest.Build(t, "."), nil)
	if err != nil {
		t.Fatal(err)
	}
	base, l := serve(t, files)
	open := func() *tab {
		return &tab{t: t, base: base, ctx: chromedptest.Context(t, chromedptest.WindowSize(1100, 800), chromedptest.Timeout(240*time.Second))}
	}
	one, two := open(), open()
	one.signIn("Ana")
	one.shows("All changes saved")

	l.cut(true)
	one.visit("/tasks/create")
	one.until(`!!window.__gofastr && !!document.querySelector('[name=title]')`)
	chromedptest.MustDo(t, one.ctx, chromedptest.EvalInto(`document.querySelector('[name=title]').value = 'Water the plants'`, nil))
	one.press("Create Task")
	one.shows("Offline. Unsent changes: 1")
	chromedptest.MustDo(t, one.ctx,
		chromedptest.Send(serviceworker.Enable, cdp.Empty{}),
		chromedptest.Send(serviceworker.StopAllWorkers, cdp.Empty{}))
	// The open page's token outlives the worker that gave it, and nothing is saved without one.
	var saved []int
	chromedptest.MustDo(t, one.ctx, chromedptest.EvalInto(`(async () => {
		const save = async (headers) => (await fetch('/api/tasks', {method: 'POST', body: JSON.stringify({title: 'Feed the cat'}),
			headers: {'Content-Type': 'application/json', ...headers}})).status;
		return [await save({}), await save({'X-CSRF-Token': document.querySelector('meta[name=csrf-token]').content})];
	})()`, &saved, chromedp.EvalAwaitPromise))
	if !slices.Equal(saved, []int{403, 201}) {
		t.Errorf("saving without the page's token and with it: %v", saved)
	}
	one.visit("/")
	one.shows("Water the plants")
	one.shows("Feed the cat")
	one.visit("/sign-in")
	one.shows("You are offline")

	l.cut(false)
	two.signIn("Ana")
	one.visit("/")
	one.shows("All changes saved")
	two.shows("Water the plants") // the open page redraws itself after a sync

	// A form of the copy's page, sent to a path that only the server answers.
	chromedptest.MustDo(t, one.ctx, chromedptest.EvalInto(`setTimeout(() => {
		const form = document.createElement('form');
		form.method = 'post';
		form.action = '/auth/login';
		const sent = {email: 'ana@example.com', password: '`+demoPassword+`', next: '/lists', _csrf: document.querySelector('meta[name=csrf-token]').content}; // not-a-secret: the demo's
		for (const name in sent) form.append(Object.assign(document.createElement('input'), {name, value: sent[name]}));
		document.body.append(form);
		form.submit();
	})`, nil))
	one.until(`location.pathname === '/lists'`)
	one.shows("All changes saved")

	one.press("Sign out")
	one.shows("Continue as Ana")
	var left string
	chromedptest.MustDo(t, one.ctx, chromedptest.EvalInto(`(async () => [...await indexedDB.databases(), ...await navigator.serviceWorker.getRegistrations(), ...await caches.keys()].map(x => x.name || x.scope || x).join())()`,
		&left, chromedp.EvalAwaitPromise))
	if left != "" {
		t.Errorf("after signing out the browser still has %s", left)
	}
}
