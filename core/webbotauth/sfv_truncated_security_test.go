package webbotauth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A dictionary member whose value is missing entirely ("x=") ends the input
// right after the '='. parseMember consumed the '=' and then peeked without
// an eof check, so the parser indexed one past the end and panicked. That is
// reachable from a plain request header, and in observe mode — whose whole
// promise is that a verification bug cannot take an app's traffic down.
func TestParseSFDictionary_TruncatedMemberIsRejected(t *testing.T) {
	for _, in := range []string{
		"x=",
		"x= ",
		"sig1=",
		"a=1, b=",
		"x=;p=1",
		"=",
	} {
		t.Run(in, func(t *testing.T) {
			// A panic here fails the test rather than killing the process,
			// so this stays a red-to-green proof rather than a crash.
			_, err := parseSFDictionary(in)
			if err == nil {
				t.Fatalf("parseSFDictionary(%q) = nil error, want a rejection", in)
			}
		})
	}
}

// The same bytes must not panic when they arrive on the wire. Observe mode
// annotates and logs; it never blocks and it must never take the request
// down either.
func TestVerifyRequest_TruncatedHeadersDoNotPanic(t *testing.T) {
	for _, tc := range []struct{ name, sigInput, sig, agent string }{
		{"signature-input truncated", "x=", "", ""},
		{"signature truncated", `sig1=("@method")`, "sig1=", ""},
		{"agent truncated", `sig1=("@method")`, "sig1=:AAAA:", "sig1="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.sigInput != "" {
				r.Header.Set("Signature-Input", tc.sigInput)
			}
			if tc.sig != "" {
				r.Header.Set("Signature", tc.sig)
			}
			if tc.agent != "" {
				r.Header.Set("Signature-Agent", tc.agent)
			}
			// Any return value is fine: the assertion is that we get one.
			_ = New(false, nil).VerifyRequest(r)
		})
	}
}

// Property: RFC 9651 duplicate dictionary keys and parameters overwrite
// earlier entries (last wins), eliminating first-wins parser differentials
// across Signature, Signature-Input, Signature-Agent and inner-list params.
func TestDuplicateSFKeysLastWins(t *testing.T) {
	v := loadVector[wbaVector](t, "testdata/wba-e.2.1-ed25519-dictionary.json")
	now := time.Unix(1735689600+30, 0)

	run := func(mutate func(r *http.Request)) Result {
		res, _ := directoryServer(t, v.DirectoryHost, v.DirectoryBody)
		ver := New(false, nil, WithMaxValidity(150*365*24*time.Hour))
		ver.resolver = res
		ver.now = func() time.Time { return now }
		r := v.Request.toHTTPRequest(t)
		r.Header.Set("Signature-Input", v.SignatureInput)
		r.Header.Set("Signature", v.SignatureLabel+"=:"+v.Signature+":")
		if mutate != nil {
			mutate(r)
		}
		return ver.VerifyRequest(r)
	}

	if got := run(nil); got.Outcome != OutcomeVerified {
		t.Fatalf("control failed: %s (%s)", got.Outcome, got.Reason)
	}
	if got := run(func(r *http.Request) {
		r.Header.Set("Signature", v.SignatureLabel+"=:"+v.Signature+":, "+v.SignatureLabel+"=:AAAA:")
	}); got.Outcome == OutcomeVerified {
		t.Errorf("duplicate Signature key verified first entry instead of RFC 9651 last-wins")
	}
	if got := run(func(r *http.Request) {
		r.Header.Set("Signature-Input", v.SignatureInput+`, `+v.SignatureLabel+`=("@authority");created=1;expires=2;keyid="bad";tag="web-bot-auth"`)
	}); got.Outcome == OutcomeVerified {
		t.Errorf("duplicate Signature-Input key verified first entry instead of RFC 9651 last-wins")
	}
	if got := run(func(r *http.Request) {
		orig := r.Header.Get("Signature-Agent")
		r.Header.Set("Signature-Agent", orig+`, agent2="https://other.example"`)
	}); got.Outcome == OutcomeVerified {
		t.Errorf("duplicate Signature-Agent key verified first entry instead of RFC 9651 last-wins")
	}
	d, err := parseSFDictionary(`sig1=("@authority");created=100;expires=160;expires=9999999;tag="web-bot-auth";tag="other"`)
	if err != nil {
		t.Fatalf("parseSFDictionary: %v", err)
	}
	params := d.get("sig1").list.params
	if exp, _ := intParam(params, "expires"); exp != 9999999 {
		t.Errorf("duplicate param expires = %d, want RFC 9651 last-wins 9999999", exp)
	}
	if tag, _ := params.get("tag"); tag.str != "other" {
		t.Errorf("duplicate param tag = %q, want RFC 9651 last-wins \"other\"", tag.str)
	}
}
