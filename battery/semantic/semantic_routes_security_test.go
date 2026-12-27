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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/search"
	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

type errIndex struct{ addErr, queryErr, removeErr error }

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

func (r *removeRecorder) Remove(_ context.Context, ids ...string) error {
	r.removed = append(r.removed, ids...)
	return nil
}

type errorEnvelope struct {
	Success bool   `json:"success"`
	Code    int    `json:"code"`
	Error   string `json:"error"`
	Reason  string `json:"reason"`
}

type sharedFlat struct{ *FlatStore }

func (sharedFlat) sharedAcrossProcesses() {}

type listlessStore struct{ Store }

type ownerRecorder struct {
	search.Backend
	docs []search.Document
}

func (r *ownerRecorder) Index(ctx context.Context, d search.Document) error {
	r.docs = append(r.docs, d)
	return r.Backend.Index(ctx, d)
}

type scopeRoundTrip func(*http.Request) (*http.Response, error)

func (f scopeRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func scopeOllama(body string, dim int) *OllamaEmbedder {
	return NewOllamaEmbedder(OllamaConfig{Dim: dim, Client: &http.Client{Transport: scopeRoundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}})
}

type scopePanicBackend struct{ search.Backend }

func (scopePanicBackend) Search(context.Context, search.Query) ([]search.Result, error) {
	panic("scope backend")
}

func chunkMatches(c *Chunk, f Filter) bool { return newFilterMatcher(f).matches(c) }

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(Handler(openStubIndex(t, 64), WithAuthToken("test")))
	t.Cleanup(srv.Close)
	return srv
}

func doHTTP(t *testing.T, method, url, body, bearer string) *http.Response {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := must(http.NewRequest(method, url, r))(t)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	return must(http.DefaultClient.Do(req))(t)
}

func serveReq(h http.Handler, method, path, body, ct, auth string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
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

func assertErrorEnvelope(t *testing.T, body []byte, wantCode int) {
	t.Helper()
	var env errorEnvelope
	err := json.Unmarshal(body, &env)
	mustIf(t, err != nil || env.Success || env.Code != wantCode || env.Error == "" || env.Reason == "", "bad envelope %q (%v)", body, err)
}

func newPluginServer(t *testing.T, token string, extra ...framework.AppOption) *httptest.Server {
	t.Helper()
	app, p := framework.NewApp(extra...), NewPlugin(openStubIndex(t, 32))
	if token != "" {
		p = p.WithAuthToken(token)
	}
	app.RegisterPlugin(p)
	mustNoErr(t, app.InitPlugins())
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)
	return srv
}

func eachHTTPStore(t *testing.T, dim int, body func(*testing.T, *httptest.Server)) {
	t.Helper()
	emb := NewStubEmbedder(dim)
	for _, v := range []struct {
		name string
		opts func(*testing.T) Options
	}{
		{"flat", func(*testing.T) Options { return Options{Embedder: emb} }},
		{"flat-persisted", func(t *testing.T) Options { return Options{Embedder: emb, Path: t.TempDir()} }},
		{"pgvector", func(t *testing.T) Options {
			return Options{Embedder: emb, Store: newPgStoreCfg(t, openPgVector(t), PgVectorConfig{Dim: dim, Model: emb.Name()})}
		}},
	} {
		t.Run(v.name, func(t *testing.T) {
			srv := httptest.NewServer(Handler(openTestIndex(t, v.opts(t)), WithAuthToken("test")))
			t.Cleanup(srv.Close)
			body(t, srv)
		})
	}
}

func assertStatsCode(t *testing.T, h http.Handler, auth string, want int) {
	t.Helper()
	rec := serveReq(h, http.MethodGet, "/stats", "", "", auth)
	mustIf(t, rec.Code != want, "GET /stats status %d, want %d", rec.Code, want)
}

func assertUnsupportedMedia(t *testing.T, path, body, ct string) {
	t.Helper()
	rec := serveReq(Handler(errIndex{}, WithInsecureDisabledAuth()), http.MethodPost, path, body, ct, "")
	mustIf(t, rec.Code != http.StatusUnsupportedMediaType, "POST %s (%q) = %d", path, ct, rec.Code)
}

// --- Routes & Auth tests ---

func TestHTTPRoundTrip(t *testing.T) {
	srv := newTestServer(t)
	resp := doHTTP(t, http.MethodPost, srv.URL+"/index", `{"documents":[{"id":"a","text":"alpha bravo"},{"id":"b","text":"charlie delta"}]}`, "test")
	mustIf(t, resp.StatusCode != http.StatusAccepted || mustDecodeJSON[indexResponse](t, resp.Body).Added != 2, "index failed")
	mustIf(t, mustDecodeJSON[Stats](t, doHTTP(t, http.MethodGet, srv.URL+"/stats", "", "test").Body).Docs != 2, "stats != 2")
	qr := mustDecodeJSON[queryResponse](t, doHTTP(t, http.MethodPost, srv.URL+"/query", `{"text":"alpha bravo","k":1}`, "test").Body)
	mustIf(t, len(qr.Hits) != 1 || qr.Hits[0].Chunk.DocID != "a", "hits = %+v", qr.Hits)
	del := doHTTP(t, http.MethodDelete, srv.URL+"/doc/a", "", "test")
	_ = del.Body.Close()
	mustIf(t, del.StatusCode != http.StatusNoContent || mustDecodeJSON[Stats](t, doHTTP(t, http.MethodGet, srv.URL+"/stats", "", "test").Body).Docs != 1, "delete failed")
}

func TestHTTPRejectsMalformedBody(t *testing.T) {
	srv := newTestServer(t)
	for path, body := range map[string]string{"/index": "not json", "/query": `{"text":"   "}`} {
		r := doHTTP(t, http.MethodPost, srv.URL+path, body, "test")
		_ = r.Body.Close()
		mustIf(t, r.StatusCode != http.StatusBadRequest, "%s status = %d", path, r.StatusCode)
	}
}

func TestHTTPDeleteWithoutID(t *testing.T) {
	r := doHTTP(t, http.MethodDelete, newTestServer(t).URL+"/doc", "", "test")
	_ = r.Body.Close()
	mustIf(t, r.StatusCode != http.StatusBadRequest, "status = %d", r.StatusCode)
}

func TestPluginPrefixAndIdentity(t *testing.T) {
	idx := openStubIndex(t, 32)
	p := NewPlugin(idx)
	mustIf(t, p.Name() != "semantic" || p.Index() != idx || NewPlugin(idx).WithPrefix("/semantic").prefix != "/semantic" || NewPlugin(idx).WithPrefix("").prefix != "/semantic", "plugin mismatch")
}

func TestHandler_RejectsBearerWhenNoTokenConfigured(t *testing.T) {
	assertStatsCode(t, Handler(errIndex{}), "Bearer anything-at-all", http.StatusUnauthorized)
}

func TestHandler_DeleteFailsClosedWithoutToken(t *testing.T) {
	req := httptest.NewRequest(http.MethodDelete, "/doc/x", nil)
	req.Header.Set("Authorization", "Bearer whatever")
	req.SetPathValue("id", "x")
	rec := httptest.NewRecorder()
	Handler(errIndex{}).ServeHTTP(rec, req)
	mustLogIf(t, rec.Code != http.StatusUnauthorized, "status %d", rec.Code)
}

