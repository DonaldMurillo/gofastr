package resources

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider/openrouter"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
)

type partialModelsProvider struct{ provider.Provider }

func (partialModelsProvider) Name() string { return "partial" }
func (partialModelsProvider) Models(context.Context) ([]provider.Model, error) {
	return []provider.Model{{ID: "half-listed"}}, errors.New("listing failed mid-page")
}

func TestListProvidersClearsPartialModelsOnError(t *testing.T) {
	cat := NewCatalog()
	cat.Providers = []provider.Provider{partialModelsProvider{}}
	if out := cat.ListProviders(context.Background()); len(out) != 1 || out[0].Name != "partial" || len(out[0].Models) != 0 {
		t.Fatalf("ListProviders = %+v, want 1 provider with empty models", out)
	}
}

func TestProviderErrRedScrubbed(t *testing.T) {
	const hostile = "pwn\u202eRLO \u009bCSI \x1b]0;injected\x07tail"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			t.Errorf("fetched %q, want /models", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(500)
		_, _ = w.Write([]byte(hostile))
	}))
	defer srv.Close()
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	cat := NewCatalog()
	cat.Providers = []provider.Provider{&openrouter.Provider{BaseURL: srv.URL, APIKey: "k"}}
	if out := cat.ListProviders(context.Background()); len(out) != 1 || out[0].Name != "openrouter" {
		t.Fatalf("ListProviders did not degrade: %+v", out)
	}
	got := sink.Get("error")
	if got == "" || !strings.Contains(got, "500") {
		t.Fatalf("unexpected slog error %q", got)
	}
	for _, bad := range []string{"\u202E", "\u009B", "\x1b"} {
		if strings.Contains(got, bad) {
			t.Errorf("SECURITY: raw peer-response bytes %q reached slog: %q", bad, got)
		}
	}
}
