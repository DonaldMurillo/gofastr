//go:build js

// Command worker is the notes app served from a service worker: App.Serve on an
// in-memory listener, fed by the browser's fetch event.
package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"syscall/js"
	"time"

	"localfirst/idbvfs"
	"localfirst/notes"
	"localfirst/sync"

	_ "github.com/ncruces/go-sqlite3/driver"
)

// pipe is an in-memory listener: App.Serve sees an ordinary connection, so
// every layer a socket request meets, this one meets too.
type pipe chan net.Conn

func (p pipe) Accept() (net.Conn, error) { return <-p, nil }
func (p pipe) Close() error              { return nil }
func (p pipe) Addr() net.Addr            { return pipeAddr{} }

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "localhost" }

type fetchHost struct {
	jar http.CookieJar // browsers drop Set-Cookie from a worker's response
	tr  *http.Transport
}

func (h *fetchHost) serve(ctx context.Context, req js.Value) (js.Value, error) {
	u, err := url.Parse(req.Get("url").String())
	if err != nil {
		return js.Undefined(), err
	}
	buf, err := wait(req.Call("arrayBuffer"))
	if err != nil {
		return js.Undefined(), err
	}
	arr := js.Global().Get("Uint8Array").New(buf)
	body := make([]byte, arr.Length())
	js.CopyBytesToGo(body, arr)
	r, err := http.NewRequestWithContext(ctx, req.Get("method").String(), "http://"+u.Host+u.RequestURI(), bytes.NewReader(body))
	if err != nil {
		return js.Undefined(), err
	}
	it := js.Global().Get("Array").Call("from", req.Get("headers").Call("entries"))
	for i := range it.Length() {
		r.Header.Set(it.Index(i).Index(0).String(), it.Index(i).Index(1).String())
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		r.Header.Set("Origin", u.Scheme+"://"+u.Host)
	}
	for _, c := range h.jar.Cookies(u) {
		r.AddCookie(c)
	}
	r.Header.Set("Accept-Encoding", "identity")
	start := time.Now()
	res, err := h.tr.RoundTrip(r)
	if err != nil {
		return js.Undefined(), err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return js.Undefined(), err
	}
	h.jar.SetCookies(u, res.Cookies())
	hdr := js.Global().Get("Headers").New()
	for k, vs := range res.Header {
		for _, v := range vs {
			hdr.Call("append", k, v)
		}
	}
	hdr.Call("set", "Server-Timing", fmt.Sprintf("worker;dur=%.1f", float64(time.Since(start).Microseconds())/1000))
	init := js.Global().Get("Object").New()
	init.Set("status", res.StatusCode)
	init.Set("headers", hdr)
	out := js.Null()
	switch res.StatusCode {
	case 101, 204, 205, 304:
	default:
		out = js.Global().Get("Uint8Array").New(len(data))
		js.CopyBytesToJS(out, data)
	}
	return js.Global().Get("Response").New(out, init), nil
}

func promise(fn func() (js.Value, error)) js.Value {
	var ex js.Func
	ex = js.FuncOf(func(_ js.Value, a []js.Value) any {
		ok, bad := a[0], a[1]
		go func() {
			defer ex.Release()
			v, err := fn()
			if err != nil {
				bad.Invoke(js.Global().Get("Error").New(err.Error()))
				return
			}
			ok.Invoke(v)
		}()
		return nil
	})
	return js.Global().Get("Promise").New(ex)
}

func wait(p js.Value) (js.Value, error) {
	type res struct {
		v   js.Value
		err error
	}
	ch := make(chan res, 1)
	ok := js.FuncOf(func(_ js.Value, a []js.Value) any { ch <- res{v: a[0]}; return nil })
	bad := js.FuncOf(func(_ js.Value, a []js.Value) any {
		ch <- res{err: fmt.Errorf("%s", a[0].Call("toString").String())}
		return nil
	})
	defer ok.Release()
	defer bad.Release()
	p.Call("then", ok, bad)
	r := <-ch
	return r.v, r.err
}

func main() {
	t := time.Now()
	step := func(s string) { println("worker:", s, time.Since(t).Milliseconds(), "ms"); t = time.Now() }
	n, err := idbvfs.Open("gofastr.local.notes")
	if err != nil {
		println("open:", err.Error())
		os.Exit(1)
	}
	step(fmt.Sprintf("loaded %d pages", n))
	db, err := sql.Open("sqlite3", "file:/app.db?vfs=idb&_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(memory)&_pragma=synchronous(full)")
	if err != nil {
		println("sql:", err.Error())
		os.Exit(1)
	}
	app := notes.Build(db, "browser-secret-0123456789abcdef01234", "your browser")
	rep := sync.Follow(app, db, "notes", []string{"title", "body"}, js.Global().Get("location").Get("origin").String())
	step("built app")
	jar, _ := cookiejar.New(nil)
	ln := make(pipe)
	h := &fetchHost{jar: jar, tr: &http.Transport{MaxIdleConnsPerHost: 8, DialContext: func(context.Context, string, string) (net.Conn, error) {
		c, s := net.Pipe()
		ln <- s
		return c, nil
	}}}
	go func() {
		<-app.ServicesReady()
		step("booted (migrations)")
		js.Global().Set("__localSync", js.FuncOf(func(js.Value, []js.Value) any {
			return promise(func() (js.Value, error) {
				sent, got, bad, err := rep.Sync(context.Background())
				if err != nil {
					return js.ValueOf("offline: " + err.Error()), nil
				}
				return js.ValueOf(fmt.Sprintf("sent %d, received %d, rejected %v", sent, got, bad)), nil
			})
		}))
		js.Global().Call("__localReady", js.FuncOf(func(_ js.Value, args []js.Value) any {
			req := args[0]
			return promise(func() (js.Value, error) { return h.serve(context.Background(), req) })
		}))
	}()
	if err := app.Serve(ln); err != nil {
		println("serve:", err.Error())
	}
}
