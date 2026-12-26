package semantic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework"
)

type errIndex struct {
	addErr, queryErr, removeErr error
}

func (e errIndex) Add(context.Context, ...Document) error      { return e.addErr }
func (e errIndex) Remove(context.Context, ...string) error     { return e.removeErr }
func (e errIndex) Query(context.Context, Query) ([]Hit, error) { return nil, e.queryErr }
func (e errIndex) Snapshot() error                             { return nil }
func (e errIndex) Stats() Stats                                { return Stats{} }
func (e errIndex) Close() error                                { return nil }

type removeRecorder struct {
	errIndex
	removed []string
}

func (r *removeRecorder) Remove(_ context.Context, docIDs ...string) error {
	r.removed = append(r.removed, docIDs...)
	return nil
}

type refusingChunker struct{}

func (refusingChunker) Chunk(Document) ([]Chunk, error) {
	return nil, errors.New("chunker internals: offset 17 in shard 4")
}

type errorEnvelope struct {
	Success bool   `json:"success"`
	Code    int    `json:"code"`
	Error   string `json:"error"`
	Reason  string `json:"reason"`
}

func newTestServer(t *testing.T) (*httptest.Server, Index) {
	t.Helper()
	idx := openStubIndex(t, 64)
	srv := httptest.NewServer(Handler(idx, WithAuthToken("test")))
	t.Cleanup(srv.Close)
	return srv, idx
}

func doAuthed(t *testing.T, req *http.Request) *http.Response {
	t.Helper()
	req.Header.Set("Authorization", "Bearer test")
	resp, err := http.DefaultClient.Do(req)
	mustNoErrf(t, err, "%s %s", req.Method, req.URL.Path)
	return resp
}

func postJSONAuthed(t *testing.T, url, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return doAuthed(t, req)
}

func getAuthed(t *testing.T, url string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	return doAuthed(t, req)
}

