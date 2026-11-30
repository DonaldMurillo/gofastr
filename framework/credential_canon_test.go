package framework

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/internal/credheader"
)

func TestFrameworkSitesReadTheCredentialCanon(t *testing.T) {
	if fembed.GrantHeader != credheader.Embed {
		t.Fatalf("fembed.GrantHeader = %q, credheader.Embed = %q", fembed.GrantHeader, credheader.Embed)
	}
	anon := httptest.NewRequest(http.MethodGet, "/", nil)
	anon.Header.Set("X-Other", "v")
	if credentialFingerprint(anon) != "" || len(credentialSnapshot(anon)) != 0 {
		t.Fatal("a request with no credential header was fingerprinted or snapshotted")
	}
	for _, name := range credheader.Names() {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Add(name, "")
		r.Header.Add(name, "secret")
		if credentialFingerprint(r) == "" {
			t.Errorf("%s: credentialFingerprint ignores it", name)
		}
		if got := credentialSnapshot(r).Values(name); len(got) != 1 || got[0] != "secret" {
			t.Errorf("%s: credentialSnapshot carries %q, want the one non-empty value", name, got)
		}
		if !isInProcessCredentialHeader(strings.ToLower(name)) {
			t.Errorf("%s: InProcessHandler does not refuse it", name)
		}
	}
}
