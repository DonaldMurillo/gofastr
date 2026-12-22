//go:build js

package jshost

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall/js"

	"github.com/DonaldMurillo/gofastr/internal/jspromise"
)

// Hosted reports a JavaScript host that has requests to give. A test binary
// runs under none.
func Hosted() bool {
	h := js.Global().Get("gofastrHost")
	return h.Type() == js.TypeObject && h.Get("serve").Type() == js.TypeFunction
}

// Listen returns the listener that accepts the host's requests, or nil when
// there is none.
func Listen() (net.Listener, error) {
	if !Hosted() {
		return nil, nil
	}
	h := js.Global().Get("gofastrHost")
	l := &listener{addr: hostAddr(h.Get("address").String()), conns: make(chan net.Conn), closed: make(chan struct{})}
	transport := &http.Transport{DialContext: l.dial, DisableKeepAlives: true, DisableCompression: true}
	serve := js.FuncOf(func(_ js.Value, args []js.Value) any {
		request, resolve, reject := args[0], args[1], args[2]
		go func() {
			response, err := handle(transport, request)
			if err != nil {
				reject.Invoke(js.Global().Get("Error").New(err.Error()))
				return
			}
			resolve.Invoke(response)
		}()
		return nil
	})
	l.release = serve.Release
	if !h.Call("serve", serve).Bool() {
		serve.Release()
		return nil, errors.New("this WebAssembly host already serves an app: call Start once")
	}
	return l, nil
}

type listener struct {
	addr    hostAddr
	conns   chan net.Conn
	closed  chan struct{}
	once    sync.Once
	release func()
}

func (l *listener) Addr() net.Addr { return l.addr }

func (l *listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *listener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

// client is what the host knows about the connection a request came in on.
type client struct {
	addr string
	tls  bool
	host string
}

type clientKey struct{}

func (l *listener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	from, _ := ctx.Value(clientKey{}).(client)
	server, dialed := net.Pipe()
	var accepted net.Conn = conn{Conn: server, remote: hostAddr(from.addr)}
	if from.tls {
		accepted = tlsConn{Conn: accepted, host: from.host}
	}
	select {
	case l.conns <- accepted:
		return dialed, nil
	case <-l.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type hostAddr string

func (hostAddr) Network() string  { return "memory" }
func (a hostAddr) String() string { return string(a) }

type conn struct {
	net.Conn
	remote hostAddr
}

func (c conn) RemoteAddr() net.Addr { return c.remote }

// tlsConn reports the TLS its host ended, which net/http copies to Request.TLS.
type tlsConn struct {
	net.Conn
	host string
}

func (c tlsConn) ConnectionState() tls.ConnectionState {
	return tls.ConnectionState{Version: tls.VersionTLS13, HandshakeComplete: true, ServerName: c.host}
}

// hopHeaders belong to the connection the host ended, not to this one.
var hopHeaders = map[string]bool{
	"Connection": true, "Content-Length": true, "Expect": true, "Host": true, "Keep-Alive": true,
	"Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true,
}

func handle(transport http.RoundTripper, in js.Value) (js.Value, error) {
	target, err := url.Parse(in.Get("url").String())
	if err != nil {
		return js.Undefined(), err
	}
	from := client{addr: remoteAddr(in.Get("remoteAddr")), tls: target.Scheme == "https", host: target.Hostname()}
	target.Scheme = "http"
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), clientKey{}, from))
	stop := cancelOnAbort(in.Get("signal"), cancel)
	req, err := newRequest(ctx, in, target)
	if err != nil {
		stop()
		return js.Undefined(), err
	}
	res, err := transport.RoundTrip(req)
	if err != nil {
		stop()
		return js.Undefined(), err
	}
	return response(res, stop), nil
}

func remoteAddr(v js.Value) string {
	if v.Type() != js.TypeString || net.ParseIP(v.String()) == nil {
		return "127.0.0.1:0"
	}
	return net.JoinHostPort(v.String(), "0")
}