func serveReq(h http.Handler, method, path, body, ct, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	if bearer != "" {
		req.Header.Set("Authorization", bearer)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func serveOpen(idx Index, method, path, body string) *httptest.ResponseRecorder {
	ct := ""
	if body != "" {
		ct = "application/json"
	}
	return serveReq(Handler(idx, WithInsecureDisabledAuth()), method, path, body, ct, "")
}

func doSemanticReq(h http.Handler, method, path, remote, xff, bearer string) *httptest.ResponseRecorder {
	body, ct := "", ""
	if method == http.MethodPost {
		body, ct = `{"text":"hello"}`, "application/json"
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = remote
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func mustDecodeJSON[T any](t *testing.T, r io.ReadCloser) T {
	t.Helper()
	defer func() { _ = r.Close() }()
	var out T
	mustNoErr(t, json.NewDecoder(r).Decode(&out))
	return out
}

func assertErrorEnvelope(t *testing.T, body []byte, wantCode int) errorEnvelope {
	t.Helper()
	var env errorEnvelope
	err := json.Unmarshal(body, &env)
	mustIf(t, err != nil || env.Success || env.Code != wantCode || env.Error == "" || env.Reason == "",
		"body %q is not a handler.ErrorBody %d response (%v)", string(body), wantCode, err)
	return env
}

func newPluginServer(t *testing.T, token string, extra ...framework.AppOption) *httptest.Server {
	t.Helper()
	app := framework.NewApp(extra...)
	p := NewPlugin(openStubIndex(t, 32))
	if token != "" {
		p = p.WithAuthToken(token)
	}
	app.RegisterPlugin(p)
	mustNoErrf(t, app.InitPlugins(), "InitPlugins")
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)
	return srv
}

func eachHTTPStore(t *testing.T, dim int, body func(t *testing.T, srv *httptest.Server)) {
	t.Helper()
	emb := NewStubEmbedder(dim)
	variants := []struct {
		name string
		opts func(*testing.T) Options
	}{
		{"flat", func(*testing.T) Options { return Options{Embedder: emb} }},
		{"flat-persisted", func(t *testing.T) Options { return Options{Embedder: emb, Path: t.TempDir()} }},
		{"pgvector", func(t *testing.T) Options {
			s, err := NewPgVector(openPgVector(t), PgVectorConfig{Dim: dim, Model: emb.Name()})
			mustNoErr(t, err)
			mustNoErr(t, s.EnsureSchema(t.Context()))
			return Options{Embedder: emb, Store: s}
		}},
	}
	for _, v := range variants {
		t.Run(v.name, func(t *testing.T) {
			srv := httptest.NewServer(Handler(openTestIndex(t, v.opts(t)), WithAuthToken("test")))
			t.Cleanup(srv.Close)
			body(t, srv)
		})
	}
}

func TestHTTPRoundTrip(t *testing.T) {
	srv, _ := newTestServer(t)
	resp := postJSONAuthed(t, srv.URL+"/index", `{"documents":[{"id":"a","text":"alpha bravo"},{"id":"b","text":"charlie delta"}]}`)
	mustIf(t, resp.StatusCode != http.StatusAccepted, "POST /index status = %d, want 202", resp.StatusCode)
	added := mustDecodeJSON[indexResponse](t, resp.Body)
	mustIf(t, added.Added != 2, "added = %d, want 2", added.Added)

	s := mustDecodeJSON[Stats](t, getAuthed(t, srv.URL+"/stats").Body)
	mustIf(t, s.Docs != 2, "stats.Docs = %d, want 2", s.Docs)

	qr := mustDecodeJSON[queryResponse](t, postJSONAuthed(t, srv.URL+"/query", `{"text":"alpha bravo","k":1}`).Body)
	mustIf(t, len(qr.Hits) != 1 || qr.Hits[0].Chunk.DocID != "a", "hits = %+v, want top doc=a", qr.Hits)

	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/doc/a", nil)
	del := doAuthed(t, req)
	_ = del.Body.Close()
	mustIf(t, del.StatusCode != http.StatusNoContent, "DELETE status = %d, want 204", del.StatusCode)

	s = mustDecodeJSON[Stats](t, getAuthed(t, srv.URL+"/stats").Body)
	mustIf(t, s.Docs != 1, "after delete stats.Docs = %d, want 1", s.Docs)
}

func TestHTTPRejectsMalformedBody(t *testing.T) {
	srv, _ := newTestServer(t)
	r1 := postJSONAuthed(t, srv.URL+"/index", "not json")
	_ = r1.Body.Close()
	mustIf(t, r1.StatusCode != http.StatusBadRequest, "status = %d, want 400", r1.StatusCode)
	r2 := postJSONAuthed(t, srv.URL+"/query", `{"text":"   "}`)
	_ = r2.Body.Close()
	mustIf(t, r2.StatusCode != http.StatusBadRequest, "empty text status = %d, want 400", r2.StatusCode)
}

func TestHTTPDeleteWithoutID(t *testing.T) {
	srv, _ := newTestServer(t)
	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/doc", nil)
	resp := doAuthed(t, req)
	_ = resp.Body.Close()
	mustIf(t, resp.StatusCode != http.StatusBadRequest, "status = %d, want 400", resp.StatusCode)
}

func TestPluginPrefixAndIdentity(t *testing.T) {
	idx := openStubIndex(t, 32)
	p := NewPlugin(idx)
	mustIf(t, p.Name() != "semantic" || p.Index() != idx, "plugin identity mismatch: %q", p.Name())
	mustIf(t, NewPlugin(idx).WithPrefix("/semantic").prefix != "/semantic", "WithPrefix(/semantic) mismatch")
	mustIf(t, NewPlugin(idx).WithPrefix("").prefix != "/semantic", "WithPrefix(\"\") should fall back to /semantic")
}

func TestHandler_RejectsBearerWhenNoTokenConfigured(t *testing.T) {
	rec := serveReq(Handler(errIndex{}), http.MethodGet, "/stats", "", "", "Bearer anything-at-all")
	mustIf(t, rec.Code != http.StatusUnauthorized, "status %d, want 401", rec.Code)
}

func TestHandler_DeleteFailsClosedWithoutToken(t *testing.T) {
	req := httptest.NewRequest(http.MethodDelete, "/doc/x", nil)
	req.Header.Set("Authorization", "Bearer whatever")
	req.SetPathValue("id", "x")
	rec := httptest.NewRecorder()
	Handler(errIndex{}).ServeHTTP(rec, req)
	mustLogIf(t, rec.Code != http.StatusUnauthorized, "DELETE /doc/x status %d, want 401", rec.Code)
}

func TestHandler_WrongBearerTokenRejected(t *testing.T) {
	rec := serveReq(Handler(errIndex{}, WithAuthToken("secret")), http.MethodGet, "/stats", "", "", "Bearer wrong")
	mustIf(t, rec.Code != http.StatusUnauthorized, "wrong bearer status %d, want 401", rec.Code)
}

func TestHandler_CorrectBearerTokenAccepted(t *testing.T) {
	rec := serveReq(Handler(errIndex{}, WithAuthToken("secret")), http.MethodGet, "/stats", "", "", "Bearer secret")
	mustIf(t, rec.Code != http.StatusOK, "correct bearer status %d, want 200", rec.Code)
}

func TestHandler_InsecureOptInServesWithoutToken(t *testing.T) {
	rec := serveReq(Handler(errIndex{}, WithInsecureDisabledAuth()), http.MethodGet, "/stats", "", "", "")
	mustIf(t, rec.Code != http.StatusOK, "insecure opt-in status %d, want 200", rec.Code)
}

func TestPlugin_UnconfiguredMountsFailClosed(t *testing.T) {
	srv := newPluginServer(t, "", framework.WithConfig(framework.AppConfig{Name: "sem-auth-test"}))
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/semantic/stats", nil)
	mustNoErr(t, err)
	req.Header.Set("Authorization", "Bearer anything")
	resp, err := http.DefaultClient.Do(req)
	mustNoErr(t, err)
	_ = resp.Body.Close()
	mustIf(t, resp.StatusCode != http.StatusUnauthorized, "unconfigured plugin status %d, want 401", resp.StatusCode)
}

func TestPlugin_WithAuthTokenVerifiesCredential(t *testing.T) {
	srv := newPluginServer(t, "s3cr3t", framework.WithConfig(framework.AppConfig{Name: "sem-auth-test2"}))
	do := func(bearer string) int {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/semantic/stats", nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		mustNoErr(t, err)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	mustIf(t, do("s3cr3t") != http.StatusOK, "correct plugin bearer != 200")
	mustIf(t, do("wrong") != http.StatusUnauthorized, "wrong plugin bearer != 401")
	mustIf(t, do("") != http.StatusUnauthorized, "missing plugin bearer != 401")
}

func TestIndexRouteRefusesBadDocument(t *testing.T) {
	h := Handler(openTestIndex(t, Options{Embedder: NewStubEmbedder(4), Chunker: refusingChunker{}}), WithInsecureDisabledAuth())
	for body, reason := range map[string]string{
		`{"documents":[{"id":"x","text":"anything"}]}`: "document_unchunkable",
		`{"documents":[{"id":"","text":"anything"}]}`:  "doc_id_is_required",
	} {
		rec := serveReq(h, http.MethodPost, "/index", body, "application/json", "")
		mustLogIf(t, rec.Code != http.StatusBadRequest, "%s: status %d, want 400: %s", body, rec.Code, rec.Body)
		mustLogIf(t, !strings.Contains(rec.Body.String(), `"reason":"`+reason+`"`), "%s: want reason %s: %s", body, reason, rec.Body)
		mustLogIf(t, strings.Contains(rec.Body.String(), "shard"), "%s: chunker detail leaked: %s", body, rec.Body)
	}
}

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
		mustLogIf(t, rec.Code != http.StatusInternalServerError, "%s %s = %d, want 500", c.method, c.path, rec.Code)
		for _, secret := range c.secrets {
			mustLogIf(t, strings.Contains(rec.Body.String(), secret), "SECURITY: %s %s leaked %q: %q", c.method, c.path, secret, rec.Body.String())
		}
	}
}

func TestHTTPStats_RequiresAuthentication(t *testing.T) {
	rec := serveReq(Handler(errIndex{}), http.MethodGet, "/stats", "", "", "")
	mustIf(t, rec.Code != http.StatusUnauthorized, "unauthenticated GET /stats = %d, want 401", rec.Code)
}

func TestHTTPDelete_RequiresAuthentication(t *testing.T) {
	req := httptest.NewRequest(http.MethodDelete, "/doc/a", nil)
	req.SetPathValue("id", "a")
	rec := httptest.NewRecorder()
	Handler(errIndex{}).ServeHTTP(rec, req)
	mustIf(t, rec.Code != http.StatusUnauthorized, "unauthenticated DELETE /doc = %d, want 401", rec.Code)
}

func assertUnsupportedMedia(t *testing.T, path, body, ct string) {
	t.Helper()
	rec := serveReq(Handler(errIndex{}, WithInsecureDisabledAuth()), http.MethodPost, path, body, ct, "")
	mustIf(t, rec.Code != http.StatusUnsupportedMediaType, "POST %s (%q) = %d, want 415", path, ct, rec.Code)
}

func TestHTTPIndex_RejectsTextPlainJSON(t *testing.T) {
	assertUnsupportedMedia(t, "/index", `{"documents":[{"id":"a","text":"alpha"}]}`, "text/plain")
}

func TestHTTPIndex_RejectsMissingContentType(t *testing.T) {
	assertUnsupportedMedia(t, "/index", `{"documents":[{"id":"a","text":"alpha"}]}`, "")
}

func TestHTTPQuery_RejectsTextPlainJSON(t *testing.T) {
	assertUnsupportedMedia(t, "/query", `{"text":"alpha","k":1}`, "text/plain")
}

func TestHTTPQuery_RejectsMissingContentType(t *testing.T) {
	assertUnsupportedMedia(t, "/query", `{"text":"alpha","k":1}`, "")
}

func assertPreAuth401(t *testing.T, h http.Handler, path, oversize string) {
	t.Helper()
	for _, tc := range []struct{ name, ct, body string }{
		{"text/plain", "text/plain", `{"x":1}`},
		{"missing-ct", "", `{"x":1}`},
		{"oversize", "application/json", oversize},
	} {
		rec := serveReq(h, http.MethodPost, path, tc.body, tc.ct, "")
		mustLogIf(t, rec.Code != http.StatusUnauthorized, "unauthenticated POST %s (%s) = %d, want 401", path, tc.name, rec.Code)
	}
}

func TestHTTPAuthRunsBeforeBodyAndMediaChecks(t *testing.T) {
	oversize := `{"text":"` + strings.Repeat("A", 2<<20) + `"}`
	for _, h := range []http.Handler{Handler(errIndex{}), Handler(errIndex{}, WithAuthToken("secret"))} {
		for _, path := range []string{"/index", "/query"} {
			assertPreAuth401(t, h, path, oversize)
		}
	}
}

func TestHTTPRejectsOversizedBody(t *testing.T) {
	for _, c := range []struct{ path, body string }{
		{"/index", `{"documents":[{"id":"a","text":"` + strings.Repeat("A", 2<<20) + `"}]}`},
		{"/query", `{"text":"` + strings.Repeat("Q", 2<<20) + `","k":1}`},
	} {
		rec := serveOpen(errIndex{}, http.MethodPost, c.path, c.body)
		mustLogIf(t, rec.Code != http.StatusRequestEntityTooLarge, "POST %s oversized = %d, want 413", c.path, rec.Code)
	}
}

func TestHTTPInvalidJSONDoesNotEchoDecoderInternals(t *testing.T) {
	for _, c := range []struct{ path, body string }{{"/index", `{"documents":[`}, {"/query", `{"text":`}} {
		rec := serveOpen(errIndex{}, http.MethodPost, c.path, c.body)
		mustLogIf(t, rec.Code != http.StatusBadRequest, "POST %s = %d, want 400", c.path, rec.Code)
		var env struct{ Reason string }
		err := json.Unmarshal(rec.Body.Bytes(), &env)
		mustLogIf(t, err != nil || env.Reason != i18n.ReasonInvalidJSONBody.Code() || strings.Contains(rec.Body.String(), "invalid JSON:"),
			"POST %s bad error body: %q", c.path, rec.Body.String())
	}
}

func TestRejectsDuplicateAndFoldedJSONKeys(t *testing.T) {
	for _, tc := range []struct{ name, path, body string }{
		{"index duplicate documents key", "/index", `{"documents":[{"id":"a","text":"alpha"}],"documents":[{"id":"b","text":"beta"}]}`},
		{"index folded Documents key", "/index", `{"Documents":[{"id":"a","text":"alpha"}],"documents":[{"id":"b","text":"beta"}]}`},
		{"query duplicate text key", "/query", `{"text":"alpha","text":"omega"}`},
		{"query folded Text key", "/query", `{"Text":"alpha","text":"omega"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveReq(Handler(errIndex{}, WithAuthToken("red-token")), http.MethodPost, tc.path, tc.body, "application/json", "Bearer red-token")
			mustLogIf(t, rec.Code != http.StatusBadRequest, "POST %s returned %d %q, want 400", tc.path, rec.Code, rec.Body.String())
		})
	}
}

func TestHTTPDelete_UnstorableIDNeverReachesIndex(t *testing.T) {
	idx := &removeRecorder{}
	h := Handler(idx, WithAuthToken("test"))
	for _, target := range []string{"/doc/a%FFb", "/doc?id=a%00b"} {
		rec := serveReq(h, http.MethodDelete, target, "", "", "Bearer test")
		mustLogIf(t, rec.Code != http.StatusNoContent, "DELETE %s = %d %s, want 204", target, rec.Code, rec.Body.String())
	}
	mustLogIf(t, len(idx.removed) != 0, "index asked to remove unstorable IDs: %q", idx.removed)
}

func TestHandler_EmptyBearerWithNoTokenRefused(t *testing.T) {
	rec := serveReq(Handler(errIndex{}), http.MethodGet, "/stats", "", "", "Bearer ")
	mustIf(t, rec.Code != http.StatusUnauthorized, "empty bearer matched unset token: %d", rec.Code)
}

func TestHTTPIndex_RejectsOversizedChunkedBody(t *testing.T) {
	huge := `{"documents":[{"id":"a","text":"` + strings.Repeat("A", 2<<20) + `"}]}`
	req := httptest.NewRequest(http.MethodPost, "/index", bytes.NewBufferString(huge))
	req.ContentLength = -1
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	Handler(errIndex{}, WithInsecureDisabledAuth()).ServeHTTP(rec, req)
	mustIf(t, rec.Code != http.StatusRequestEntityTooLarge, "oversized chunked body = %d, want 413", rec.Code)
}

func TestHandlerAnswersAreNoStore(t *testing.T) {
	idx := openStubIndex(t, 16)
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
		rec := serveReq(c.h, c.method, c.path, "", "", "")
		mustLogIf(t, rec.Code != c.want, "%s %s = %d, want %d", c.method, c.path, rec.Code, c.want)
		mustLogIf(t, rec.Header().Get("Cache-Control") != "no-store", "%s %s Cache-Control = %q", c.method, c.path, rec.Header().Get("Cache-Control"))
	}
}

func TestHTTPIndex_AcceptsPlusJSONAndUsesErrorBody(t *testing.T) {
	h := Handler(openStubIndex(t, 16), WithInsecureDisabledAuth())
	rec := serveReq(h, http.MethodPost, "/index", `{"documents":[{"id":"a","text":"alpha"}]}`, "application/merge-patch+json; charset=utf-8", "")
	mustIf(t, rec.Code != http.StatusAccepted, "POST /index +json = %d, want 202 (%s)", rec.Code, rec.Body.String())
	bad := serveReq(h, http.MethodPost, "/index", `{"documents":[]}`, "application/json", "")
	mustIf(t, bad.Code != http.StatusBadRequest, "empty documents status = %d, want 400", bad.Code)
	assertErrorEnvelope(t, bad.Body.Bytes(), http.StatusBadRequest)
}

func TestBearerAuthFailuresRateLimited(t *testing.T) {
	idx := openStubIndex(t, 16)
	app := framework.NewApp(framework.WithoutDefaultMiddleware())
	app.RegisterPlugin(NewPlugin(idx).WithAuthToken("s3cr3t"))
	mustNoErr(t, app.InitPlugins())
	for _, s := range []struct {
		name, prefix string
		h            http.Handler
	}{
		{"Handler", "", Handler(idx, WithAuthToken("s3cr3t"))},
		{"Plugin", "/semantic", app.Router()},
	} {
		t.Run(s.name, func(t *testing.T) { assertBearerRateLimit(t, s.name, s.h, s.prefix) })
	}
}

func assertBearerRateLimit(t *testing.T, name string, h http.Handler, prefix string) {
	t.Helper()
	attacker := "203.0.113.10:40000"
	routes := [][2]string{{http.MethodGet, "/stats"}, {http.MethodPost, "/query"}, {http.MethodPost, "/index"}, {http.MethodDelete, "/doc/x"}}
	var locked *httptest.ResponseRecorder
	for i := range 25 {
		rt := routes[i%len(routes)]
		if rec := doSemanticReq(h, rt[0], prefix+rt[1], attacker, fmt.Sprintf("198.51.100.%d", 1+i%9), "wrong-guess"); rec.Code == http.StatusTooManyRequests {
			locked = rec
			break
		}
	}
	mustIf(t, locked == nil, "%s: 25 failed bearer guesses never returned 429", name)
	mustLogIf(t, locked.Header().Get("Retry-After") == "", "%s: 429 missing Retry-After", name)
	mustLogIf(t, locked.Header().Get("Cache-Control") != "no-store", "%s: 429 Cache-Control = %q", name, locked.Header().Get("Cache-Control"))
	mustLogIf(t, doSemanticReq(h, http.MethodGet, prefix+"/stats", attacker, "", "s3cr3t").Code != http.StatusTooManyRequests, "%s: locked peer accepted", name)
	assertUnblockedAndV6Limit(t, name, h, prefix)
}

func assertUnblockedAndV6Limit(t *testing.T, name string, h http.Handler, prefix string) {
	t.Helper()
	for i := range 20 {
		rec := doSemanticReq(h, http.MethodGet, prefix+"/stats", "198.51.100.77:5555", "", "s3cr3t")
		mustIf(t, rec.Code != http.StatusOK, "%s: valid caller attempt %d = %d, want 200", name, i, rec.Code)
	}
	for i := range 25 {
		v6 := fmt.Sprintf("[2001:db8:abcd:1::%x]:44321", i+1)
		if doSemanticReq(h, http.MethodGet, prefix+"/stats", v6, "", "wrong-guess").Code == http.StatusTooManyRequests {
			return
		}
	}
	t.Errorf("%s: rotating IPv6 host bits in one /64 bypassed auth failure rate limit", name)
}

func TestBearerAuthFailuresKeyOnClientBehindListedProxy(t *testing.T) {
	app := framework.NewApp(framework.WithoutDefaultMiddleware(), framework.WithConfig(framework.AppConfig{TrustedProxies: []string{"10.0.0.1"}}))
	app.RegisterPlugin(NewPlugin(openStubIndex(t, 16)).WithAuthToken("s3cr3t"))
	mustNoErr(t, app.InitPlugins())
	h, proxy := app.Router(), "10.0.0.1:40000"
	locked := false
	for range 25 {
		if doSemanticReq(h, http.MethodGet, "/semantic/stats", proxy, "203.0.113.10", "wrong-guess").Code == http.StatusTooManyRequests {
			locked = true
			break
		}
	}
	mustIf(t, !locked, "25 failed guesses behind listed proxy never returned 429")
	rec := doSemanticReq(h, http.MethodGet, "/semantic/stats", proxy, "198.51.100.77", "s3cr3t")
	mustIf(t, rec.Code != http.StatusOK, "other client behind listed proxy = %d, want 200", rec.Code)
}

func mustHTTPIndexAndQuery(t *testing.T, srv *httptest.Server, indexBody, queryBody string) queryResponse {
	t.Helper()
	resp := postJSONAuthed(t, srv.URL+"/index", indexBody)
	_ = resp.Body.Close()
	mustIf(t, resp.StatusCode != http.StatusAccepted, "index = %d", resp.StatusCode)
	qResp := postJSONAuthed(t, srv.URL+"/query", queryBody)
	defer func() { _ = qResp.Body.Close() }()
	raw, _ := io.ReadAll(qResp.Body)
	mustIf(t, qResp.StatusCode != http.StatusOK, "query = %d %s", qResp.StatusCode, raw)
	var out queryResponse
	mustNoErrf(t, json.Unmarshal(raw, &out), "decode %s", raw)
	return out
}

func TestZeroVectorScoresFinite(t *testing.T) {
	eachHTTPStore(t, 2, func(t *testing.T, srv *httptest.Server) {
		out := mustHTTPIndexAndQuery(t, srv, `{"documents":[{"id":"d","text":"!!!"}]}`, `{"text":"needle","k":1}`)
		mustIf(t, len(out.Hits) != 1 || out.Hits[0].Score != 0, "hits = %+v, want doc d with score 0", out.Hits)
	})
}

func TestWriteJSONEncodeFailureIs500(t *testing.T) {
	rec := httptest.NewRecorder()
	writeJSON(rec, httptest.NewRequest(http.MethodGet, "/", nil), http.StatusOK, map[string]float64{"score": math.NaN()})
	mustIf(t, rec.Code != http.StatusInternalServerError, "status = %d, want 500", rec.Code)
	assertErrorEnvelope(t, rec.Body.Bytes(), http.StatusInternalServerError)
}

func TestMetaMatchKeepsLargeIntegers(t *testing.T) {
	eachHTTPStore(t, 16, func(t *testing.T, srv *httptest.Server) {
		out := mustHTTPIndexAndQuery(t, srv,
			`{"documents":[{"id":"a","text":"needle","metadata":{"tenant":9007199254740993}},{"id":"b","text":"needle","metadata":{"tenant":9007199254740992}}]}`,
			`{"text":"needle","k":10,"filter":{"meta_match":{"tenant":9007199254740993}}}`)
		docs := hitDocIDs(out.Hits)
		mustIf(t, len(docs) != 1 || docs[0] != "a", "hits for tenant ...993 = %v, want [a]", docs)
	})
}

func fakeOllamaServer(t *testing.T, dim int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/embed" {
			http.NotFound(w, r)
			return
		}
		var req ollamaRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		vecs, _ := NewStubEmbedder(dim).Embed(r.Context(), req.Input)
		for i := range vecs {
			for j := range vecs[i] {
				vecs[i][j] *= 10
			}
		}
		_ = json.NewEncoder(w).Encode(ollamaResponse{Embeddings: vecs})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestOllamaEmbedderBatchAndNormalise(t *testing.T) {
	e := NewOllamaEmbedder(OllamaConfig{BaseURL: fakeOllamaServer(t, 64).URL, Model: "test-model"})
	vecs, err := e.Embed(context.Background(), []string{"alpha", "bravo", "charlie"})
	mustNoErrf(t, err, "Embed")
	mustIf(t, len(vecs) != 3, "got %d vecs, want 3", len(vecs))
	for i, v := range vecs {
		mustIf(t, len(v) != 64, "vec %d dim = %d, want 64", i, len(v))
		var sumsq float64
		for _, x := range v {
			sumsq += float64(x) * float64(x)
		}
		mustIf(t, sumsq < 0.99 || sumsq > 1.01, "vec %d not L2-normalised: sumsq=%f", i, sumsq)
	}
	mustIf(t, e.Dim() != 64 || e.Name() != "ollama:test-model", "dim=%d name=%q", e.Dim(), e.Name())
}

func TestOllamaEmbedderPropagatesServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"model 'missing' not found, try pulling it first"}`))
	}))
	defer srv.Close()
	_, err := NewOllamaEmbedder(OllamaConfig{BaseURL: srv.URL, Model: "missing"}).Embed(context.Background(), []string{"x"})
	mustIf(t, err == nil || !strings.Contains(err.Error(), "pulling it first"), "err = %v", err)
}

