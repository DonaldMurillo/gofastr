package semantic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework"
)

type errIndex struct {
	addErr    error
	queryErr  error
	removeErr error
}

func (e errIndex) Add(ctx context.Context, docs ...Document) error    { return e.addErr }
func (e errIndex) Remove(ctx context.Context, docIDs ...string) error { return e.removeErr }
func (e errIndex) Query(ctx context.Context, q Query) ([]Hit, error)  { return nil, e.queryErr }
func (e errIndex) Snapshot() error                                    { return nil }
func (e errIndex) Stats() Stats                                       { return Stats{} }
func (e errIndex) Close() error                                       { return nil }

// The handler answers an index failure with a bare 500, never the
// error's own text. Auth is off so the request reaches the index.
func TestHTTPDoesNotLeakInternalErrors(t *testing.T) {
	for _, c := range []struct {
		method, path, body string
		idx                errIndex
		secrets            []string
	}{
		{http.MethodPost, "/index", `{"documents":[{"id":"a","text":"alpha"}]}`, errIndex{addErr: errors.New("upstream embed store password=secret")}, []string{"password=secret"}},
		{http.MethodPost, "/query", `{"text":"alpha","k":1}`, errIndex{queryErr: errors.New("dial tcp 10.0.0.5:11434: connect: refused")}, []string{"10.0.0.5", "connect: refused"}},
		{http.MethodDelete, "/doc/a", "", errIndex{removeErr: errors.New("delete failed: internal bucket secret-bucket")}, []string{"secret-bucket"}},
	} {
		rec := serveOpen(c.idx, c.method, c.path, c.body)
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s %s with a failing index = %d, want 500", c.method, c.path, rec.Code)
		}
		for _, secret := range c.secrets {
			if strings.Contains(rec.Body.String(), secret) {
				t.Errorf("SECURITY: [semantic] %s %s leaked internal error text: %q", c.method, c.path, rec.Body.String())
				break
			}
		}
	}
}

// serveOpen serves one request through a Handler on idx with auth turned
// off, a non-empty body sent as application/json.
func serveOpen(idx Index, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	Handler(idx, WithInsecureDisabledAuth()).ServeHTTP(rec, req)
	return rec
}

// POST /index and /query auth: shape validation (Content-Type) runs
// before auth on JSON POST routes, so the 401 contract is tested on
// /stats and DELETE /doc, which have no body-shape gate.

func TestHTTPStats_RequiresAuthentication(t *testing.T) {
	h := Handler(errIndex{})
	req := httptest.NewRequest(http.MethodGet, "/stats", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("SECURITY: [semantic] unauthenticated GET /stats returned %d. Attack: corpus statistics exposed without auth.", rec.Code)
	}
}

func TestHTTPDelete_RequiresAuthentication(t *testing.T) {
	h := Handler(errIndex{})
	req := httptest.NewRequest(http.MethodDelete, "/doc/a", nil)
	req.SetPathValue("id", "a")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("SECURITY: [semantic] unauthenticated DELETE /doc returned %d. Attack: arbitrary document deletion without auth.", rec.Code)
	}
}

func TestHTTPIndex_RejectsTextPlainJSON(t *testing.T) {
	h := Handler(errIndex{}, WithInsecureDisabledAuth())
	req := httptest.NewRequest(http.MethodPost, "/index", bytes.NewBufferString(`{"documents":[{"id":"a","text":"alpha"}]}`))
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("SECURITY: [semantic] POST /index accepted JSON body with text/plain content type (%d). Attack: content-type smuggling.", rec.Code)
	}
}

