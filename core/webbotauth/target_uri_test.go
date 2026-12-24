package webbotauth

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

// An agent signs the address it asked for. Behind a proxy that ends TLS the verifier rebuilt that address with http,
// and it dropped a "?" with nothing after it, so a correct signature over @target-uri was refused.
func TestTargetURIIsTheAddressTheAgentAskedFor(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	x := base64.RawURLEncoding.EncodeToString(pub)
	res, _ := directoryServer(t, "bot.example", fmt.Sprintf(`{"keys":[{"kty":"OKP","crv":"Ed25519","x":%q,"use":"sig"}]}`, x))
	now := time.Unix(1735689600, 0)
	ver := testVerifier(res, now, false)

	for _, tc := range []struct {
		name, peer, proto, host, path, signed string
		want                                  Outcome
	}{
		{"direct", "203.0.113.9:4000", "", "app.example", "/orders", "http://app.example/orders", OutcomeVerified},
		{"trusted proxy ends TLS", "10.0.0.1:4000", "https", "app.example", "/orders", "https://app.example/orders", OutcomeVerified},
		{"trusted proxy keeps the port", "10.0.0.1:4000", "https", "app.example:443", "/orders", "https://app.example/orders", OutcomeVerified},
		{"trusted proxy passes on plain http", "10.0.0.1:4000", "http", "app.example", "/orders", "https://app.example/orders", OutcomeInvalid},
		{"untrusted peer claims TLS", "203.0.113.9:4000", "https", "app.example", "/orders", "https://app.example/orders", OutcomeInvalid},
		{"bare question mark", "203.0.113.9:4000", "", "app.example", "/orders?", "http://app.example/orders?", OutcomeVerified},
		{"bare question mark not signed", "203.0.113.9:4000", "", "app.example", "/orders?", "http://app.example/orders", OutcomeInvalid},
	} {
		params := fmt.Sprintf(`("@target-uri" "signature-agent";key="sig1");created=%d;expires=%d;keyid=%q;alg="ed25519";tag="web-bot-auth"`,
			now.Unix(), now.Unix()+60, okpThumbprint("Ed25519", "OKP", x))
		base := "\"@target-uri\": " + tc.signed + "\n\"signature-agent\";key=\"sig1\": \"https://bot.example\"\n\"@signature-params\": " + params
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		r.Host, r.RemoteAddr = tc.host, tc.peer
		r.Header.Set("X-Forwarded-Proto", tc.proto)
		r.Header.Set("Signature-Agent", `sig1="https://bot.example"`)
		r.Header.Set("Signature-Input", "sig1="+params)
		r.Header.Set("Signature", "sig1=:"+base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(base)))+":")
		r = r.WithContext(clientip.WithTrusted(r.Context(), clientip.MustParseProxies("test", []string{"10.0.0.0/8"})))
		if got := ver.VerifyRequest(r); got.Outcome != tc.want {
			t.Errorf("%s: signed %s: %s (%s), want %s", tc.name, tc.signed, got.Outcome, got.Reason, tc.want)
		}
	}
}
