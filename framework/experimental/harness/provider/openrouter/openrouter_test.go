package openrouter

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider/providertest"
)

func TestChatRequestShape(t *testing.T) {
	url, got := providertest.CaptureChatServer(t, "Authorization", "HTTP-Referer", "X-Title")
	req := &provider.Request{Model: "m", System: "sys", Messages: []provider.Message{{Role: provider.RoleUser, Content: []control.ContentBlock{{Type: "text", Text: "hello world"}}}}}
	ch, err := (&Provider{APIKey: "sk-test", BaseURL: url, Referer: "https://example.test", Title: "t"}).Chat(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	if got.Headers["Authorization"] != "Bearer sk-test" || got.Headers["HTTP-Referer"] == "" || got.Headers["X-Title"] == "" {
		t.Errorf("headers = %v", got.Headers)
	}
	providertest.AssertChatRequestBody(t, got.Body)
}
func TestChatStreamingParse(t *testing.T) {
	providertest.AssertStreamingParse(t, func(baseURL string) provider.Provider { return &Provider{APIKey: "sk-test", BaseURL: baseURL} })
}
func TestChatHTTPError401(t *testing.T) {
	providertest.AssertChatHTTPError401(t, func(baseURL string) provider.Provider { return &Provider{APIKey: "bad", BaseURL: baseURL} }, "openrouter")
}
func TestModelsSendsTheBearerKey(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()
	if _, err := (&Provider{APIKey: "sk-test", BaseURL: srv.URL}).Models(context.Background()); err != nil || auth != "Bearer sk-test" {
		t.Fatalf("err=%v auth=%q", err, auth)
	}
}
func redirectSinkServer(t *testing.T, route, sinkBody string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/sink", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/sink", func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); fmt.Fprint(w, sinkBody) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &hits
}
func TestModelsRefusesRedirect(t *testing.T) {
	srv, hits := redirectSinkServer(t, "/models", `{"data":[]}`)
	if _, err := (&Provider{APIKey: "sk-or-red-redirect", BaseURL: srv.URL}).Models(context.Background()); err == nil || hits.Load() != 0 { // not-a-secret: test fixture
		t.Errorf("redirect followed: err=%v hits=%d", err, hits.Load())
	}
}
func TestChatRefusesRedirect(t *testing.T) {
	srv, hits := redirectSinkServer(t, "/chat/completions", "data: [DONE]\n\n")
	ch, err := (&Provider{APIKey: "sk-or-red-redirect", BaseURL: srv.URL}).Chat(context.Background(), &provider.Request{Model: "m"}) // not-a-secret: test fixture
	if err == nil {
		for range ch {
		}
	}
	if err == nil || hits.Load() != 0 {
		t.Errorf("redirect followed: err=%v hits=%d", err, hits.Load())
	}
}
func TestModelsCatalogDecodeIsBounded(t *testing.T) {
	body := `{"data":[{"id":"pad","name":"` + strings.Repeat("N", 2<<20) + `"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
	defer srv.Close()
	if ms, err := (&Provider{APIKey: "sk-or-red-body", BaseURL: srv.URL}).Models(context.Background()); err == nil { // not-a-secret: test fixture
		t.Fatalf("decoded unbounded 2 MiB catalog (%d models)", len(ms))
	}
}
func TestSweepModelsCatalog(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, `{"data":[{"id":"a/b","name":"B","context_length":1000,"pricing":{"prompt":"0.000003","completion":"bad"},"top_provider":{"max_completion_tokens":50}}]}`)
	}))
	defer srv.Close()
	p := &Provider{APIKey: "k", BaseURL: srv.URL}
	ms, err := p.Models(context.Background())
	if err != nil || len(ms) != 1 || ms[0].Pricing.InputPerMTok < 2.999 || ms[0].Pricing.InputPerMTok > 3.001 || ms[0].Pricing.OutputPerMTok != 0 || ms[0].MaxOutput != 50 {
		t.Fatalf("models = %+v, err=%v", ms, err)
	}
	ms[0].ID = "mutated"
	again, err := p.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	again[0].ID = "mutated"
	if again, _ = p.Models(context.Background()); hits.Load() != 1 || again[0].ID != "a/b" {
		t.Fatalf("hits=%d id=%q", hits.Load(), again[0].ID)
	}
}
func TestSweepModelsRefusesFoldedKeys(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"data":[],"Data":[{"id":"smuggled"}]}`) }))
	defer srv.Close()
	if ms, err := (&Provider{APIKey: "k", BaseURL: srv.URL}).Models(context.Background()); err == nil {
		t.Fatalf("accepted folded key: %+v", ms)
	}
}
func TestSweepModelsErrorPreviewIsScrubbed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(403)
		_, _ = w.Write([]byte("no\x1b[2K\rFORGED"))
	}))
	defer srv.Close()
	if _, err := (&Provider{APIKey: "k", BaseURL: srv.URL}).Models(context.Background()); err == nil || strings.ContainsAny(err.Error(), "\x1b\r") || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("err = %v", err)
	}
}