func TestHandler_WrongBearerTokenRejected(t *testing.T) {
	assertStatsCode(t, Handler(errIndex{}, WithAuthToken("secret")), "Bearer wrong", http.StatusUnauthorized)
}

func TestHandler_CorrectBearerTokenAccepted(t *testing.T) {
	assertStatsCode(t, Handler(errIndex{}, WithAuthToken("secret")), "Bearer secret", http.StatusOK)
}

func TestHandler_InsecureOptInServesWithoutToken(t *testing.T) {
	assertStatsCode(t, Handler(errIndex{}, WithInsecureDisabledAuth()), "", http.StatusOK)
}

func TestHandler_EmptyBearerWithNoTokenRefused(t *testing.T) {
	assertStatsCode(t, Handler(errIndex{}), "Bearer ", http.StatusUnauthorized)
}

func TestHTTPStats_RequiresAuthentication(t *testing.T) {
	assertStatsCode(t, Handler(errIndex{}), "", http.StatusUnauthorized)
}

func TestHTTPDelete_RequiresAuthentication(t *testing.T) {
	req := httptest.NewRequest(http.MethodDelete, "/doc/a", nil)
	req.SetPathValue("id", "a")
	rec := httptest.NewRecorder()
	Handler(errIndex{}).ServeHTTP(rec, req)
	mustIf(t, rec.Code != http.StatusUnauthorized, "status %d", rec.Code)
}

func TestPlugin_UnconfiguredMountsFailClosed(t *testing.T) {
	srv := newPluginServer(t, "", framework.WithConfig(framework.AppConfig{Name: "sem-auth-test"}))
	resp := doHTTP(t, http.MethodGet, srv.URL+"/semantic/stats", "", "anything")
	_ = resp.Body.Close()
	mustIf(t, resp.StatusCode != http.StatusUnauthorized, "status %d", resp.StatusCode)
}

func TestPlugin_WithAuthTokenVerifiesCredential(t *testing.T) {
	srv := newPluginServer(t, "s3cr3t", framework.WithConfig(framework.AppConfig{Name: "sem-auth-test2"}))
	for bearer, want := range map[string]int{"s3cr3t": http.StatusOK, "wrong": http.StatusUnauthorized, "": http.StatusUnauthorized} {
		resp := doHTTP(t, http.MethodGet, srv.URL+"/semantic/stats", "", bearer)
		_ = resp.Body.Close()
		mustIf(t, resp.StatusCode != want, "bearer %q = %d, want %d", bearer, resp.StatusCode, want)
	}
}

