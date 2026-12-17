package chatgpt

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/ai"
)

type fixture struct {
	tokenError, modelStatus int
	raw                     []byte
	t                       *testing.T
	key                     *rsa.PrivateKey
	query                   url.Values
	refresh, revoke         int
	omitRefreshID           bool
}

func (f *fixture) HostID() string        { return "test-installation" }
func (f *fixture) Read() ([]byte, error) { return f.raw, nil }
func (f *fixture) Write(b []byte) error  { f.raw = bytes.Clone(b); return nil }
func (f *fixture) OpenBrowser(ctx context.Context, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host != "auth.openai.com" {
		f.t.Fatal("issuer")
	}
	f.query = u.Query()
	if f.query.Get("client_id") != dynamic && f.query.Get("client_id") != "assigned" || f.query.Get("code_challenge_method") != "S256" || f.query.Get("resource") != resource {
		f.t.Fatal("registration")
	}
	cb := f.query.Get("redirect_uri")
	if !strings.HasPrefix(cb, "http://127.0.0.1:") {
		f.t.Fatal("callback host")
	}
	for _, state := range []string{"unrelated", f.query.Get("state")} {
		req, err := http.NewRequestWithContext(ctx, "GET", cb+"?code=synthetic&client_id=assigned&state="+state, nil)
		if err != nil {
			return err
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		res.Body.Close()
		if (res.StatusCode == 200) != (state != "unrelated") {
			f.t.Fatal("callback status", res.StatusCode)
		}
	}
	return nil
}
func enc(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
func (f *fixture) sign(overrides map[string]any) string {
	now := time.Now().Unix()
	claims := map[string]any{"iss": issuer, "sub": "alice", "aud": "assigned", "iat": now, "exp": now + 3600, "nonce": f.query.Get("nonce"), "email": "demo@example.org"}
	for k, v := range overrides {
		claims[k] = v
	}
	raw, _ := json.Marshal(claims)
	msg := enc([]byte(`{"alg":"RS256","kid":"one"}`)) + "." + enc(raw)
	sum := sha256.Sum256([]byte(msg))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
	if err != nil {
		f.t.Fatal(err)
	}
	return msg + "." + enc(sig)
}

func (f *fixture) checkCodeExchange(form url.Values) {
	h := sha256.Sum256([]byte(form.Get("code_verifier")))
	if enc(h[:]) != f.query.Get("code_challenge") || form.Get("client_id") != "assigned" || form.Get("redirect_uri") != f.query.Get("redirect_uri") {
		f.t.Fatal("incorrect code exchange")
	}
}

func (f *fixture) RoundTrip(r *http.Request) (*http.Response, error) {
	var body string
	switch r.URL.String() {
	case issuer + "/.well-known/openid-configuration":
		body = `{"issuer":"https://auth.openai.com","authorization_endpoint":"https://auth.openai.com/authorize","token_endpoint":"https://auth.openai.com/token","jwks_uri":"https://auth.openai.com/keys","revocation_endpoint":"https://auth.openai.com/revoke"}`
	case issuer + "/keys":
		body = fmt.Sprintf(`{"keys":[{"kid":"one","kty":"RSA","n":"%s","e":"AQAB"}]}`, enc(f.key.N.Bytes()))
	case issuer + "/token":
		if f.tokenError != 0 {
			return &http.Response{StatusCode: f.tokenError, Body: http.NoBody}, nil
		}
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		if r.PostForm.Get("grant_type") == "authorization_code" {
			f.checkCodeExchange(r.PostForm)
		} else {
			f.refresh++
			if f.omitRefreshID {
				body = `{"token_type":"Bearer","access_token":"rotated-access","refresh_token":"rotated-refresh","expires_in":3600}`
				break
			}
		}
		body = fmt.Sprintf(`{"token_type":"Bearer","access_token":"synthetic-access","refresh_token":"synthetic-refresh","scope":"resource.invoke chatgpt.tokens.use.direct","expires_in":3600,"id_token":"%s"}`, f.sign(nil))
	case resource + "/models":
		if f.modelStatus != 0 {
			return &http.Response{StatusCode: f.modelStatus, Body: http.NoBody}, nil
		}
		body = `{"models":[{"slug":"demo","visibility":"list"}]}`
	case resource + "/responses":
		body = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"
	case issuer + "/revoke":
		f.revoke++
	default:
		return nil, ai.ErrUnavailable
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func mockSession(t *testing.T) (*Session, *fixture) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{key: k, t: t}
	s, err := New("Test", f)
	if err != nil {
		t.Fatal(err)
	}
	s.api.Transport = f
	return s, f
}
func TestLifecycle(t *testing.T) {
	s, f := mockSession(t)
	ctx := t.Context()
	if err := s.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	status, err := s.Status(ctx)
	if err != nil || !status.Connected || strings.Contains(fmt.Sprintf("%+v %#v", status, s), "synthetic") {
		t.Fatal("unsafe status")
	}
	restored, err := New("Test", f)
	if err != nil || restored.record.HostID != s.record.HostID {
		t.Fatal("restore")
	}
	s.record.Expires = 0
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := s.Models(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if f.refresh != 1 {
		t.Fatal("rotation", f.refresh)
	}
	got, err := ai.Registry{"plan": s}.Run(ctx, "plan", ai.Request{Model: "demo", Input: "query"}, nil)
	if err != nil || got != "hello" {
		t.Fatal(err)
	}
	if err = s.Disconnect(ctx); err != nil || f.revoke != 1 || bytes.Contains(f.raw, []byte("synthetic")) {
		t.Fatal("disconnect", err)
	}
	if _, err = s.Models(ctx); err != ai.ErrUnauthorized {
		t.Fatal(err)
	}
}
func TestIdentity(t *testing.T) {
	s, f := mockSession(t)
	f.query = url.Values{"nonce": {"expected"}}
	for _, bad := range []map[string]any{{"iss": "other"}, {"aud": "wrong"}, {"nonce": "wrong"}, {"exp": 1}, {"azp": "other"}, {"sub": ""}} {
		if _, err := s.verify(t.Context(), issuer+"/keys", f.sign(bad), "assigned", "expected"); err == nil {
			t.Fatal(bad)
		}
	}
	tok := f.sign(nil)
	if _, err := s.verify(t.Context(), issuer+"/keys", tok[:len(tok)-3]+"AAA", "assigned", "expected"); err == nil {
		t.Fatal("signature")
	}
	for _, bad := range []string{"http://auth.openai.com/a", "https://auth.openai.com@other.org/a", "https://auth.openai.com.evil.org/a", "https://127.0.0.1/callback"} {
		if validEndpoint(bad) {
			t.Fatal(bad)
		}
	}
}
func TestCallback(t *testing.T) {
	ch := make(chan grant, 2)
	serve := callback("127.0.0.1:7777", "right", "bound", ch)
	for _, tc := range []struct {
		target string
		status int
	}{
		{"http://other.org/auth/callback?state=right", 400},
		{"http://127.0.0.1:7777/other?state=right", 400},
		{"http://127.0.0.1:7777/auth/callback?state=right&state=right", 400},
		{"http://127.0.0.1:7777/auth/callback?state=right&code=c&client_id=other", 200},
		{"http://127.0.0.1:7777/auth/callback?state=right&code=c", 400},
	} {
		r := httptest.NewRequest("GET", tc.target, nil)
		r.URL.Scheme = ""
		r.URL.Host = ""
		w := httptest.NewRecorder()
		serve.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatal(tc.target, w.Code)
		}
	}
	if len(ch) != 1 || (<-ch).code != "" {
		t.Fatal("client mismatch accepted")
	}
}

func TestGrantedScope(t *testing.T) {
	for _, v := range []string{"openid", "resource.invoke", "chatgpt.tokens.use.direct", "chatgpt.tokens.use.direct.extra resource.invoke"} {
		tok := tokens{Access: "fake", Refresh: "fake", Kind: "Bearer", Life: 3600, Scope: v}
		if tok.validate(true) == nil {
			t.Fatal(v)
		}
	}
}

func TestRotationContract(t *testing.T) {
	for _, bad := range []string{`{"id_token":null}`, `{"scope":null}`, `{"id_token":""}`, `{"scope":""}`, `{"earliest_refresh_at":"invalid"}`} {
		var tok tokens
		if json.Unmarshal([]byte(bad), &tok) == nil {
			t.Fatal(bad)
		}
	}
	for _, valid := range []string{`{"earliest_refresh_at":"2026-01-01T00:00:00Z"}`, `{"earliest_refresh_at":1767225600}`} {
		var tok tokens
		if json.Unmarshal([]byte(valid), &tok) != nil || tok.Earliest != 1767225600 {
			t.Fatal(valid)
		}
	}
}

func TestRegistrationAndDenial(t *testing.T) {
	s, f := mockSession(t)
	ctx := t.Context()
	f.tokenError = 400
	if s.Connect(ctx) == nil {
		t.Fatal("failed exchange accepted")
	}
	s, err := New("Test", f)
	if err != nil {
		t.Fatal(err)
	}
	s.api.Transport = f
	f.tokenError = 0
	if s.Connect(ctx) != nil || f.query.Get("client_id") != "assigned" {
		t.Fatal("lost registration")
	}
	s.record.Expires = time.Now().Unix() + 20
	s.record.RefreshAfter = time.Now().Unix() + 10
	if _, err = s.Models(ctx); err != nil || f.refresh != 0 {
		t.Fatal("premature refresh")
	}
	if err = s.Stream(ctx, ai.Request{Model: "demo", Input: "hi"}, func(string) error { return ai.ErrUnauthorized }); err != ai.ErrUnauthorized {
		t.Fatal(err)
	}
	f.modelStatus = 403
	if _, err = s.Models(ctx); err != ai.ErrUnsupported {
		t.Fatal("model denial cleared authorization")
	}
	f.modelStatus = 401
	if _, err = s.Models(ctx); err != ai.ErrUnauthorized {
		t.Fatal("credential denial")
	}
	status, err := s.Status(ctx)
	if status.Connected || err != nil {
		t.Fatal("expired access still connected")
	}
	if err = s.Disconnect(ctx); err != nil || f.revoke != 1 {
		t.Fatal("lost revocation grant")
	}
}

func TestRotationWithoutIdentity(t *testing.T) {
	s, f := mockSession(t)
	ctx := t.Context()
	if err := s.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	s.record.Expires = 0
	f.omitRefreshID = true
	if _, err := s.Models(ctx); err != nil {
		t.Fatal(err)
	}
	restored, err := New("Test", f)
	if err != nil {
		t.Fatal(err)
	}
	status, err := restored.Status(ctx)
	if err != nil || !status.Connected || f.refresh != 1 || status.Email != "demo@example.org" {
		t.Fatal("refresh lost verified account identity")
	}
	if err := s.Disconnect(ctx); err != nil || bytes.Contains(f.raw, []byte(status.Email)) {
		t.Fatal("disconnect retained identity")
	}
}

func TestStreamRefusesInvalidRequestBeforeRefresh(t *testing.T) {
	s, f := mockSession(t)
	if err := s.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.record.Expires = 0
	calls := 0
	s.api.Transport = countingTransport{f, &calls}
	if err := s.Stream(t.Context(), ai.Request{Model: "demo", Input: "\xff"}, func(string) error { return nil }); err != ai.ErrInvalid || calls != 0 {
		t.Fatalf("%v after %d requests", err, calls)
	}
}

type countingTransport struct {
	next  http.RoundTripper
	calls *int
}

func (c countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	*c.calls++
	return c.next.RoundTrip(r)
}
