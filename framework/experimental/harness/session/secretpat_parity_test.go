package session

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/internal/secretpat"
)

// The maintainer export redacts every shape the store redacts on write,
// through the same list, before its own e-mail and hex patterns.
func TestDeepPassCoversEveryOnWritePattern(t *testing.T) {
	if len(deepPatterns) < len(secretpat.Secrets) {
		t.Fatalf("deep pass has %d patterns, fewer than the %d on-write ones", len(deepPatterns), len(secretpat.Secrets))
	}
	for i, p := range secretpat.Secrets {
		if deepPatterns[i].Re != p.Re || deepPatterns[i].Kind != p.Kind {
			t.Errorf("deep pattern %d is %s, not the shared %s", i, deepPatterns[i].Kind, p.Kind)
		}
	}
	for _, secret := range []string{
		"gho_" + strings.Repeat("b", 30),         // nosecret: fake fixture
		"sk-" + strings.Repeat("e", 20),          // nosecret: fake fixture
		"ZAI_API_KEY=" + strings.Repeat("f", 12), // nosecret: fake fixture
	} {
		if out, _ := deepRedact("x " + secret); strings.Contains(out, secret) {
			t.Errorf("maintainer export kept an on-write secret: %q", out)
		}
	}
}