func TestOllamaEmbedderUnreachableServer(t *testing.T) {
	_, err := NewOllamaEmbedder(OllamaConfig{BaseURL: "http://127.0.0.1:1"}).Embed(context.Background(), []string{"x"})
	mustIf(t, err == nil || !strings.Contains(err.Error(), "ollama serve"), "err = %v", err)
}

func TestOllamaEmbedderIntegratesWithIndex(t *testing.T) {
	idx := openTestIndex(t, Options{
		Embedder: NewOllamaEmbedder(OllamaConfig{BaseURL: fakeOllamaServer(t, 64).URL, Model: "test-model"}),
		Keyword:  NewMemoryKeyword(),
	})
	mustNoErr(t, idx.Add(context.Background(),
		Document{ID: "a", Text: "the cache battery provides redis and memory backends"},
		Document{ID: "b", Text: "the auth battery provides sessions and JWTs"},
	))
	hits := mustQueryHits(t, idx, Query{Text: "cache battery", K: 2, Hybrid: true})
	mustIf(t, len(hits) == 0 || hits[0].Chunk.DocID != "a", "top hit = %+v, want doc=a", hits)
}

func TestOllamaEmbedderProbe(t *testing.T) {
	e := NewOllamaEmbedder(OllamaConfig{BaseURL: fakeOllamaServer(t, 32).URL})
	mustNoErrf(t, e.Probe(context.Background()), "Probe")
	mustIf(t, e.Dim() != 32, "Dim after Probe = %d, want 32", e.Dim())
}

