package secretpat

import (
	"strings"
	"testing"
)

// samples holds one fake secret per pattern, in Secrets order.
var samples = []string{
	"AKIAABCDEFGHIJKLMNOP",                                                 // nosecret: fake fixture
	"ASIAABCDEFGHIJKLMNOP",                                                 // nosecret: fake fixture
	"ghp_" + strings.Repeat("a", 36),                                       // nosecret: fake fixture
	"gho_" + strings.Repeat("b", 30),                                       // nosecret: fake fixture
	"github_pat_" + strings.Repeat("c", 60),                                // nosecret: fake fixture
	"Bearer " + strings.Repeat("d", 24),                                    // nosecret: fake fixture
	"-----BEGIN RSA PRIVATE KEY-----\nMIIx\n-----END RSA PRIVATE KEY-----", // nosecret: fake fixture
	"-----BEGIN EC PRIVATE KEY-----",                                       // nosecret: fake fixture
	"eyJhbGciOiJI.eyJzdWIiOiIx.c2lnbmF0dXJl",                               // nosecret: fake fixture
	"sk-ant-" + strings.Repeat("e", 20),                                    // nosecret: fake fixture
	"ZAI_API_KEY=" + strings.Repeat("f", 12),                               // nosecret: fake fixture
}

func TestEverySecretPatternRedactsItsSample(t *testing.T) {
	if len(samples) != len(Secrets) {
		t.Fatalf("%d samples for %d patterns", len(samples), len(Secrets))
	}
	for i, p := range Secrets {
		var hits []string
		out := Redact("x "+samples[i]+" y", Secrets[i:i+1], func(k string) { hits = append(hits, k) })
		if !strings.Contains(out, "«redacted:"+p.Kind+"»") || len(hits) != 1 || hits[0] != p.Kind {
			t.Errorf("%s: Redact(%q) = %q, hits %v", p.Kind, samples[i], out, hits)
		}
		if out := Redact(samples[i], Secrets, nil); strings.Contains(out, samples[i]) {
			t.Errorf("%s: the full list left %q in %q", p.Kind, samples[i], out)
		}
	}
}
