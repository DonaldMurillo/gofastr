package sqlite

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/internal/secretpat"
)

func TestDefaultRedactorIsTheSharedList(t *testing.T) {
	for _, in := range []string{
		"key AKIAABCDEFGHIJKLMNOP here",                                         // nosecret: fake fixture
		"gho_" + strings.Repeat("b", 30) + " and sk-" + strings.Repeat("e", 20), // nosecret: fake fixture
		"export ZAI_API_KEY='" + strings.Repeat("f", 12) + "'",                  // nosecret: fake fixture
		"-----BEGIN RSA PRIVATE KEY-----\nMIIx\n-----END RSA PRIVATE KEY-----",  // nosecret: fake fixture
		"nothing secret",
	} {
		if got, want := (DefaultRedactor{}).Redact(in), secretpat.Redact(in, secretpat.Secrets, nil); got != want {
			t.Errorf("DefaultRedactor.Redact(%q) = %q, the shared list gives %q", in, got, want)
		}
	}
}