// cancelOnAbort cancels ctx when the host's AbortSignal fires. The function it
// returns ends both.
func cancelOnAbort(signal js.Value, cancel context.CancelFunc) func() {
	if signal.Type() != js.TypeObject {
		return cancel
	}
	aborted := js.FuncOf(func(js.Value, []js.Value) any { cancel(); return nil })
	signal.Call("addEventListener", "abort", aborted)
	if signal.Get("aborted").Bool() {
		cancel()
	}
	return func() {
		cancel()
		signal.Call("removeEventListener", "abort", aborted)
		aborted.Release()
	}
}

func newRequest(ctx context.Context, in js.Value, target *url.URL) (*http.Request, error) {
	length, body := int64(0), io.Reader(http.NoBody)
	switch v := in.Get("body"); {
	case v.Type() != js.TypeObject:
	case v.InstanceOf(js.Global().Get("Uint8Array")):
		b := make([]byte, v.Get("length").Int())
		js.CopyBytesToGo(b, v)
		length, body = int64(len(b)), bytes.NewReader(b)
	default:
		length, body = -1, &streamReader{reader: v.Call("getReader")}
	}
	req, err := http.NewRequestWithContext(ctx, in.Get("method").String(), target.String(), body)
	if err != nil {
		return nil, err
	}
	headers := in.Get("headers")
	for i := range headers.Length() {
		name, value := http.CanonicalHeaderKey(headers.Index(i).Index(0).String()), headers.Index(i).Index(1).String()
		if name == "Content-Length" && length < 0 {
			if n, err := strconv.ParseInt(value, 10, 64); err == nil {
				length = n
			}
		}
		if !hopHeaders[name] {
			req.Header.Add(name, value)
		}
	}
	req.ContentLength = length
	if _, ok := req.Header["User-Agent"]; !ok {
		req.Header.Set("User-Agent", "")
	}
	return req, nil
}

// streamReader reads a ReadableStream.
type streamReader struct {
	reader js.Value
	chunk  []byte
	err    error
}

func (s *streamReader) Read(p []byte) (int, error) {
	for len(s.chunk) == 0 {
		if s.err != nil {
			return 0, s.err
		}
		next, err := jspromise.Await(s.reader.Call("read"))
		switch {
		case err != nil:
			s.err = err
		case next.Get("done").Bool():
			s.err = io.EOF
		default:
			value := next.Get("value")
			s.chunk = make([]byte, value.Get("length").Int())
			js.CopyBytesToGo(s.chunk, value)
		}
	}
	n := copy(p, s.chunk)
	s.chunk = s.chunk[n:]
	return n, nil
}

func (s *streamReader) Close() error {
	if s.err == nil {
		s.err = io.ErrClosedPipe
		s.reader.Call("cancel").Call("catch", js.Global().Get("Function").Get("prototype"))
	}
	return nil
}

// response hands res to the host as {status, headers, read, close}. read passes
// its first argument the next chunk, or null after the last.
func response(res *http.Response, stop func()) js.Value {
	headers := js.Global().Get("Array").New()
	for name, values := range res.Header {
		if hopHeaders[name] && name != "Content-Length" {
			continue
		}
		for _, value := range values {
			headers.Call("push", js.ValueOf([]any{strings.ToLower(name), value}))
		}
	}
	out := js.Global().Get("Object").New()
	out.Set("status", res.StatusCode)
	out.Set("headers", headers)

	var once sync.Once
	var read, end js.Func
	finish := func() {
		once.Do(func() {
			_ = res.Body.Close()
			stop()
			read.Release()
			end.Release()
		})
	}
	buffer := make([]byte, 32<<10)
	read = js.FuncOf(func(_ js.Value, args []js.Value) any {
		resolve, reject := args[0], args[1]
		go func() {
			n, err := res.Body.Read(buffer)
			switch {
			case n > 0:
				chunk := js.Global().Get("Uint8Array").New(n)
				js.CopyBytesToJS(chunk, buffer[:n])
				resolve.Invoke(chunk)
			case err == nil || errors.Is(err, io.EOF):
				finish()
				resolve.Invoke(js.Null())
			default:
				finish()
				reject.Invoke(js.Global().Get("Error").New(err.Error()))
			}
		}()
		return nil
	})
	end = js.FuncOf(func(js.Value, []js.Value) any {
		go finish()
		return nil
	})
	out.Set("read", read)
	out.Set("close", end)
	return out
}
