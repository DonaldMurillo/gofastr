package chatgpt

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/ai"
)

var clientID = regexp.MustCompile("^[A-Za-z0-9_-]{1,200}$")

const dynamic = "dynamic_agent_client"
const path = "/auth/callback"

type grant struct{ code, client string }

func random() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func callback(host, state, saved string, out chan<- grant) http.Handler {
	var used atomic.Bool
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || r.Method != "GET" || r.Host != host || r.URL.IsAbs() || r.URL.EscapedPath() != path || len(q["state"]) != 1 || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 || !used.CompareAndSwap(false, true) {
			w.WriteHeader(400)
			return
		}
		g := grant{q.Get("code"), q.Get("client_id")}
		if !q.Has("client_id") {
			g.client = saved
		}
		if q.Has("error") || len(q["code"]) != 1 || len(q["client_id"]) > 1 || !clientID.MatchString(g.client) || g.client == dynamic || saved != "" && saved != g.client {
			g = grant{}
		}
		io.WriteString(w, "Return to the application to check the connection. You may close this tab.")
		out <- g
	})
}

func (s *Session) authorize(ctx context.Context, d discovery) (url.Values, error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, ai.ErrUnavailable
	}
	host := l.Addr().String()
	redirect := "http://" + host + path
	verifier, state, nonce := random(), random(), random()
	challenge := sha256.Sum256([]byte(verifier))
	q := url.Values{"response_type": {"code"}, "scope": {"openid profile email offline_access resource.invoke chatgpt.tokens.use.direct"}, "resource": {resource}, "redirect_uri": {redirect}, "code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "state": {state}, "nonce": {nonce}}
	if s.record.Client == "" {
		q.Set("client_id", dynamic)
		q.Set("agent_name_hint", s.name)
	} else {
		q.Set("client_id", s.record.Client)
	}
	out := make(chan grant, 1)
	server := http.Server{Handler: callback(host, state, s.record.Client, out), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 16384, ErrorLog: log.New(io.Discard, "", 0)}
	defer server.Close()
	ended := make(chan struct{})
	go func() { defer close(ended); _ = server.Serve(l) }()
	if s.host.OpenBrowser(ctx, d.Authorization+"?"+q.Encode()) != nil {
		return nil, ai.ErrUnavailable
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-ended:
		return nil, ai.ErrUnavailable
	case g := <-out:
		if g.code == "" {
			return nil, ai.ErrUnauthorized
		}
		return url.Values{"client_id": {g.client}, "code": {g.code}, "redirect_uri": {redirect}, "grant_type": {"authorization_code"}, "resource": {resource}, "code_verifier": {verifier}, "nonce": {nonce}}, nil
	}
}