func TestHTTPIndex_RejectsMissingContentType(t *testing.T) {
	h := Handler(errIndex{}, WithInsecureDisabledAuth())
	req := httptest.NewRequest(http.MethodPost, "/index", bytes.NewBufferString(`{"documents":[{"id":"a","text":"alpha"}]}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("SECURITY: [semantic] POST /index accepted JSON body without Content-Type (%d). Attack: ambiguous parser acceptance.", rec.Code)
	}
}

func TestHTTPQuery_RejectsTextPlainJSON(t *testing.T) {
	h := Handler(errIndex{}, WithInsecureDisabledAuth())
	req := httptest.NewRequest(http.MethodPost, "/query", bytes.NewBufferString(`{"text":"alpha","k":1}`))
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("SECURITY: [semantic] POST /query accepted JSON body with text/plain content type (%d). Attack: content-type smuggling.", rec.Code)
	}
}

func TestHTTPQuery_RejectsMissingContentType(t *testing.T) {
	h := Handler(errIndex{}, WithInsecureDisabledAuth())
	req := httptest.NewRequest(http.MethodPost, "/query", bytes.NewBufferString(`{"text":"alpha","k":1}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("SECURITY: [semantic] POST /query accepted JSON body without Content-Type (%d). Attack: ambiguous parser acceptance.", rec.Code)
	}
}

func TestHTTPAuthRunsBeforeBodyAndMediaChecks(t *testing.T) {
	oversize := `{"text":"` + strings.Repeat("A", 2<<20) + `"}`
	for _, h := range []http.Handler{
		Handler(errIndex{}),
		Handler(errIndex{}, WithAuthToken("secret")),
	} {
		for _, path := range []string{"/index", "/query"} {
			for _, tc := range []struct {
				name, ct, body string
			}{
				{"text/plain", "text/plain", `{"x":1}`},
				{"missing-ct", "", `{"x":1}`},
				{"oversize", "application/json", oversize},
			} {
				req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(tc.body))
				if tc.ct != "" {
					req.Header.Set("Content-Type", tc.ct)
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusUnauthorized {
					t.Errorf("unauthenticated POST %s (%s) = %d, want 401 (no pre-auth 413/415 oracle)", path, tc.name, rec.Code)
				}
			}
		}
	}
}

func TestHTTPRejectsOversizedBody(t *testing.T) {
	for _, c := range []struct{ path, body string }{
		{"/index", `{"documents":[{"id":"a","text":"` + strings.Repeat("A", 2<<20) + `"}]}`},
		{"/query", `{"text":"` + strings.Repeat("Q", 2<<20) + `","k":1}`},
	} {
		if rec := serveOpen(errIndex{}, http.MethodPost, c.path, c.body); rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("SECURITY: [semantic] POST %s accepted an oversized body (%d). Attack: unbounded JSON body DoS.", c.path, rec.Code)
		}
	}
}

func TestHTTPInvalidJSONDoesNotEchoDecoderInternals(t *testing.T) {
	for _, c := range []struct{ path, body string }{
		{"/index", `{"documents":[`},
		{"/query", `{"text":`},
	} {
		rec := serveOpen(errIndex{}, http.MethodPost, c.path, c.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST %s with truncated JSON = %d, want 400", c.path, rec.Code)
		}
		// The answer is the envelope's invalid-JSON reason and nothing of
		// the decoder's own message, whatever its wording.
		var env struct{ Reason string }
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Reason != i18n.ReasonInvalidJSONBody.Code() ||
			strings.Contains(rec.Body.String(), "invalid JSON:") {
			t.Errorf("SECURITY: [semantic] POST %s did not answer the invalid-JSON envelope, or echoed decoder internals: %q", c.path, rec.Body.String())
		}
	}
}