func TestIndexRouteRefusesBadDocument(t *testing.T) {
	ck := fnChunker(func(Document) ([]Chunk, error) { return nil, errors.New("chunker internals: offset 17 in shard 4") })
	h := Handler(openTestIndex(t, Options{Embedder: NewStubEmbedder(4), Chunker: ck}), WithInsecureDisabledAuth())
	for body, reason := range map[string]string{
		`{"documents":[{"id":"x","text":"anything"}]}`: "document_unchunkable",
		`{"documents":[{"id":"","text":"anything"}]}`:  "doc_id_is_required",
	} {
		rec := serveReq(h, http.MethodPost, "/index", body, "application/json", "")
		mustLogIf(t, rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"reason":"`+reason+`"`) || strings.Contains(rec.Body.String(), "shard"), "%s -> %d %s", body, rec.Code, rec.Body)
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
		mustLogIf(t, rec.Code != http.StatusInternalServerError, "%s %s = %d", c.method, c.path, rec.Code)
		for _, s := range c.secrets {
			mustLogIf(t, strings.Contains(rec.Body.String(), s), "leaked %q", s)
		}
	}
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

func TestHTTPAuthRunsBeforeBodyAndMediaChecks(t *testing.T) {
	oversize := `{"text":"` + strings.Repeat("A", 2<<20) + `"}`
	for _, h := range []http.Handler{Handler(errIndex{}), Handler(errIndex{}, WithAuthToken("secret"))} {
		for _, path := range []string{"/index", "/query"} {
			for _, tc := range [][2]string{{"text/plain", `{"x":1}`}, {"", `{"x":1}`}, {"application/json", oversize}} {
				mustLogIf(t, serveReq(h, http.MethodPost, path, tc[1], tc[0], "").Code != http.StatusUnauthorized, "pre-auth failed %s %s", path, tc[0])
			}
		}
	}
}

func TestHTTPRejectsOversizedBody(t *testing.T) {
	for path, body := range map[string]string{
		"/index": `{"documents":[{"id":"a","text":"` + strings.Repeat("A", 2<<20) + `"}]}`,
		"/query": `{"text":"` + strings.Repeat("Q", 2<<20) + `","k":1}`,
	} {
		mustLogIf(t, serveOpen(errIndex{}, http.MethodPost, path, body).Code != http.StatusRequestEntityTooLarge, "POST %s != 413", path)
	}
}

func TestHTTPInvalidJSONDoesNotEchoDecoderInternals(t *testing.T) {
	for path, body := range map[string]string{"/index": `{"documents":[`, "/query": `{"text":`} {
		rec := serveOpen(errIndex{}, http.MethodPost, path, body)
		var env struct{ Reason string }
		err := json.Unmarshal(rec.Body.Bytes(), &env)
		mustLogIf(t, rec.Code != http.StatusBadRequest || err != nil || env.Reason != i18n.ReasonInvalidJSONBody.Code() || strings.Contains(rec.Body.String(), "invalid JSON:"), "%s -> %d %q", path, rec.Code, rec.Body)
	}
}

func TestRejectsDuplicateAndFoldedJSONKeys(t *testing.T) {
	for _, tc := range [][3]string{
		{"index dup", "/index", `{"documents":[{"id":"a","text":"alpha"}],"documents":[{"id":"b","text":"beta"}]}`},
		{"index folded", "/index", `{"Documents":[{"id":"a","text":"alpha"}],"documents":[{"id":"b","text":"beta"}]}`},
		{"query dup", "/query", `{"text":"alpha","text":"omega"}`},
		{"query folded", "/query", `{"Text":"alpha","text":"omega"}`},
	} {
		t.Run(tc[0], func(t *testing.T) {
			rec := serveReq(Handler(errIndex{}, WithAuthToken("red-token")), http.MethodPost, tc[1], tc[2], "application/json", "Bearer red-token")
			mustLogIf(t, rec.Code != http.StatusBadRequest, "%s = %d", tc[1], rec.Code)
		})
	}
}

func TestHTTPDelete_UnstorableIDNeverReachesIndex(t *testing.T) {
	idx := &removeRecorder{}
	h := Handler(idx, WithAuthToken("test"))
	for _, target := range []string{"/doc/a%FFb", "/doc?id=a%00b"} {
		mustLogIf(t, serveReq(h, http.MethodDelete, target, "", "", "Bearer test").Code != http.StatusNoContent, "DELETE %s != 204", target)
	}
	mustLogIf(t, len(idx.removed) != 0, "removed = %q", idx.removed)
}

func TestHTTPIndex_RejectsOversizedChunkedBody(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/index", bytes.NewBufferString(`{"documents":[{"id":"a","text":"`+strings.Repeat("A", 2<<20)+`"}]}`))
	req.ContentLength = -1
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	Handler(errIndex{}, WithInsecureDisabledAuth()).ServeHTTP(rec, req)
	mustIf(t, rec.Code != http.StatusRequestEntityTooLarge, "status = %d", rec.Code)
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
		mustLogIf(t, rec.Code != c.want || rec.Header().Get("Cache-Control") != "no-store", "%s %s: %d cc=%q", c.method, c.path, rec.Code, rec.Header().Get("Cache-Control"))
	}
}

func TestHTTPIndex_AcceptsPlusJSONAndUsesErrorBody(t *testing.T) {
	h := Handler(openStubIndex(t, 16), WithInsecureDisabledAuth())
	mustIf(t, serveReq(h, http.MethodPost, "/index", `{"documents":[{"id":"a","text":"alpha"}]}`, "application/merge-patch+json; charset=utf-8", "").Code != http.StatusAccepted, "+json rejected")
	bad := serveReq(h, http.MethodPost, "/index", `{"documents":[]}`, "application/json", "")
	mustIf(t, bad.Code != http.StatusBadRequest, "status = %d", bad.Code)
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
	}{{"Handler", "", Handler(idx, WithAuthToken("s3cr3t"))}, {"Plugin", "/semantic", app.Router()}} {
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
	mustIf(t, locked == nil, "%s: never 429", name)
	mustLogIf(t, locked.Header().Get("Retry-After") == "" || locked.Header().Get("Cache-Control") != "no-store", "%s: headers bad", name)
	mustLogIf(t, doSemanticReq(h, http.MethodGet, prefix+"/stats", attacker, "", "s3cr3t").Code != http.StatusTooManyRequests, "%s: locked peer accepted", name)
	for range 20 {
		mustIf(t, doSemanticReq(h, http.MethodGet, prefix+"/stats", "198.51.100.77:5555", "", "s3cr3t").Code != http.StatusOK, "%s: valid caller blocked", name)
	}
	for i := range 25 {
		if doSemanticReq(h, http.MethodGet, prefix+"/stats", fmt.Sprintf("[2001:db8:abcd:1::%x]:44321", i+1), "", "wrong-guess").Code == http.StatusTooManyRequests {
			return
		}
	}
	t.Errorf("%s: rotating IPv6 /64 bypassed limit", name)
}

func TestBearerAuthFailuresKeyOnClientBehindListedProxy(t *testing.T) {
	app := framework.NewApp(framework.WithoutDefaultMiddleware(), framework.WithConfig(framework.AppConfig{TrustedProxies: []string{"10.0.0.1"}}))
	app.RegisterPlugin(NewPlugin(openStubIndex(t, 16)).WithAuthToken("s3cr3t"))
	mustNoErr(t, app.InitPlugins())
	h, proxy, locked := app.Router(), "10.0.0.1:40000", false
	for range 25 {
		if doSemanticReq(h, http.MethodGet, "/semantic/stats", proxy, "203.0.113.10", "wrong-guess").Code == http.StatusTooManyRequests {
			locked = true
			break
		}
	}
	mustIf(t, !locked || doSemanticReq(h, http.MethodGet, "/semantic/stats", proxy, "198.51.100.77", "s3cr3t").Code != http.StatusOK, "proxy rate limit failed")
}

func mustHTTPIndexAndQuery(t *testing.T, srv *httptest.Server, indexBody, queryBody string) queryResponse {
	t.Helper()
	r := doHTTP(t, http.MethodPost, srv.URL+"/index", indexBody, "test")
	_ = r.Body.Close()
	mustIf(t, r.StatusCode != http.StatusAccepted, "index = %d", r.StatusCode)
	qr := doHTTP(t, http.MethodPost, srv.URL+"/query", queryBody, "test")
	mustIf(t, qr.StatusCode != http.StatusOK, "query = %d", qr.StatusCode)
	return mustDecodeJSON[queryResponse](t, qr.Body)
}

func TestZeroVectorScoresFinite(t *testing.T) {
	eachHTTPStore(t, 2, func(t *testing.T, srv *httptest.Server) {
		out := mustHTTPIndexAndQuery(t, srv, `{"documents":[{"id":"d","text":"!!!"}]}`, `{"text":"needle","k":1}`)
		mustIf(t, len(out.Hits) != 1 || out.Hits[0].Score != 0, "hits = %+v", out.Hits)
	})
}

func TestWriteJSONEncodeFailureIs500(t *testing.T) {
	rec := httptest.NewRecorder()
	writeJSON(rec, httptest.NewRequest(http.MethodGet, "/", nil), http.StatusOK, map[string]float64{"score": math.NaN()})
	mustIf(t, rec.Code != http.StatusInternalServerError, "status = %d", rec.Code)
	assertErrorEnvelope(t, rec.Body.Bytes(), http.StatusInternalServerError)
}

func TestMetaMatchKeepsLargeIntegers(t *testing.T) {
	eachHTTPStore(t, 16, func(t *testing.T, srv *httptest.Server) {
		out := mustHTTPIndexAndQuery(t, srv,
			`{"documents":[{"id":"a","text":"needle","metadata":{"tenant":9007199254740993}},{"id":"b","text":"needle","metadata":{"tenant":9007199254740992}}]}`,
			`{"text":"needle","k":10,"filter":{"meta_match":{"tenant":9007199254740993}}}`)
		mustIf(t, !slices.Equal(hitDocIDs(out.Hits), []string{"a"}), "hits = %v", hitDocIDs(out.Hits))
	})
}

// --- Ollama embedder tests ---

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
	vecs := must(e.Embed(bg, []string{"alpha", "bravo", "charlie"}))(t)
	mustIf(t, len(vecs) != 3 || e.Dim() != 64 || e.Name() != "ollama:test-model", "len=%d dim=%d name=%q", len(vecs), e.Dim(), e.Name())
	for i, v := range vecs {
		var sumsq float64
		for _, x := range v {
			sumsq += float64(x) * float64(x)
		}
		mustIf(t, len(v) != 64 || sumsq < 0.99 || sumsq > 1.01, "vec %d dim=%d sumsq=%f", i, len(v), sumsq)
	}
}

func TestOllamaEmbedderPropagatesServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"model 'missing' not found, try pulling it first"}`)
	}))
	defer srv.Close()
	_, err := NewOllamaEmbedder(OllamaConfig{BaseURL: srv.URL, Model: "missing"}).Embed(bg, []string{"x"})
	mustIf(t, err == nil || !strings.Contains(err.Error(), "pulling it first"), "err = %v", err)
}

func TestOllamaEmbedderUnreachableServer(t *testing.T) {
	_, err := NewOllamaEmbedder(OllamaConfig{BaseURL: "http://127.0.0.1:1"}).Embed(bg, []string{"x"})
	mustIf(t, err == nil || !strings.Contains(err.Error(), "ollama serve"), "err = %v", err)
}

func TestOllamaEmbedderIntegratesWithIndex(t *testing.T) {
	idx := openTestIndex(t, Options{Embedder: NewOllamaEmbedder(OllamaConfig{BaseURL: fakeOllamaServer(t, 64).URL, Model: "test-model"}), Keyword: NewMemoryKeyword()})
	addDocs(t, idx, doc("a", "the cache battery provides redis and memory backends"), doc("b", "the auth battery provides sessions and JWTs"))
	hits := mustQueryHits(t, idx, Query{Text: "cache battery", K: 2, Hybrid: true})
	mustIf(t, len(hits) == 0 || hits[0].Chunk.DocID != "a", "hits = %+v", hits)
}

func TestOllamaEmbedderProbe(t *testing.T) {
	e := NewOllamaEmbedder(OllamaConfig{BaseURL: fakeOllamaServer(t, 32).URL})
	mustNoErr(t, e.Probe(bg))
	mustIf(t, e.Dim() != 32, "Dim = %d", e.Dim())
}

func TestOllamaEmbedderFallsBackToOldSingleEmbeddingShape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ollamaRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		vecs, _ := NewStubEmbedder(16).Embed(r.Context(), req.Input)
		_ = json.NewEncoder(w).Encode(ollamaResponse{Embedding: vecs[0]})
	}))
	defer srv.Close()
	vecs := must(NewOllamaEmbedder(OllamaConfig{BaseURL: srv.URL}).Embed(bg, []string{"hello"}))(t)
	mustIf(t, len(vecs) != 1 || len(vecs[0]) != 16, "vecs = %+v", vecs)
}

