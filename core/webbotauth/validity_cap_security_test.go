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
)

// A signature is a bearer credential for every request it covers until
// its own expires, so a captured one replays for as long as the signer
// chose. The verifier caps expires - created at DefaultMaxValidity. The
// draft's E.2.1 vector signs a 100-year window, so the default refuses
// it and a verifier configured past that window accepts it.
func TestSignatureValidityWindowCapped(t *testing.T) {
	v := loadVector[wbaVector](t, "testdata/wba-e.2.1-ed25519-dictionary.json")
	now := time.Unix(1735689600+30, 0) // 30 s after created, inside expires

	run := func(opts ...Option) Result {
		res, _ := directoryServer(t, v.DirectoryHost, v.DirectoryBody)
		ver := New(false, nil, opts...)
		ver.resolver = res
		ver.now = func() time.Time { return now }
		r := v.Request.toHTTPRequest(t)
		r.Header.Set("Signature-Input", v.SignatureInput)
		r.Header.Set("Signature", v.SignatureLabel+"=:"+v.Signature+":")
		return ver.VerifyRequest(r)
	}

	if got := run(); got.Outcome != OutcomeInvalid {
		t.Fatalf("100-year window under the default cap: outcome %s (%s), want invalid", got.Outcome, got.Reason)
	}
	if got := run(WithMaxValidity(150 * 365 * 24 * time.Hour)); got.Outcome != OutcomeVerified {
		t.Fatalf("window within a configured cap: outcome %s (%s), want verified", got.Outcome, got.Reason)
	}
}

func TestWithMaxValidityRefusesNegative(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("negative MaxValidity accepted")
		}
	}()
	New(false, nil, WithMaxValidity(-time.Second))
}

// Property: signatures covering @authority or @target-uri fail on a hostless
// request (RFC 9421 §2.2.3), and expires <= created is refused even inside
// the clock-skew allowance.
func TestHostlessAndInvertedWindowRefused(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	x := base64.RawURLEncoding.EncodeToString(pub)
	thumb := okpThumbprint("Ed25519", "OKP", x)
	dirBody := fmt.Sprintf(`{"keys":[{"kty":"OKP","crv":"Ed25519","x":%q,"use":"sig"}]}`, x)
	now := time.Unix(1735689600, 0)

	signAndVerify := func(host, covered, sigParams string) Result {
		res, _ := directoryServer(t, "bot.example", dirBody)
		ver := New(false, nil)
		ver.resolver = res
		ver.now = func() time.Time { return now }

		r := httptest.NewRequest(http.MethodGet, "/orders", nil)
		r.Host = host
		r.Header.Set("Signature-Agent", `sig1="https://bot.example"`)
		r.Header.Set("Signature-Input", fmt.Sprintf("sig1=(%s);%s", covered, sigParams))

		base := ""
		switch covered {
		case `"@authority" "signature-agent";key="sig1"`:
			base = fmt.Sprintf("\"@authority\": %s\n\"signature-agent\";key=\"sig1\": \"https://bot.example\"\n\"@signature-params\": (%s);%s",
				host, covered, sigParams)
		case `"@target-uri" "signature-agent";key="sig1"`:
			base = fmt.Sprintf("\"@target-uri\": http://%s/orders\n\"signature-agent\";key=\"sig1\": \"https://bot.example\"\n\"@signature-params\": (%s);%s",
				host, covered, sigParams)
		}
		sig := ed25519.Sign(priv, []byte(base))
		r.Header.Set("Signature", "sig1=:"+base64.StdEncoding.EncodeToString(sig)+":")
		return ver.VerifyRequest(r)
	}

	validParams := fmt.Sprintf(`created=%d;expires=%d;keyid=%q;alg="ed25519";tag="web-bot-auth"`,
		now.Unix(), now.Unix()+60, thumb)
	if got := signAndVerify("app.example", `"@authority" "signature-agent";key="sig1"`, validParams); got.Outcome != OutcomeVerified {
		t.Fatalf("control failed: %s (%s)", got.Outcome, got.Reason)
	}
	for _, covered := range []string{
		`"@authority" "signature-agent";key="sig1"`,
		`"@target-uri" "signature-agent";key="sig1"`,
	} {
		if got := signAndVerify("", covered, validParams); got.Outcome == OutcomeVerified {
			t.Errorf("hostless request covering %s verified with empty authority", covered)
		}
	}
	for _, tc := range []struct {
		name             string
		created, expires int64
	}{
		{"expires before created", now.Unix() + 45, now.Unix() + 15},
		{"expires equals created", now.Unix() + 15, now.Unix() + 15},
	} {
		p := fmt.Sprintf(`created=%d;expires=%d;keyid=%q;alg="ed25519";tag="web-bot-auth"`,
			tc.created, tc.expires, thumb)
		if got := signAndVerify("app.example", `"@authority" "signature-agent";key="sig1"`, p); got.Outcome == OutcomeVerified {
			t.Errorf("%s verified (created=%d expires=%d now=%d)", tc.name, tc.created, tc.expires, now.Unix())
		}
	}
}