// Property: the /index and /query APIs refuse duplicate and case-folded
// top-level JSON keys. Stdlib encoding/json keeps the LAST duplicate and
// binds case-folded spellings onto the tagged field, so
// {"documents":[A],"documents":[B]} indexes batch B while an audit log
// (or intercepting proxy) records A, and a smuggled second "text"
// silently swaps the query the audit trail recorded — the ambiguity
// itself is the bug; strict decoding refuses it.
func TestRejectsDuplicateAndFoldedJSONKeys(t *testing.T) {
	cases := []struct {
		name  string // also the SECURITY message noun for where the keys collided
		scope string // index or query, for the message tag
		path  string
		body  string
		keys  string // what the request smuggled, for the failure message
		why   string // the consequence last-wins decoding would allow
	}{
		{
			name:  "index duplicate documents key",
			scope: "index",
			path:  "/index",
			// First occurrence indexes doc "a"; the smuggled last value
			// swaps the batch for doc "b".
			body: `{"documents":[{"id":"a","text":"alpha"}],"documents":[{"id":"b","text":"beta"}]}`,
			keys: `duplicate "documents" key`,
			why:  "last-wins swapped the indexed batch",
		},
		{
			name:  "index folded Documents key",
			scope: "index",
			path:  "/index",
			// "Documents" is not the wire tag, but stdlib json still binds
			// it via the case-insensitive tag fallback, so the folded
			// spelling smuggles a second batch exactly like the exact
			// duplicate does.
			body: `{"Documents":[{"id":"a","text":"alpha"}],"documents":[{"id":"b","text":"beta"}]}`,
			keys: `case-folded "Documents"/"documents" keys`,
			why:  "the folded spelling still binds the tagged field last-wins",
		},
		{
			name:  "query duplicate text key",
			scope: "query",
			path:  "/query",
			body:  `{"text":"alpha","text":"omega"}`,
			keys:  `duplicate "text" key`,
			why:   "last-wins swapped the query text",
		},
		{
			name:  "query folded Text key",
			scope: "query",
			path:  "/query",
			// "Text" binds the json:"text" tag via the case-insensitive
			// fallback, so the folded spelling smuggles a second query
			// value.
			body: `{"Text":"alpha","text":"omega"}`,
			keys: `case-folded "Text"/"text" keys`,
			why:  "the folded spelling still binds the tagged field last-wins",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := Handler(errIndex{}, WithAuthToken("red-token"))
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer red-token")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Errorf("SECURITY: [semantic-%s-strict-keys] POST %s with %s returned %d %q — %s; want 400",
					tc.scope, tc.path, tc.keys, rec.Code, rec.Body.String(), tc.why)
			}
		})
	}
}

type removeRecorder struct {
	errIndex
	removed []string
}

func (r *removeRecorder) Remove(ctx context.Context, docIDs ...string) error {
	r.removed = append(r.removed, docIDs...)
	return nil
}

// DELETE /doc/a%FFb handed the index a 0xff byte, which a Postgres-backed
// index refuses in a text bind (22021): a 500. An id that is not storable
// text names no document, so the delete is the no-op an absent id gets,
// answered before the index sees it.
func TestHTTPDelete_UnstorableIDNeverReachesIndex(t *testing.T) {
	idx := &removeRecorder{}
	h := Handler(idx, WithAuthToken("test"))
	for _, target := range []string{"/doc/a%FFb", "/doc?id=a%00b"} {
		req := httptest.NewRequest(http.MethodDelete, target, nil)
		req.Header.Set("Authorization", "Bearer test")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Errorf("DELETE %s = %d %s, want 204", target, rec.Code, rec.Body.String())
		}
	}
	if len(idx.removed) != 0 {
		t.Errorf("the index was asked to remove %q; an id that is not storable text must not reach it", idx.removed)
	}
}

func TestHandler_EmptyBearerWithNoTokenRefused(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/stats", nil)
	req.Header.Set("Authorization", "Bearer ")
	rec := httptest.NewRecorder()
	Handler(errIndex{}).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("an empty bearer matched the unset token: %d, want 401", rec.Code)
	}
}

func TestHTTPIndex_RejectsOversizedChunkedBody(t *testing.T) {
	huge := `{"documents":[{"id":"a","text":"` + strings.Repeat("A", 2<<20) + `"}]}`
	req := httptest.NewRequest(http.MethodPost, "/index", bytes.NewBufferString(huge))
	req.ContentLength = -1
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	Handler(errIndex{}, WithInsecureDisabledAuth()).ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("an oversized body of unknown length = %d, want 413", rec.Code)
	}
}