func TestOllamaEmbedder_DimRaceFree(t *testing.T) {
	e, done := NewOllamaEmbedder(OllamaConfig{BaseURL: fakeOllamaServer(t, 32).URL, Model: "test-model"}), make(chan struct{})
	go func() {
		for range 50 {
			_ = e.Dim()
		}
		close(done)
	}()
	for range 50 {
		_ = must(e.Embed(bg, []string{"x"}))(t)
	}
	<-done
	mustIf(t, e.Dim() != 32, "Dim = %d", e.Dim())
}

func TestOllamaRejectsNonSuccessStatusWithValidBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusMultipleChoices)
		_, _ = io.WriteString(w, `{"embeddings":[[1,2]]}`)
	}))
	defer srv.Close()
	_, err := NewOllamaEmbedder(OllamaConfig{BaseURL: srv.URL}).Embed(t.Context(), []string{"hello"})
	mustFail(t, err, "HTTP 300 accepted")
}

// --- Erase & Security tests ---

func indexFiles(t *testing.T, dir string) []byte {
	t.Helper()
	var out []byte
	for _, name := range []string{"store.snap", "store.wal"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		out = append(out, b...)
	}
	return out
}

func eraseApp(t *testing.T) *framework.App {
	return framework.NewApp(framework.WithDB(sqltest.OpenMemory(t)))
}

func storeResult(rep framework.EraseReport, name string) (framework.EraseTableResult, bool) {
	for _, r := range rep.Stores {
		if r.Name == name {
			return r, true
		}
	}
	return framework.EraseTableResult{}, false
}

func storeRegistered(name string) bool {
	return slices.ContainsFunc(datexport.AllStoreErasers(), func(e datexport.StoreEraser) bool { return e.Name == name })
}

func docOwners(t *testing.T, idx Index) []string {
	t.Helper()
	var got []string
	for _, h := range mustQueryHits(t, idx, Query{Text: "diary", K: 10}) {
		got = append(got, h.Chunk.DocID+":"+h.Chunk.Owner)
	}
	slices.Sort(got)
	return slices.Compact(got)
}

func TestEraseRewritesIndexFiles(t *testing.T) {
	dir := t.TempDir()
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Path: dir})
	addDocs(t, idx, Document{ID: "v1", Text: "victim snapshot diary", Owner: "victim"}, Document{ID: "b1", Text: "bystander diary", Owner: "bystander"})
	mustNoErr(t, idx.Snapshot())
	addDocs(t, idx, Document{ID: "v2", Text: "victim wal diary", Owner: "victim"})
	app := eraseApp(t)
	dry := must(app.EraseUserData(bg, "victim", framework.WithEraseDryRun()))(t)
	mustIf(t, !bytes.Contains(indexFiles(t, dir), []byte("victim wal diary")), "dry run modified files")
	rep := must(app.EraseUserData(bg, "victim"))(t)
	files := indexFiles(t, dir)
	for _, s := range []string{"victim snapshot diary", "victim wal diary"} {
		mustLogIf(t, bytes.Contains(files, []byte(s)), "still holds %q", s)
	}
	mustLogIf(t, !bytes.Contains(files, []byte("bystander diary")) || !slices.Equal(docOwners(t, idx), []string{"b1:bystander"}), "post-erase mismatch")
	got, ok := storeResult(rep, "semantic:"+dir)
	want, _ := storeResult(dry, "semantic:"+dir)
	mustLogIf(t, !ok || got.RowsAffected != 2 || want.RowsAffected != 2, "rep=%+v dry=%+v", rep.Stores, dry.Stores)
}

func TestEraseReachesMemoryIndex(t *testing.T) {
	idx := openStubIndex(t, 16, Document{ID: "v1", Text: "victim diary", Owner: "victim"}, Document{ID: "b1", Text: "bystander diary", Owner: "bystander"})
	name := idx.(*index).eraseName
	mustIf(t, !storeRegistered(name), "not registered")
	rep := must(eraseApp(t).EraseUserData(bg, "victim"))(t)
	got, ok := storeResult(rep, name)
	mustLogIf(t, !slices.Equal(docOwners(t, idx), []string{"b1:bystander"}) || !ok || got.RowsAffected != 1, "erase failed")
	mustNoErr(t, idx.Close())
	mustLogIf(t, storeRegistered(name), "still registered after Close")
}

func TestIndexSkipsEraserItCannotRun(t *testing.T) {
	for _, st := range []Store{sharedFlat{NewFlatStore(16, "stub")}, listlessStore{NewFlatStore(16, "stub")}} {
		mustLogIf(t, openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Store: st}).(*index).eraseName != "", "registered eraser for %T", st)
	}
}

func TestReadOnlyIndexRegistersNoEraser(t *testing.T) {
	dir := t.TempDir()
	mustNoErr(t, must(Open(Options{Embedder: NewStubEmbedder(16), Path: dir}))(t).Close())
	_ = openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Path: dir, ReadOnly: true})
	mustLogIf(t, storeRegistered("semantic:"+dir), "read-only registered eraser")
}

func TestClosedIndexLeavesErasure(t *testing.T) {
	dir := t.TempDir()
	idx := must(Open(Options{Embedder: NewStubEmbedder(16), Path: dir}))(t)
	mustIf(t, !storeRegistered("semantic:"+dir), "eraser missing")
	mustNoErr(t, idx.Close())
	mustLogIf(t, storeRegistered("semantic:"+dir), "eraser remained after Close")
}

func TestEraseFinishesPendingReplace(t *testing.T) {
	dir, fails := t.TempDir(), 0
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(16), Path: dir, Keyword: newFlakyKeyword(&fails)})
	addDocs(t, idx, Document{ID: "d", Text: "victim first diary", Owner: "victim"})
	fails = 1
	mustFail(t, idx.Add(bg, Document{ID: "d", Text: "victim second diary", Owner: "victim"}), "expected fail")
	ix := idx.(*index)
	mustIf(t, must(ix.eraseOwner(bg, "victim", true))(t) != 1 || must(ix.eraseOwner(bg, "victim", false))(t) != 1, "erase count != 1")
	mustLogIf(t, idx.Stats().Docs != 0, "Docs != 0")
	files := indexFiles(t, dir)
	for _, s := range []string{"victim first diary", "victim second diary"} {
		mustLogIf(t, bytes.Contains(files, []byte(s)), "files still hold %q", s)
	}
}

