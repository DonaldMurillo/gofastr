package openrouter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestModelsSendsTheBearerKey(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()
	p := &Provider{APIKey: "sk-test", BaseURL: srv.URL}
	if _, err := p.Models(context.Background()); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer sk-test" {
		t.Fatalf("Authorization on /models = %q, want %q", auth, "Bearer sk-test")
	}
}