func TestHandlerAnswersAreNoStore(t *testing.T) {
	idx, _ := Open(Options{Embedder: NewStubEmbedder(16)})
	open := Handler(idx, WithInsecureDisabledAuth())
	for _, c := range []struct {
		h            http.Handler
		method, path string
		want         int
	}{
		{open, http.MethodGet, "/stats", http.StatusOK},
		{open, http.MethodDelete, "/doc/gone", http.StatusNoContent},
		{open, http.MethodGet, "/nowhere", http.StatusNotFound},
		{open, http.MethodPut, "/stats", http.StatusMethodNotAllowed},
		{Handler(idx), http.MethodGet, "/stats", http.StatusUnauthorized},
	} {
		rec := httptest.NewRecorder()
		c.h.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		if rec.Code != c.want {
			t.Errorf("%s %s = %d, want %d", c.method, c.path, rec.Code, c.want)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s %s Cache-Control = %q, want no-store", c.method, c.path, got)
		}
	}
}

func TestHTTPIndex_AcceptsPlusJSONAndUsesErrorBody(t *testing.T) {
	idx, err := Open(Options{Embedder: NewStubEmbedder(16)})
	if err != nil {
		t.Fatal(err)
	}
	h := Handler(idx, WithInsecureDisabledAuth())

	// +json structured suffix is accepted by handler.IsJSONContentType.
	req := httptest.NewRequest(http.MethodPost, "/index", bytes.NewBufferString(`{"documents":[{"id":"a","text":"alpha"}]}`))
	req.Header.Set("Content-Type", "application/merge-patch+json; charset=utf-8")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /index with +json status = %d, want 202 (body=%s)", rec.Code, rec.Body.String())
	}

	// Error responses use core/handler.ErrorBody (success, code, error, reason).
	bad := httptest.NewRequest(http.MethodPost, "/index", bytes.NewBufferString(`{"documents":[]}`))
	bad.Header.Set("Content-Type", "application/json")
	recBad := httptest.NewRecorder()
	h.ServeHTTP(recBad, bad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("empty documents status = %d, want 400", recBad.Code)
	}
	var env struct {
		Success bool   `json:"success"`
		Code    int    `json:"code"`
		Error   string `json:"error"`
		Reason  string `json:"reason"`
	}
	if err := json.Unmarshal(recBad.Body.Bytes(), &env); err != nil {
		t.Fatalf("invalid error JSON: %v", err)
	}
	if env.Success || env.Code != http.StatusBadRequest || env.Error == "" || env.Reason == "" {
		t.Fatalf("error envelope missing handler.ErrorBody fields: %+v (raw=%s)", env, recBad.Body.String())
	}
}

// Property: failed bearer-token authentication attempts against semantic routes
// (via Handler or Plugin) are rate-limited per client peer key (collapsing IPv6
// /64 and ignoring untrusted X-Forwarded-For), returning 429 with Retry-After
// and Cache-Control: no-store before verifying credentials once locked out,
// while valid traffic from unblocked peers is never throttled.
func TestBearerAuthFailuresRateLimited(t *testing.T) {
	idx, err := Open(Options{Embedder: NewStubEmbedder(16)})
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()

	app := framework.NewApp(framework.WithoutDefaultMiddleware())
	app.RegisterPlugin(NewPlugin(idx).WithAuthToken("s3cr3t"))
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}

	for _, s := range []struct {
		name   string
		h      http.Handler
		prefix string
	}{
		{"Handler", Handler(idx, WithAuthToken("s3cr3t")), ""},
		{"Plugin", app.Router(), "/semantic"},
	} {
		t.Run(s.name, func(t *testing.T) {
			assertBearerRateLimit(t, s.name, s.h, s.prefix)
		})
	}
}