func TestEraseRemovesPgVectorChunks(t *testing.T) {
	db := openPgVector(t)
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(8), Store: newPgStoreCfg(t, db, PgVectorConfig{Dim: 8, Model: "test", Table: "note_chunks"})})
	addDocs(t, idx, Document{ID: "v1", Text: "diary of the victim", Owner: "victim"}, Document{ID: "b1", Text: "diary of the bystander", Owner: "bystander"}, doc("n1", "diary help page"))
	mustIf(t, !slices.Equal(docOwners(t, idx), []string{"b1:bystander", "n1:", "v1:victim"}), "before: %v", docOwners(t, idx))
	_ = must(framework.NewApp(framework.WithDB(db)).EraseUserData(bg, "victim"))(t)
	mustLogIf(t, !slices.Equal(docOwners(t, idx), []string{"b1:bystander", "n1:"}), "after: %v", docOwners(t, idx))
}

func TestPgVectorAddsOwnerColumn(t *testing.T) {
	db := openPgVector(t)
	if _, err := db.Exec(`CREATE EXTENSION IF NOT EXISTS vector`); err != nil {
		t.Skipf("pgvector unavailable: %v", err)
	}
	_ = must(db.Exec(`CREATE TABLE embed_chunks (id TEXT PRIMARY KEY, doc_id TEXT NOT NULL, source TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT '', text TEXT NOT NULL DEFAULT '', offset_start INTEGER NOT NULL DEFAULT 0, offset_end INTEGER NOT NULL DEFAULT 0, meta JSONB NOT NULL DEFAULT '{}', embedding vector(8) NOT NULL)`))(t)
	mustNoErr(t, newPgStoreCfg(t, db, PgVectorConfig{Dim: 8, Model: "test"}).EnsureSchema(bg))
	_, err := db.Exec(`SELECT owner FROM embed_chunks`)
	mustLogIf(t, err != nil, "owner column missing: %v", err)
}

func TestFlatStoreKeepsOwner(t *testing.T) {
	dir := t.TempDir()
	idx := must(Open(Options{Embedder: NewStubEmbedder(8), Path: dir}))(t)
	addDocs(t, idx, Document{ID: "v1", Text: "diary", Owner: "victim"})
	mustNoErr(t, idx.Snapshot())
	_ = idx.Close()
	mustLogIf(t, !slices.Equal(docOwners(t, openTestIndex(t, Options{Embedder: NewStubEmbedder(8), Path: dir})), []string{"v1:victim"}), "owner lost")
}

func TestKeywordCopyKeepsOwner(t *testing.T) {
	rec := &ownerRecorder{Backend: search.NewMemory()}
	addDocs(t, openTestIndex(t, Options{Embedder: NewStubEmbedder(4), Keyword: WrapSearchBackend(rec)}), Document{ID: "v1", Text: "diary", Owner: "victim"})
	mustIf(t, len(rec.docs) == 0, "no keyword docs")
	for _, d := range rec.docs {
		mustLogIf(t, d.Owner != "victim", "owner = %q", d.Owner)
	}
}

func TestSemanticRedMetaPanicScrubbed(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	_ = NewWatcher(nil, WatchOptions{MetadataFunc: func(string) map[string]any { panic("boom \x1b]0;pwned \u202e and \u009bCSI") }}).safeMetadata("/tmp/red-probe.md")
	got := sink.Get("panic")
	mustIf(t, got == "", "panic not logged")
	for _, bad := range []string{"\x1b", "\u202e", "\u009b"} {
		mustLogIf(t, strings.Contains(got, bad), "unscrubbed %q", bad)
	}
	mustLogIf(t, !strings.Contains(got, "boom") || !strings.Contains(got, "pwned"), "text lost: %q", got)
}

func TestQueryMetaMatchHugeExponentIsCheap(t *testing.T) {
	idx, docs := openStubIndex(t, 16), make([]Document, 2000)
	for i := range docs {
		docs[i] = Document{ID: fmt.Sprint("d", i), Text: "hello world", Metadata: map[string]any{"n": json.Number("1e131000")}}
	}
	addDocs(t, idx, docs...)
	h, start := Handler(idx, WithInsecureDisabledAuth()), time.Now()
	for body, want := range map[string]int{
		`{"text":"hello","filter":{"meta_match":{"n":1e999999}}}`:  http.StatusBadRequest,
		`{"text":"hello","filter":{"meta_match":{"n":1e-999999}}}`: http.StatusBadRequest,
		`{"text":"hello","filter":{"meta_match":{"n":1e131071}}}`:  http.StatusOK,
		`{"text":"hello","filter":{"meta_match":{"n":7}}}`:         http.StatusOK,
	} {
		mustLogIf(t, serveReq(h, http.MethodPost, "/query", body, "application/json", "").Code != want, "%s want %d", body, want)
	}
	mustIf(t, time.Since(start) > 5*time.Second, "too slow: %v", time.Since(start))
}

func TestMetaMatchNumbersCompareByValue(t *testing.T) {
	c := Chunk{Metadata: map[string]any{"n": json.Number("50.0e-1"), "z": 0, "big": json.Number("9007199254740993")}}
	for _, tc := range []struct {
		key  string
		want any
		ok   bool
	}{
		{"n", 5, true}, {"n", json.Number("0.5e1"), true}, {"n", json.Number("-5"), false}, {"n", 5.5, false},
		{"z", json.Number("-0.00e7"), true}, {"z", 1, false},
		{"big", json.Number("9007199254740993"), true}, {"big", json.Number("9007199254740992"), false},
		{"n", json.Number("1e99999999999999999999"), false},
	} {
		mustLogIf(t, chunkMatches(&c, Filter{MetaMatch: map[string]any{tc.key: tc.want}}) != tc.ok, "%s=%v", tc.key, tc.want)
	}
}

func TestFlatStoreCandidatesHonorsCancel(t *testing.T) {
	s := NewFlatStore(2, "m")
	mustNoErr(t, s.Add(bg, []Chunk{{ID: "a", DocID: "a", Vec: []float32{1, 0}}}))
	ctx, cancel := context.WithCancel(bg)
	cancel()
	_, err := s.Candidates(ctx, []float32{1, 0}, Filter{}, 5)
	mustIf(t, !errors.Is(err, context.Canceled), "err = %v", err)
}