func TestOllamaEmbedderFallsBackToOldSingleEmbeddingShape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ollamaRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		vecs, _ := NewStubEmbedder(16).Embed(r.Context(), req.Input)
		_ = json.NewEncoder(w).Encode(ollamaResponse{Embedding: vecs[0]})
	}))
	defer srv.Close()
	vecs, err := NewOllamaEmbedder(OllamaConfig{BaseURL: srv.URL}).Embed(context.Background(), []string{"hello"})
	mustNoErrf(t, err, "Embed")
	mustIf(t, len(vecs) != 1 || len(vecs[0]) != 16, "vecs = %+v", vecs)
}

func TestOllamaEmbedder_DimRaceFree(t *testing.T) {
	e := NewOllamaEmbedder(OllamaConfig{BaseURL: fakeOllamaServer(t, 32).URL, Model: "test-model"})
	done := make(chan struct{})
	go func() {
		for range 50 {
			_ = e.Dim()
		}
		close(done)
	}()
	for range 50 {
		_, err := e.Embed(context.Background(), []string{"x"})
		mustNoErrf(t, err, "Embed")
	}
	<-done
	mustIf(t, e.Dim() != 32, "Dim = %d, want 32", e.Dim())
}

func TestOllamaRejectsNonSuccessStatusWithValidBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusMultipleChoices)
		_, _ = io.WriteString(w, `{"embeddings":[[1,2]]}`)
	}))
	defer srv.Close()
	_, err := NewOllamaEmbedder(OllamaConfig{BaseURL: srv.URL}).Embed(t.Context(), []string{"hello"})
	mustFail(t, err, "Embed treated HTTP 300 as a successful response")
}