func assertBearerRateLimit(t *testing.T, name string, h http.Handler, prefix string) {
	t.Helper()
	attacker := "203.0.113.10:40000"
	routes := [][2]string{
		{http.MethodGet, "/stats"},
		{http.MethodPost, "/query"},
		{http.MethodPost, "/index"},
		{http.MethodDelete, "/doc/x"},
	}
	var locked *httptest.ResponseRecorder
	for i := range 25 {
		rt := routes[i%len(routes)]
		rec := doSemanticReq(h, rt[0], prefix+rt[1], attacker, fmt.Sprintf("198.51.100.%d", 1+i%9), "wrong-guess")
		if rec.Code == http.StatusTooManyRequests {
			locked = rec
			break
		}
	}
	if locked == nil {
		t.Fatalf("%s: 25 failed bearer guesses from %s never returned 429", name, attacker)
	}
	if locked.Header().Get("Retry-After") == "" {
		t.Errorf("%s: 429 missing Retry-After header", name)
	}
	if locked.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("%s: 429 Cache-Control = %q, want no-store", name, locked.Header().Get("Cache-Control"))
	}
	if rec := doSemanticReq(h, http.MethodGet, prefix+"/stats", attacker, "", "s3cr3t"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("%s: locked peer with correct token = %d, want 429", name, rec.Code)
	}
	assertUnblockedAndV6Limit(t, name, h, prefix)
}

func assertUnblockedAndV6Limit(t *testing.T, name string, h http.Handler, prefix string) {
	t.Helper()
	other := "198.51.100.77:5555"
	for i := range 20 {
		if rec := doSemanticReq(h, http.MethodGet, prefix+"/stats", other, "", "s3cr3t"); rec.Code != http.StatusOK {
			t.Fatalf("%s: valid caller attempt %d = %d, want 200", name, i, rec.Code)
		}
	}
	for i := range 25 {
		v6 := fmt.Sprintf("[2001:db8:abcd:1::%x]:44321", i+1)
		if rec := doSemanticReq(h, http.MethodGet, prefix+"/stats", v6, "", "wrong-guess"); rec.Code == http.StatusTooManyRequests {
			return
		}
	}
	t.Errorf("%s: rotating IPv6 host bits in one /64 bypassed auth failure rate limit", name)
}

func doSemanticReq(h http.Handler, method, path, remote, xff, bearer string) *httptest.ResponseRecorder {
	var body *strings.Reader
	if method == http.MethodPost {
		body = strings.NewReader(`{"text":"hello"}`)
	} else {
		body = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, body)
	req.RemoteAddr = remote
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Behind a proxy the App lists in TrustedProxies, requireAuth keys failures
// on the client X-Forwarded-For names, so one client guessing locks out only
// itself and not every caller sharing the proxy.
func TestBearerAuthFailuresKeyOnClientBehindListedProxy(t *testing.T) {
	idx, err := Open(Options{Embedder: NewStubEmbedder(16)})
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	app := framework.NewApp(
		framework.WithoutDefaultMiddleware(),
		framework.WithConfig(framework.AppConfig{TrustedProxies: []string{"10.0.0.1"}}),
	)
	app.RegisterPlugin(NewPlugin(idx).WithAuthToken("s3cr3t"))
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	h := app.Router()
	const proxy = "10.0.0.1:40000"
	locked := false
	for range 25 {
		if rec := doSemanticReq(h, http.MethodGet, "/semantic/stats", proxy, "203.0.113.10", "wrong-guess"); rec.Code == http.StatusTooManyRequests {
			locked = true
			break
		}
	}
	if !locked {
		t.Fatal("25 failed guesses from one client behind the listed proxy never returned 429")
	}
	if rec := doSemanticReq(h, http.MethodGet, "/semantic/stats", proxy, "198.51.100.77", "s3cr3t"); rec.Code != http.StatusOK {
		t.Fatalf("another client behind the same listed proxy = %d, want 200: one client locked out the proxy", rec.Code)
	}
}
