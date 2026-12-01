package crud

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/internal/credheader"
)

func TestRedispatchCarriesEveryCredentialHeader(t *testing.T) {
	for _, name := range credheader.Names() {
		orig := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		orig.Header.Add(name, "")
		orig.Header.Add(name, "secret")
		ctx := mcp.WithRequest(context.Background(), orig)
		if !carriesRedispatchCredential(ctx) {
			t.Errorf("%s: the re-dispatch does not see the credential", name)
		}
		var got []string
		router := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Values(name)
			w.WriteHeader(http.StatusOK)
		})
		if _, err := runToolRequest(ctx, router, http.MethodGet, "/x", nil); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0] != "secret" {
			t.Errorf("%s: the re-dispatched request carries %q, want the one non-empty value", name, got)
		}
	}
	empty := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	empty.Header.Set("X-Other", "v")
	if carriesRedispatchCredential(mcp.WithRequest(context.Background(), empty)) {
		t.Error("a request with no credential header counts as credentialed")
	}
}