func TestQueryCallerFaultsAnswer400(t *testing.T) {
	idx := openStubIndex(t, 16, doc("a", "hello world"))
	h := Handler(idx, WithInsecureDisabledAuth())
	for _, body := range []string{
		`{"text":"hello","mmr_lambda":2}`, `{"text":"hello","rerank":true}`,
		`{"text":"hel\u0000lo"}`, `{"text":"hello","filter":{"source":"a\u0000"}}`,
		`{"text":"hello","filter":{"kind":"a\u0000"}}`, `{"text":"hello","filter":{"meta_match":{"k":"a\u0000"}}}`,
		`{"text":"hello","filter":{"meta_match":{"k":1e200000}}}`,
	} {
		rec := serveReq(h, http.MethodPost, "/query", body, "application/json", "")
		mustLogIf(t, rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"query_invalid"`), "%s -> %d %s", body, rec.Code, rec.Body)
	}
	var invalid *InvalidQueryError
	_, err := idx.Query(bg, Query{Text: "x", MMRLambda: 2})
	mustIf(t, !errors.As(err, &invalid), "err = %v", err)
}

func TestQueryRecoversBackendPanics(t *testing.T) {
	stub := NewStubEmbedder(16)
	emb := fnEmbedder{name: stub.Name(), dim: 16, fn: func(ctx context.Context, texts []string) ([][]float32, error) {
		if len(texts) == 1 && texts[0] == "boom" {
			panic("embedder boom")
		}
		return stub.Embed(ctx, texts)
	}}
	idx := openTestIndex(t, Options{Embedder: emb, Reranker: fnReranker(func(context.Context, string, []Hit) ([]Hit, error) { panic("reranker boom") })})
	addDocs(t, idx, doc("a", "hello world"))
	for _, q := range []Query{{Text: "boom"}, {Text: "hello", Rerank: true}} {
		hits, err := idx.Query(bg, q)
		mustLogIf(t, err == nil || !strings.Contains(err.Error(), "panicked") || hits != nil, "Query(%+v) = %v, %v", q, hits, err)
	}
}

func TestWatcherSkipsDirectoryDeletedMidWalk(t *testing.T) {
	root := t.TempDir()
	mustNoErr(t, os.MkdirAll(filepath.Join(root, "zdir"), 0o755))
	mustWrite(t, filepath.Join(root, "a.txt"), "alpha")
	mustWrite(t, filepath.Join(root, "zdir", "b.txt"), "beta")
	idx := openStubIndex(t, 16)
	w := NewWatcher(idx, WatchOptions{PollInterval: -1, MetadataFunc: func(string) map[string]any { _ = os.RemoveAll(filepath.Join(root, "zdir")); return nil }})
	mustNoErr(t, w.ScanOnce(bg, root))
	mustIf(t, idx.Stats().Docs != 1, "docs = %d", idx.Stats().Docs)
	mustFail(t, w.ScanOnce(bg, filepath.Join(root, "missing")), "missing root succeeded")
}

func TestMMRFullDiversityPrefersDistinct(t *testing.T) {
	got := mmr([]float32{1, 0}, []Hit{{Chunk: Chunk{ID: "a", Vec: []float32{1, 0}}}, {Chunk: Chunk{ID: "dup", Vec: []float32{1, 0}}}, {Chunk: Chunk{ID: "b", Vec: []float32{0, 1}}}}, 1, 2)
	mustIf(t, len(got) != 2 || got[1].Chunk.ID != "b", "%v", got)
}

func TestMMRAccountsForNegativeSimilarity(t *testing.T) {
	got := mmr([]float32{1, 0}, []Hit{{Chunk: Chunk{ID: "a", Vec: []float32{1, 0}}}, {Chunk: Chunk{ID: "orthogonal", Vec: []float32{0, 1}}}, {Chunk: Chunk{ID: "opposite", Vec: []float32{-1, 0}}}}, 0.9, 2)
	mustIf(t, len(got) != 2 || got[1].Chunk.ID != "opposite", "%v", got)
}

func TestQueryRejectsInvalidMMRLambda(t *testing.T) {
	idx := openStubIndex(t, 8)
	for _, v := range []float64{math.NaN(), math.Inf(1), -0.1, 1.1} {
		_, err := idx.Query(bg, Query{Text: "q", MMRLambda: v})
		mustLogIf(t, err == nil, "accepted %v", v)
	}
}

func TestKeywordDuplicateTermsDoNotChangeRank(t *testing.T) {
	m := NewMemoryKeyword()
	mustNoErr(t, m.Index(bg, "a", "alpha"))
	mustNoErr(t, m.Index(bg, "b", "beta"))
	one, _ := m.Search(bg, "alpha beta", 2)
	two, _ := m.Search(bg, "alpha beta beta", 2)
	mustIf(t, !slices.Equal(one, two), "%v != %v", one, two)
}

func TestOllamaRejectsInconsistentDimensions(t *testing.T) {
	for _, e := range []*OllamaEmbedder{scopeOllama(`{"embeddings":[[1],[1,0]]}`, 0), scopeOllama(`{"embeddings":[[1],[1]]}`, 2)} {
		_, err := e.Embed(bg, []string{"a", "b"})
		mustFail(t, err, "accepted incompatible dims")
	}
}

func TestOllamaRejectsEmptyEmbeddings(t *testing.T) {
	_, err := scopeOllama(`{"embeddings":[[]]}`, 0).Embed(bg, []string{"a"})
	mustFail(t, err, "accepted empty embedding")
}

func TestOllamaResponseCapDetectsExtraBytes(t *testing.T) {
	_, err := scopeOllama(`{"embeddings":[[1]]}`+strings.Repeat(" ", 10<<20), 0).Embed(bg, []string{"a"})
	mustFail(t, err, "extra bytes discarded")
}

func TestKeywordTermCapHandlesUnicodeWhitespace(t *testing.T) {
	mustIf(t, len(strings.Fields(boundedKeywordText(strings.Repeat("x\u2003", 80)))) > 64, "bypassed cap")
}

func TestKeywordTermCapCountsTokens(t *testing.T) {
	parts := make([]string, 1000)
	for i := range parts {
		parts[i] = fmt.Sprintf("a%d", i)
	}
	mustIf(t, len(keywordTokens(boundedKeywordText(strings.Join(parts, ",")))) > maxKeywordQueryTerms, "exceeded cap")
}

func TestSearchAdapterContainsSearchPanic(t *testing.T) {
	defer func() { mustIf(t, recover() != nil, "panic escaped") }()
	_, err := WrapSearchBackend(scopePanicBackend{}).Search(bg, "q", 1)
	mustFail(t, err, "expected error")
}

func TestMemoryKeywordHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(bg)
	cancel()
	m := NewMemoryKeyword()
	_, err := m.Search(ctx, "x", 1)
	mustLogIf(t, !errors.Is(m.Index(ctx, "a", "x"), context.Canceled) || !errors.Is(m.Delete(ctx, "a"), context.Canceled) || !errors.Is(err, context.Canceled), "not canceled")
}

func TestQueryClampsK(t *testing.T) {
	idx := openStubIndex(t, 64, doc("a", "alpha bravo charlie"), doc("b", "delta echo foxtrot"))
	for _, k := range []int{1_000_000_000, 1 << 30, 100_000_000} {
		mustIf(t, candidateWidth(k) > maxQueryK*4 || len(mustQueryHits(t, idx, Query{Text: "alpha", K: k})) > 2, "k=%d not clamped", k)
	}
	mustIf(t, len(mustQueryHits(t, idx, Query{Text: "alpha", K: 1})) != 1, "k=1 != 1")
}

func TestCandidatesCapBoundedByCorpus(t *testing.T) {
	s := NewFlatStore(4, "stub")
	mustNoErr(t, s.Add(bg, []Chunk{{ID: "c1", DocID: "a", Vec: []float32{1, 0, 0, 0}}, {ID: "c2", DocID: "b", Vec: []float32{0, 1, 0, 0}}}))
	mustIf(t, len(must(s.Candidates(bg, []float32{1, 0, 0, 0}, Filter{}, 1<<30))(t)) > 2, "exceeded corpus")
}

func minChunkDuration(t *testing.T, ck Chunker, n int) time.Duration {
	t.Helper()
	d, best := doc("t", strings.Repeat("a", n)), time.Duration(1<<63-1)
	for range 3 {
		start := time.Now()
		_ = mustChunk(t, ck, d)
		best = min(best, time.Since(start))
	}
	return best
}

func TestChunkLinearTime(t *testing.T) {
	ck, d := NewFixedWindow(512, 64), doc("off", strings.Repeat("héllo ", 2000))
	for i, c := range mustChunk(t, ck, d) {
		mustIf(t, c.Offset[0] < 0 || c.Offset[1] > len(d.Text) || c.Offset[0] > c.Offset[1] || d.Text[c.Offset[0]:c.Offset[1]] != c.Text, "chunk %d bad offsets %v", i, c.Offset)
	}
	const base = 200_000
	t1, t2 := minChunkDuration(t, ck, base), minChunkDuration(t, ck, base*4)
	mustIf(t, t2 > t1*8 && t2 > 50*time.Millisecond, "quadratic: %v vs %v", t2, t1)
}

func TestHybridKeywordQueryTermsBounded(t *testing.T) {
	var mu sync.Mutex
	var texts []string
	kw := &hookKeyword{MemoryKeyword: NewMemoryKeyword(), onSearch: func(_ context.Context, text string, _ int) ([]KeywordHit, error) {
		mu.Lock()
		texts = append(texts, text)
		mu.Unlock()
		return nil, nil
	}}
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(32), Keyword: kw})
	addDocs(t, idx, doc("a", "alpha bravo charlie delta"))
	var b strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&b, "tok%d ", i)
	}
	_ = mustQueryHits(t, idx, Query{Text: b.String(), K: 5, Hybrid: true})
	mu.Lock()
	defer mu.Unlock()
	mustIf(t, len(texts) != 1 || len(strings.Fields(texts[0])) > 64, "texts=%d tokens=%d", len(texts), len(strings.Fields(texts[0])))
}

func TestHybridFilterHoldsOnKeywordLeg(t *testing.T) {
	idx := openTestIndex(t, Options{Embedder: NewStubEmbedder(32), Keyword: NewMemoryKeyword()})
	addDocs(t, idx, Document{ID: "in-scope", Source: "public", Text: "garnet syndicate ledger"}, Document{ID: "out-of-scope", Source: "private", Text: "garnet syndicate ledger"})
	docs := hitDocIDs(mustQueryHits(t, idx, Query{Text: "garnet", K: 10, Hybrid: true, Filter: Filter{Source: "public"}}))
	mustLogIf(t, !slices.Contains(docs, "in-scope") || slices.Contains(docs, "out-of-scope"), "docs = %v", docs)
}

func TestIndexRouteRefusesUnstorableText(t *testing.T) {
	idx := openStubIndex(t, 4)
	h := Handler(idx, WithInsecureDisabledAuth())
	for name, d := range map[string]string{
		"id": `{"id":"a\u0000b","text":"ok"}`, "text": `{"id":"a","text":"a\u0000b"}`,
		"source": `{"id":"a","text":"ok","source":"a\u0000b"}`, "owner": `{"id":"a","text":"ok","owner":"a\u0000b"}`,
		"metadata": `{"id":"a","text":"ok","metadata":{"tag":"a\u0000b"}}`, "kind": `{"id":"a","text":"ok","metadata":{"kind":"a\u0000b"}}`,
		"nested map": `{"id":"a","text":"ok","metadata":{"nested":{"tag":"a\u0000b"}}}`, "nested slice": `{"id":"a","text":"ok","metadata":{"nested":[{"tag":"a\u0000b"}]}}`,
		"metadata key": `{"id":"a","text":"ok","metadata":{"a\u0000b":"ok"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := serveReq(h, http.MethodPost, "/index", `{"documents":[`+d+`]}`, "application/json", "")
			mustIf(t, rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"reason":"document_invalid_text"`) || idx.Stats().Chunks != 0, "%d %s", rec.Code, rec.Body)
		})
	}
	addDocs(t, idx, Document{ID: "valid", Text: "café\n東京", Metadata: map[string]any{"tags": []any{"go", 42, nil}}})
}

func assertInvalidTextRefusal(t *testing.T, err error, wantField string) {
	t.Helper()
	var refusal *InvalidDocumentTextError
	mustIf(t, !errors.As(err, &refusal) || refusal.Field != wantField, "err = %v, want %s", err, wantField)
}

func TestAddRefusesUnstorableText(t *testing.T) {
	idx := openStubIndex(t, 4)
	for _, bad := range []string{"a\x00b", "a\xffb", "\xed\xa0\x80"} {
		for _, tc := range []struct {
			field string
			d     Document
		}{
			{"id", doc(bad, "ok")}, {"text", doc("a", bad)},
			{"source", Document{ID: "a", Text: "ok", Source: bad}}, {"owner", Document{ID: "a", Text: "ok", Owner: bad}},
			{"metadata", Document{ID: "a", Text: "ok", Metadata: map[string]any{"nested": json.RawMessage(`"` + strings.ReplaceAll(bad, "\x00", `\u0000`) + `"`)}}},
		} {
			assertInvalidTextRefusal(t, idx.Add(bg, doc("valid", "ok"), tc.d), tc.field)
			mustIf(t, idx.Stats().Chunks != 0, "partial batch stored")
		}
	}
}

func TestIndexOwnedRefusesUnstorableText(t *testing.T) {
	backend := &ownerRecorder{Backend: search.NewMemory()}
	adapter := WrapSearchBackend(backend).(OwnedKeywordBackend)
	for _, bad := range []string{"a\x00b", "a\xffb", "\xed\xa0\x80"} {
		for _, v := range [][3]string{{bad, "owner", "ok"}, {"a", bad, "ok"}, {"a", "owner", bad}} {
			var refusal *InvalidDocumentTextError
			err := adapter.IndexOwned(bg, v[0], v[1], v[2])
			mustIf(t, !errors.As(err, &refusal) || len(backend.docs) != 0, "IndexOwned(%q) = %v", v, err)
		}
	}
}

func TestAddRefusesMarshaledMetadataNUL(t *testing.T) {
	idx := openStubIndex(t, 4)
	for _, raw := range []string{`{"tag":"a\u0000b"}`, `{"a\u0000b":"ok"}`, `["a\u0000b"]`, "\"a\xffb\""} {
		assertInvalidTextRefusal(t, idx.Add(bg, Document{ID: "a", Text: "ok", Metadata: map[string]any{"nested": json.RawMessage(raw)}}), "metadata")
	}
	addDocs(t, idx, Document{ID: "a", Text: "ok", Metadata: map[string]any{"nested": json.RawMessage(`{"tag":"a\\u0000b"}`)}})
}

func checkMetadataStoredJSONCase(t *testing.T, idx Index, name string, metadata map[string]any, refused, encoding bool) {
	t.Helper()
	err := idx.Add(bg, Document{ID: name, Text: "ok", Metadata: metadata})
	var invalid *InvalidDocumentTextError
	if encoding {
		mustIf(t, err == nil || errors.As(err, &invalid) || !strings.Contains(err.Error(), "metadata cannot be encoded as JSON"), "err=%v", err)
		return
	}
	if refused {
		assertInvalidTextRefusal(t, err, "metadata")
		return
	}
	mustNoErr(t, err)
}

func TestAddMetadataMatchesStoredJSON(t *testing.T) {
	idx, raw := openStubIndex(t, 4), func(s string) map[string]any { return map[string]any{"raw": json.RawMessage(s)} }
	for _, tc := range []struct {
		name              string
		metadata          map[string]any
		refused, encoding bool
	}{
		{"huge_number_and_nul", raw(`{"number":1e400,"text":"a\u0000b"}`), true, false},
		{"huge_number", raw(`{"number":1e400}`), false, false},
		{"omitted_field", map[string]any{"value": struct {
			Hidden  string `json:"-"`
			Visible string `json:"visible"`
		}{Hidden: "a\x00b", Visible: "ok"}}, false, false},
		{"encoding_failure", map[string]any{"value": make(chan int)}, true, true},
		{"nan_is_encoding_failure", map[string]any{"value": math.NaN()}, true, true},
		{"lone_high_surrogate", raw(`"\ud800"`), true, false},
		{"lone_low_surrogate", raw(`{"k":"a\udc00b"}`), true, false},
		{"high_then_text", raw(`"\ud800x"`), true, false},
		{"high_then_high", raw(`"\ud800\ud800"`), true, false},
		{"surrogate_key", raw(`{"\udfff":1}`), true, false},
		{"surrogate_pair", raw(`"\ud83d\ude00"`), false, false},
		{"escaped_backslash_u", raw(`"\\ud800"`), false, false},
		{"normalized_utf8", map[string]any{"value": "a\xffb"}, false, false},
		{"raw_kind_utf8", map[string]any{"kind": "a\xffb"}, true, false},
		{"raw_kind_nul", map[string]any{"kind": "a\x00b"}, true, false},
		{"valid_kind", map[string]any{"kind": "guide"}, false, false},
		{"duplicate_key_nul_first", raw(`{"x":"\u0000","x":"clean"}`), true, false},
		{"duplicate_key_nul_last", raw(`{"x":"clean","x":"\u0000"}`), true, false},
		{"nested_duplicate_key_nul", raw(`[{"x":"\u0000","x":"clean"}]`), true, false},
		{"duplicate_key_clean", raw(`{"x":"first","x":"clean"}`), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) { checkMetadataStoredJSONCase(t, idx, tc.name, tc.metadata, tc.refused, tc.encoding) })
	}
}

func TestIndexRouteRefusesOutOfRangeNumber(t *testing.T) {
	idx := openStubIndex(t, 4)
	rec := serveOpen(idx, http.MethodPost, "/index", `{"documents":[{"id":"a","text":"ok","metadata":{"n":1e200000}}]}`)
	mustIf(t, rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"reason":"document_metadata_number_out_of_range"`) || idx.Stats().Chunks != 0, "%d %s", rec.Code, rec.Body)
}

func TestAddRefusesNumbersJSONBCannotHold(t *testing.T) {
	idx := openStubIndex(t, 4)
	for _, tc := range []struct {
		number  string
		refused bool
	}{
		{"1e400", false}, {"1e131071", false}, {"9.99e131071", false}, {"-1e131071", false},
		{"1e-16383", false}, {"1.5e-16382", false}, {"0e200000", false}, {"12.5", false},
		{"1e131072", true}, {"1e200000", true}, {"-1e131072", true}, {"0.5e131073", true},
		{"1e-16384", true}, {"1.5e-16383", true}, {"0.0000e-20000", true},
		{"1e99999999999999999999", true}, {"0e-99999999999999999999", true},
		{"0e1073741823", false}, {"0e1073741824", true},
	} {
		err := idx.Add(bg, Document{ID: "n", Text: "ok", Metadata: map[string]any{"raw": json.RawMessage(`{"n":` + tc.number + `}`)}})
		var outOfRange *MetadataNumberRangeError
		mustLogIf(t, errors.As(err, &outOfRange) != tc.refused || (!tc.refused && err != nil), "%s: %v", tc.number, err)
	}
}

func TestAddValidatesOnlyLastDocumentPerID(t *testing.T) {
	idx := openStubIndex(t, 4)
	addDocs(t, idx, doc("same", "superseded\x00"), doc("same", "kept"))
	mustIf(t, idx.Stats().Docs != 1, "docs=%d", idx.Stats().Docs)
}

func seedLegacyChunks(t *testing.T, mode, dir string, emb Embedder, chunks []Chunk) {
	t.Helper()
	if mode == "snapshot" {
		s := NewFlatStore(4, emb.Name())
		mustNoErr(t, s.Add(bg, chunks))
		mustNoErr(t, s.Snapshot(filepath.Join(dir, "store.snap")))
		return
	}
	idx := must(Open(Options{Embedder: emb, Path: dir}))(t)
	mustNoErr(t, idx.(*index).wal.append(walEntry{Op: walOpAdd, Chunks: chunks, Model: emb.Name()}))
	crash(idx)
}

func TestOpenKeepsLegacyTextOutOfKeywordIndex(t *testing.T) {
	for _, mode := range []string{"snapshot", "wal"} {
		t.Run(mode, func(t *testing.T) {
			dir, emb := t.TempDir(), NewStubEmbedder(4)
			seedLegacyChunks(t, mode, dir, emb, []Chunk{
				{ID: "bad:0", DocID: "bad", Text: "old\x00text", Vec: []float32{1, 0, 0, 0}},
				{ID: "good:0", DocID: "good", Text: "clean", Vec: []float32{0, 1, 0, 0}},
			})
			logs, backend := captureSlog(t), &ownerRecorder{Backend: search.NewMemory()}
			idx := openTestIndex(t, Options{Embedder: emb, Path: dir, Keyword: WrapSearchBackend(backend)})
			mustIf(t, idx.Stats().Docs != 2 || len(backend.docs) == 0 || slices.ContainsFunc(backend.docs, func(d search.Document) bool { return d.ID == "bad:0" }), "legacy reopen failed")
			mustIf(t, !strings.Contains(logs.String(), "skipped stored chunk") || !strings.Contains(logs.String(), "document text"), "missing warning: %s", logs.String())
			mustFail(t, idx.Add(bg, doc("new", "live\x00text")), "live invalid text accepted")
		})
	}
}

func TestOpenKeepsLegacyTextInMemoryKeyword(t *testing.T) {
	dir, emb := t.TempDir(), NewStubEmbedder(4)
	seedLegacyChunks(t, "snapshot", dir, emb, []Chunk{{ID: "bad:0", DocID: "bad", Text: "legacy\x00zebra", Vec: []float32{1, 0, 0, 0}}})
	kw := NewMemoryKeyword()
	_ = openTestIndex(t, Options{Embedder: emb, Path: dir, Keyword: kw})
	hits := must(kw.Search(bg, "zebra", 5))(t)
	mustIf(t, len(hits) != 1 || hits[0].ChunkID != "bad:0", "hits=%v", hits)
}

func TestAddRefusesNonStringKind(t *testing.T) {
	idx := openStubIndex(t, 4)
	for _, kind := range []any{5, true, json.RawMessage(`"go"`), nil} {
		assertInvalidTextRefusal(t, idx.Add(bg, Document{ID: "a", Text: "ok", Metadata: map[string]any{"kind": kind}}), "metadata")
	}
	addDocs(t, idx, Document{ID: "a", Text: "ok", Metadata: map[string]any{"kind": "go"}})
}
