package embed

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
)

func TestNonceRoundTrip(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	tok, err := MintNonce(testNonceKey, "dash", "user-7", "https://ACME.com/", []string{"read"}, time.Minute, now)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	if !strings.HasPrefix(tok, NoncePrefix) {
		t.Fatalf("nonce %q missing %q prefix", tok, NoncePrefix)
	}
	n, err := VerifyNonce(testNonceKey, tok, now)
	if err != nil {
		t.Fatalf("VerifyNonce: %v", err)
	}
	if n.Surface != "dash" || n.Subject != "user-7" || n.Origin != "https://acme.com" || n.ID == "" {
		t.Fatalf("claims round-tripped wrong: %+v", n)
	}
}

func TestNonceIDsAreUnique(t *testing.T) {
	now := time.Now()
	seen := map[string]bool{}
	for range 200 {
		tok, err := MintNonce(testNonceKey, "dash", "u", "https://acme.com", nil, time.Minute, now)
		if err != nil {
			t.Fatalf("MintNonce: %v", err)
		}
		n, err := VerifyNonce(testNonceKey, tok, now)
		if err != nil {
			t.Fatalf("VerifyNonce: %v", err)
		}
		if seen[n.ID] {
			t.Fatalf("nonce id %q repeated", n.ID)
		}
		seen[n.ID] = true
	}
}

func TestNonceRejectsTamperingAndWrongKey(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	tok, err := MintNonce(testNonceKey, "dash", "user-7", "https://acme.com", []string{"read"}, time.Minute, now)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	if _, err := VerifyNonce([]byte("some-other-key-some-other-key-32"), tok, now); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("wrong key: err = %v, want ErrBadSignature", err)
	}
	body := strings.TrimPrefix(tok, NoncePrefix)
	dot := strings.LastIndexByte(body, '.')
	payload, sig := body[:dot], body[dot+1:]
	flipped := "A" + payload[1:]
	if flipped == payload {
		flipped = "B" + payload[1:]
	}
	if _, err := VerifyNonce(testNonceKey, NoncePrefix+flipped+"."+sig, now); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("tampered payload: err = %v, want ErrBadSignature", err)
	}
	for _, bad := range []string{"", "emb_", "emb_nodot", "emb_a.", "emb_.b", tok[4:], "emg_" + body} {
		if _, err := VerifyNonce(testNonceKey, bad, now); err == nil {
			t.Errorf("VerifyNonce(%q) succeeded, want error", bad)
		}
	}
}

func TestNonceExpires(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	tok, err := MintNonce(testNonceKey, "dash", "u", "https://acme.com", nil, time.Minute, now)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	if _, err := VerifyNonce(testNonceKey, tok, now.Add(59*time.Second)); err != nil {
		t.Fatalf("inside window: %v", err)
	}
	for _, dt := range []time.Duration{time.Minute, 2 * time.Minute} {
		if _, err := VerifyNonce(testNonceKey, tok, now.Add(dt)); !errors.Is(err, ErrExpired) {
			t.Fatalf("+%v: err = %v, want ErrExpired", dt, err)
		}
	}
}

func TestNonceAndGrantAreNotInterchangeable(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	nonceTok, err := MintNonce(testNonceKey, "dash", "u", "https://acme.com", nil, time.Minute, now)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	n, err := VerifyNonce(testNonceKey, nonceTok, now)
	if err != nil {
		t.Fatalf("VerifyNonce: %v", err)
	}
	grantTok, err := MintGrant(testGrantKey, n, time.Hour, now.Add(24*time.Hour), now)
	if err != nil {
		t.Fatalf("MintGrant: %v", err)
	}
	if _, err := VerifyGrant(testGrantKey, nonceTok, now); err == nil {
		t.Error("nonce verified as grant")
	}
	if _, err := VerifyNonce(testNonceKey, grantTok, now); err == nil {
		t.Error("grant verified as nonce")
	}
	shared := []byte("shared-key-shared-key-shared-k32")
	sharedNonce, err := MintNonce(shared, "dash", "u", "https://acme.com", nil, time.Minute, now)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	swapped := GrantPrefix + strings.TrimPrefix(sharedNonce, NoncePrefix)
	if _, err := VerifyGrant(shared, swapped, now); err == nil {
		t.Error("re-prefixing a nonce produced a valid grant under a shared key")
	}
}

func TestGrantRoundTripAndScopes(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	src := Nonce{Surface: "dash", Subject: "u-1", Scopes: []string{"read", "comment"}, Origin: "https://acme.com", ID: "abc"}
	tok, err := MintGrant(testGrantKey, src, time.Hour, now.Add(24*time.Hour), now)
	if err != nil {
		t.Fatalf("MintGrant: %v", err)
	}
	if !strings.HasPrefix(tok, GrantPrefix) {
		t.Fatalf("grant %q missing %q prefix", tok, GrantPrefix)
	}
	g, err := VerifyGrant(testGrantKey, tok, now)
	if err != nil {
		t.Fatalf("VerifyGrant: %v", err)
	}
	if g.Surface != "dash" || g.Subject != "u-1" || g.Origin != "https://acme.com" ||
		!g.HasScope("read") || !g.HasScope("comment") || g.HasScope("admin") {
		t.Fatalf("grant claims wrong: %+v", g)
	}
	if _, err := VerifyGrant(testGrantKey, tok, now.Add(time.Hour)); !errors.Is(err, ErrExpired) {
		t.Fatalf("at expiry: err = %v, want ErrExpired", err)
	}
}

func TestMintRejectsBadOriginAndMissingKey(t *testing.T) {
	now := time.Now()
	if _, err := MintNonce(testNonceKey, "dash", "u", "https://acme.com/dash", nil, time.Minute, now); err == nil {
		t.Error("minting for origin with path succeeded")
	}
	if _, err := MintNonce(nil, "dash", "u", "https://acme.com", nil, time.Minute, now); err == nil {
		t.Error("minting with no key succeeded")
	}
	if _, err := MintGrant(nil, Nonce{Surface: "dash", Origin: "https://acme.com"}, time.Minute, now.Add(time.Hour), now); err == nil {
		t.Error("minting grant with no key succeeded")
	}
}

func TestVerifyNonceRejectsAClaimsWithARequiredFieldMissing(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	base := nonceClaims{
		Surface: "dashboard", Subject: "u-1", Scopes: []string{"read"},
		Origin: "https://acme.com", ID: "nonce-id-abc", Expires: now.Add(time.Minute).Unix(),
	}
	for _, tc := range []struct {
		name  string
		blank func(*nonceClaims)
	}{
		{"empty surface", func(c *nonceClaims) { c.Surface = "" }},
		{"empty id", func(c *nonceClaims) { c.ID = "" }},
		{"empty origin", func(c *nonceClaims) { c.Origin = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := base
			tc.blank(&c)
			tok, err := sign(NoncePrefix, testNonceKey, c)
			if err != nil {
				t.Fatalf("sign: %v", err)
			}
			if _, err := VerifyNonce(testNonceKey, tok, now); !errors.Is(err, ErrMalformed) {
				t.Fatalf("VerifyNonce(%s): err = %v, want ErrMalformed", tc.name, err)
			}
		})
	}
}

func TestMintGrantClampsExpiryToDeadline(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	deadline := now.Add(time.Minute)
	n := Nonce{Surface: "dashboard", Subject: "u-1", Origin: "https://acme.com", Scopes: []string{"read"}}
	tok, err := MintGrant(testGrantKey, n, 15*time.Minute, deadline, now)
	if err != nil {
		t.Fatalf("MintGrant: %v", err)
	}
	g, err := VerifyGrant(testGrantKey, tok, now)
	if err != nil {
		t.Fatalf("VerifyGrant: %v", err)
	}
	if g.Expires.After(deadline) || !g.Deadline.Equal(deadline) {
		t.Fatalf("Expires=%v Deadline=%v, want clamped to %v", g.Expires, g.Deadline, deadline)
	}
}

func TestRefreshRefusesAGrantPastItsDeadline(t *testing.T) {
	h := testHost(t)
	now := time.Now()
	tok, err := sign(GrantPrefix, testGrantKey, grantClaims{
		Surface: "dashboard", Subject: "u-1", Origin: "https://acme.com", Scopes: []string{"read"},
		Expires: now.Add(time.Hour).Unix(), Deadline: now.Add(-time.Second).Unix(),
	})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if _, err := h.Refresh(context.Background(), tok); !errors.Is(err, ErrGrantExhausted) {
		t.Fatalf("Refresh past deadline: err = %v, want ErrGrantExhausted", err)
	}
}

func TestHost_VerifiesGrantFromPreviousKey(t *testing.T) {
	oldKey := []byte("old-grant-key-aaaaaaaaaaaaaaaaaaaaaaaa")
	newKey := []byte("new-grant-key-bbbbbbbbbbbbbbbbbbbbbbbb")
	now := time.Now()
	n := Nonce{Surface: "s", Subject: "u", Origin: "https://example.test", ID: "n1", Expires: now.Add(time.Minute)}
	token, err := MintGrant(oldKey, n, 15*time.Minute, now.Add(12*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	h := &Host{}
	h.SetKeys([]byte("nonce-key-cccccccccccccccccccccccccc"), newKey)
	if _, err := h.verifyGrant(token, now); err == nil {
		t.Fatal("grant verified before previous key was installed")
	}
	h.SetPreviousKeys(nil, [][]byte{oldKey})
	if _, err := h.verifyGrant(token, now); err != nil {
		t.Fatalf("grant from previous key failed: %v", err)
	}
	bogus, err := MintGrant([]byte("unrelated-key-dddddddddddddddddddddddd"), n, time.Minute, now.Add(time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.verifyGrant(bogus, now); err == nil {
		t.Fatal("grant signed by unknown key verified")
	}
}

func TestHost_VerifiesNonceFromPreviousKey(t *testing.T) {
	oldKey := []byte("old-nonce-key-aaaaaaaaaaaaaaaaaaaaaaaa")
	newKey := []byte("new-nonce-key-bbbbbbbbbbbbbbbbbbbbbbbb")
	now := time.Now()
	token, err := MintNonce(oldKey, "s", "u", "https://example.test", nil, time.Minute, now)
	if err != nil {
		t.Fatal(err)
	}
	h := &Host{}
	h.SetKeys(newKey, []byte("grant-key-cccccccccccccccccccccccccc"))
	if _, err := h.verifyNonce(token, now); err == nil {
		t.Fatal("nonce verified before previous key was installed")
	}
	h.SetPreviousKeys([][]byte{oldKey}, nil)
	if _, err := h.verifyNonce(token, now); err != nil {
		t.Fatalf("nonce from previous key failed: %v", err)
	}
}

func TestRefreshKeepsDeadlineAndScopes(t *testing.T) {
	ctx := context.Background()
	wide := testHost(t)
	narrow := testHost(t, func(c *Config) { c.Surfaces[0].Scopes = []string{"read"} })
	res := mustExchange(t, wide, mustMintNonce(t, wide, "dashboard", "u-1", "https://acme.com", nil), "https://acme.com")
	orig, err := narrow.VerifyGrant(ctx, res.Grant)
	if err != nil {
		t.Fatalf("VerifyGrant on narrow host: %v", err)
	}
	next, err := narrow.Refresh(ctx, res.Grant)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	rolled, err := narrow.VerifyGrant(ctx, next.Token)
	if err != nil {
		t.Fatalf("VerifyGrant(refreshed): %v", err)
	}
	if !rolled.Deadline.Equal(orig.Deadline) || !rolled.HasScope("read") || rolled.HasScope("comment") {
		t.Fatalf("rolled=%+v orig.Deadline=%v, want unchanged deadline and [read]", rolled, orig.Deadline)
	}
}

func recheckOriginHost(t *testing.T, src OriginSource, resolvers bool) *Host {
	t.Helper()
	return newSurfaceHost(t, Surface{
		Name: "reports", Screen: testScreen{"/reports"},
		Origins: []string{"https://static.example"}, Scopes: []string{"read", "write"},
	}, func(c *Config) {
		c.OriginSource = src
		if resolvers {
			c.Resolve = func(_ context.Context, s string) (any, error) { return s, nil }
			c.ResolveTenant = func(context.Context, string) (string, error) { return "t-1", nil }
		}
	})
}

func TestRecheckFailsWhenOriginRevoked(t *testing.T) {
	for _, tc := range []struct {
		name, subject string
		resolvers     bool
	}{
		{"with_resolvers", "u-7", true},
		{"without_resolvers", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const customer = "https://shop.acme.example"
			src := &liveSource{origins: map[string]bool{customer: true}}
			h := recheckOriginHost(t, src, tc.resolvers)
			res := mustExchange(t, h, mustMintNonce(t, h, "reports", tc.subject, customer, nil), customer)
			held := captureGrantCtx(t, h, "/__gofastr/sse", res.Grant)

			if _, ok := handler.RecheckPrincipal(held); !ok {
				t.Fatal("RecheckPrincipal failed while origin is allowed")
			}
			src.err = errors.New("origin store down")
			if _, ok := handler.RecheckPrincipal(held); ok {
				t.Fatal("SECURITY: [embed] RecheckPrincipal passed while OriginSource errored")
			}
			src.err = nil
			delete(src.origins, customer)
			if _, ok := handler.RecheckPrincipal(held); ok {
				t.Fatal("SECURITY: [embed] RecheckPrincipal passed after origin was revoked")
			}
		})
	}
}

func TestGrantMiddlewareRefusesForeignOrigin(t *testing.T) {
	h := middlewareHost(t)
	grant := grantFor(t, h)
	send := func(origins ...string) (int, bool) {
		rec, p := serveGrant(h, http.MethodPost, "/api/posts", grant, func(r *http.Request) {
			for _, o := range origins {
				r.Header.Add("Origin", o)
			}
		})
		return rec.Code, p.reached
	}
	if code, reached := send(); code != http.StatusOK || !reached {
		t.Fatalf("absent Origin: status=%d reached=%v, want 200", code, reached)
	}
	if code, reached := send("http://example.com"); code != http.StatusOK || !reached {
		t.Fatalf("same-host Origin: status=%d reached=%v, want 200", code, reached)
	}
	for name, origins := range map[string][]string{
		"foreign":   {"https://evil.example"},
		"null":      {"null"},
		"duplicate": {"http://example.com", "https://evil.example"},
		"framing":   {"https://shop.acme.com"},
	} {
		if code, reached := send(origins...); code != http.StatusForbidden || reached {
			t.Errorf("SECURITY: [embed] %s Origin=%v: status=%d reached=%v, want 403", name, origins, code, reached)
		}
	}
}

func TestGrantHeaderSmugglingRefused(t *testing.T) {
	h := middlewareHost(t)
	grant := grantFor(t, h)
	rec, p := serveProbe(func(next http.Handler) http.Handler {
		return h.Middleware()(h.RequireScope("admin")(next))
	}, http.MethodPost, "/api/posts", "", func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "session", Value: "victim"})
	})
	if rec.Code != http.StatusOK || !p.reached || !p.sawCookie {
		t.Fatalf("ordinary request: status=%d reached=%v cookie=%v", rec.Code, p.reached, p.sawCookie)
	}
	for name, vals := range map[string][]string{
		"empty_then_forged": {"", "forged-grant"},
		"empty_then_valid":  {"", grant},
		"valid_then_forged": {grant, "forged-grant"},
		"two_valid":         {grant, grant},
	} {
		rec, p := serveGrant(h, http.MethodPost, "/api/posts", "", func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: "session", Value: "victim"})
			for _, v := range vals {
				r.Header.Add(GrantHeader, v)
			}
		})
		if rec.Code != http.StatusUnauthorized || p.reached {
			t.Errorf("SECURITY: [embed] Middleware %s: status=%d reached=%v sawCookie=%v, want 401", name, rec.Code, p.reached, p.sawCookie)
		}
	}
	rec, p = serveProbe(h.RequireScope("admin"), http.MethodPost, "/api/posts", "", func(r *http.Request) {
		r.Header.Add(GrantHeader, "")
		r.Header.Add(GrantHeader, grant)
	})
	if rec.Code != http.StatusForbidden || p.reached {
		t.Errorf("SECURITY: [embed] RequireScope leading-empty: status=%d reached=%v, want 403", rec.Code, p.reached)
	}
}

func assertNormalizeMap(t *testing.T, cases map[string]string) {
	t.Helper()
	for in, want := range cases {
		if got, err := NormalizeOrigin(in); err != nil || got != want {
			t.Errorf("NormalizeOrigin(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}
}

func assertNormalizeErrs(t *testing.T, bad []string) {
	t.Helper()
	for _, in := range bad {
		if got, err := NormalizeOrigin(in); err == nil {
			t.Errorf("NormalizeOrigin(%q) = %q, want error", in, got)
		}
	}
}

func TestNormalizeOriginCanonicalizes(t *testing.T) {
	assertNormalizeMap(t, map[string]string{
		"https://acme.com": "https://acme.com", "https://acme.com/": "https://acme.com",
		"https://ACME.com": "https://acme.com", "HTTPS://Acme.Com/": "https://acme.com",
		"https://acme.com:443": "https://acme.com", "http://acme.com:80": "http://acme.com",
		"https://acme.com:8443": "https://acme.com:8443", "http://localhost:3000": "http://localhost:3000",
		"https://[::1]:8443": "https://[::1]:8443", "https://[::1]": "https://[::1]",
	})
}

func TestNormalizeOriginRejectsNonOrigins(t *testing.T) {
	assertNormalizeErrs(t, []string{
		"", "   ", "acme.com", "//acme.com", "ftp://acme.com", "https://",
		"https://*.acme.com", "*", "https://user@acme.com", "https://user:pw@acme.com",
		"https://acme.com/dashboard", "https://acme.com/?a=1", "https://acme.com#frag", "https:acme.com",
	})
}

func TestOriginSetRequiresAtLeastOne(t *testing.T) {
	if _, err := newOriginSet(nil); err == nil {
		t.Fatal("empty allowlist must be an error")
	}
}

func TestOriginSetMatchesNormalized(t *testing.T) {
	s, err := newOriginSet([]string{"https://acme.com/", "https://ACME.com:443", "http://localhost:3000"})
	if err != nil {
		t.Fatalf("newOriginSet: %v", err)
	}
	if got := s.List(); len(got) != 2 {
		t.Fatalf("duplicate spellings must collapse: got %v", got)
	}
	for _, ok := range []string{"https://acme.com", "https://acme.com/", "https://ACME.COM", "http://localhost:3000/"} {
		if !s.Has(ok) {
			t.Errorf("Has(%q) = false, want true", ok)
		}
	}
	for _, no := range []string{"http://acme.com", "https://evil.com", "https://acme.com.evil.com", "https://sub.acme.com", "garbage"} {
		if s.Has(no) {
			t.Errorf("Has(%q) = true, want false", no)
		}
	}
}

func TestNormalizeOriginMatchesBrowserSerialization(t *testing.T) {
	assertNormalizeMap(t, map[string]string{
		"https://[0:0:0:0:0:0:0:1]": "https://[::1]", "https://[::1]": "https://[::1]",
		"https://[0:0:0:0:0:0:0:1]:8443": "https://[::1]:8443", "https://acme.com:0443": "https://acme.com",
		"https://acme.com:00080": "https://acme.com:80", "http://acme.com:0080": "http://acme.com",
		"http://127.0.0.1:8088": "http://127.0.0.1:8088",
	})
	assertNormalizeErrs(t, []string{
		"https://127.1", "https://2130706433", "https://0177.0.0.1",
		"https://acme.com:0", "https://acme.com:65536", "https://acme.com:99999",
	})
}

func TestNormalizeOriginIdempotent(t *testing.T) {
	for _, in := range []string{
		"https://acme.com", "HTTPS://Acme.Com:443/", "http://acme.com:0080", "https://acme.com:8443",
		"http://localhost:3000", "http://127.0.0.1:8088", "https://[::1]",
		"https://[0:0:0:0:0:0:0:1]:8443", "https://[2001:DB8::1]", "https://[2001:db8:0:0:1:0:0:1]:443",
		"http://[fe80::1]", "https://[::7f00:1]", "https://[::ffff:127.0.0.1]",
		"https://[::FFFF:7f00:1]", "https://[::ffff:10.0.0.1]:8443", "https://xn--80ak6aa92e.com",
	} {
		once, err := NormalizeOrigin(in)
		if err != nil {
			continue
		}
		if twice, err := NormalizeOrigin(once); err != nil || twice != once {
			t.Errorf("NormalizeOrigin(%q) = %q -> (%q, %v)", in, once, twice, err)
		}
	}
}

func TestNormalizeOriginRefusesIPv4Mapped(t *testing.T) {
	assertNormalizeErrs(t, []string{
		"https://[::ffff:127.0.0.1]", "https://[::FFFF:7f00:1]", "http://[0:0:0:0:0:ffff:a00:1]:8080",
	})
}

func assertOriginSetsReject(t *testing.T, base []string, badEntries []string) {
	t.Helper()
	for _, bad := range badEntries {
		in := append(append([]string(nil), base...), bad)
		if _, err := newOriginSet(in); err == nil {
			t.Errorf("static allowlist accepted %q", bad)
		}
		if _, err := buildCustomerOriginSet(in); err == nil {
			t.Errorf("customer origin set accepted %q", bad)
		}
	}
}

func TestOriginFamiliesNeverCrossMatch(t *testing.T) {
	assertOriginSetsReject(t, []string{"https://acme.com"}, []string{
		"https://bücher.example", "https://İ.example", "https://K.example",
		"https://acme.com.", "https://.acme.com", "https://acme..com",
		"https://_unders.example", "https://[fe80::1%25eth0]", "https://*.acme.com",
		"https://acme.com:0", "https://acme.com:65536", "https://user:pw@acme.com",
		"https://acme.com/path", "https://acme.com/?q=1#f",
	})
	set, err := newOriginSet([]string{"https://xn--80ak6aa92e.com"})
	if err != nil {
		t.Fatalf("punycode entry rejected: %v", err)
	}
	for _, cand := range []string{"null", "", "https://bücher.example", "https://xn--80ak6aa92e.com.evil.com"} {
		if set.Has(cand) {
			t.Errorf("candidate %q matched allowlist", cand)
		}
	}
	if !set.Has("https://XN--80AK6AA92E.COM") {
		t.Error("case-folded punycode spelling must match")
	}
}

func TestIPv6SpellingsCollapseToCanonical(t *testing.T) {
	set, err := newOriginSet([]string{"https://[::1]", "https://[0:0:0:0:0:0:0:1]"})
	if err != nil {
		t.Fatalf("newOriginSet: %v", err)
	}
	if got := set.List(); len(got) != 1 {
		t.Fatalf("IPv6 deduped to %d entries (%v), want 1", len(got), got)
	}
	for _, cand := range []string{"https://[0:0:0:0:0:0:0:1]", "https://[::1]", "https://[::1]:443"} {
		if !set.Has(cand) {
			t.Errorf("candidate %q did not match canonical IPv6 entry", cand)
		}
	}
	assertOriginSetsReject(t, nil, []string{"https://[::ffff:127.0.0.1]", "https://[::ffff:7f00:1]"})
	v4only, err := newOriginSet([]string{"https://127.0.0.1"})
	if err != nil {
		t.Fatalf("newOriginSet(v4): %v", err)
	}
	if v4only.Has("https://[::ffff:127.0.0.1]") {
		t.Error("v4-mapped candidate matched unbracketed IPv4 entry")
	}
}

func makeCustomerOrigins(prefix string, n int) []string {
	out := make([]string, 0, n)
	for i := range n {
		out = append(out, fmt.Sprintf("https://%s-%03d.example.com", prefix, i))
	}
	return out
}

func TestOriginListIsCappedAtBoot(t *testing.T) {
	err := newSurfaceErr(Surface{Name: "reports", Screen: testScreen{"/reports"}, Origins: makeCustomerOrigins("customer", 300)})
	if err == nil {
		t.Fatal("New accepted 300 origins")
	}
	for _, want := range []string{"frame-ancestors", "300"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want %q", err, want)
		}
	}
}

func TestOrdinaryOriginListsStillBoot(t *testing.T) {
	for _, n := range []int{1, 10, 50} {
		if err := newSurfaceErr(Surface{Name: "reports", Screen: testScreen{"/reports"}, Origins: makeCustomerOrigins("customer", n)}); err != nil {
			t.Fatalf("New refused %d origins: %v", n, err)
		}
	}
}

func TestNormalizeOriginRefusesNumberEndingHosts(t *testing.T) {
	for origin, ok := range map[string]bool{
		"https://0x7f.0.0.1": false, "https://0x7f000001": false, "https://0X7F000001": false,
		"https://127.1": false, "https://example.123": false, "https://example.0x": false,
		"https://127.0.0.1": true, "https://0x7f.example": true, "https://123.example": true,
		"https://example.x1": true, "https://[::1]": true,
	} {
		if _, err := NormalizeOrigin(origin); (err == nil) != ok {
			t.Errorf("NormalizeOrigin(%q) err = %v, want ok=%v", origin, err, ok)
		}
	}
}

type stubOriginSource struct {
	byCustomer map[string][]string
	notOK      error
	calls      int
}

func (s *stubOriginSource) Origins(_ context.Context, _, customer string) ([]string, error) {
	s.calls++
	if customer == "fails" {
		return nil, s.notOK
	}
	if os, ok := s.byCustomer[customer]; ok {
		return append([]string(nil), os...), nil
	}
	return nil, nil
}

func (s *stubOriginSource) Allows(_ context.Context, _, origin string) (bool, error) {
	for _, list := range s.byCustomer {
		if slices.Contains(list, origin) {
			return true, nil
		}
	}
	return false, nil
}

func TestResolveCustomerOriginsNormalizesAndDeduplicates(t *testing.T) {
	src := &stubOriginSource{byCustomer: map[string][]string{
		"acme": {"https://acme.com/", "https://ACME.com:443", "https://shop.acme.com"},
	}}
	got, err := ResolveCustomerOrigins(context.Background(), src, "reports", "acme")
	if err != nil {
		t.Fatalf("ResolveCustomerOrigins: %v", err)
	}
	want := []string{"https://acme.com", "https://shop.acme.com"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestResolveCustomerOriginsRejectsUntrustedInput(t *testing.T) {
	for _, bad := range []string{"*", "https://*.acme.com", "https://evil.com/path", "https://user:pw@acme.com", "not-a-url"} {
		src := &stubOriginSource{byCustomer: map[string][]string{"acme": {bad}}}
		if _, err := ResolveCustomerOrigins(context.Background(), src, "reports", "acme"); err == nil {
			t.Errorf("source origin %q must be rejected", bad)
		}
	}
}

func TestResolveCustomerOriginsFailsClosedOnUnknownCustomer(t *testing.T) {
	src := &stubOriginSource{byCustomer: map[string][]string{"acme": {"https://acme.com"}}}
	if _, err := ResolveCustomerOrigins(context.Background(), src, "reports", "ghost"); err == nil {
		t.Fatal("unknown customer must fail closed")
	}
}

func TestResolveCustomerOriginsFailsClosedOnEmptyCustomerID(t *testing.T) {
	src := &stubOriginSource{byCustomer: map[string][]string{"acme": {"https://acme.com"}, "": {"https://empty-key.example"}}}
	if _, err := ResolveCustomerOrigins(context.Background(), src, "reports", ""); err == nil || src.calls != 0 {
		t.Fatalf("empty customer id: calls=%d, want error without consulting source", src.calls)
	}
}

func TestResolveCustomerOriginsFailsClosedOnSourceError(t *testing.T) {
	src := &stubOriginSource{byCustomer: map[string][]string{"acme": {"https://acme.com"}}, notOK: errors.New("db down")}
	if _, err := ResolveCustomerOrigins(context.Background(), src, "reports", "fails"); err == nil {
		t.Fatal("source error must fail closed")
	}
}

func TestResolveCustomerOriginsFailsClosedOnOverlongCustomerID(t *testing.T) {
	huge := strings.Repeat("a", maxCustomerIDBytes+1)
	src := &stubOriginSource{byCustomer: map[string][]string{"acme": {"https://acme.com"}, huge: {"https://overlong.example"}}}
	if _, err := ResolveCustomerOrigins(context.Background(), src, "reports", huge); err == nil || src.calls != 0 {
		t.Fatalf("over-long customer id: calls=%d, want error without consulting source", src.calls)
	}
	ok := strings.Repeat("a", maxCustomerIDBytes)
	src2 := &stubOriginSource{byCustomer: map[string][]string{ok: {"https://ok.example"}}}
	if _, err := ResolveCustomerOrigins(context.Background(), src2, "reports", ok); err != nil {
		t.Fatalf("customer id at bound was refused: %v", err)
	}
}

func TestResolveCustomerOriginsCapsPerResponse(t *testing.T) {
	src := &stubOriginSource{byCustomer: map[string][]string{"big": makeCustomerOrigins("c", 300)}}
	err := func() error {
		_, err := ResolveCustomerOrigins(context.Background(), src, "reports", "big")
		return err
	}()
	if err == nil || !strings.Contains(err.Error(), "frame-ancestors") {
		t.Fatalf("cap error = %v, want error naming frame-ancestors", err)
	}
}

func TestResolveCustomerOriginsRejectsNilSource(t *testing.T) {
	if _, err := ResolveCustomerOrigins(context.Background(), nil, "reports", "acme"); err == nil {
		t.Fatal("nil source must error")
	}
}

func TestResolveCustomerOriginsBoundsRawRowCount(t *testing.T) {
	fill := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "https://same.example"
		}
		return out
	}
	src := &stubOriginSource{byCustomer: map[string][]string{"dup": fill(maxSourceRows + 1)}}
	if _, err := ResolveCustomerOrigins(context.Background(), src, "reports", "dup"); err == nil {
		t.Fatalf("%d duplicate rows were accepted", maxSourceRows+1)
	}
	src2 := &stubOriginSource{byCustomer: map[string][]string{"dup": fill(maxSourceRows)}}
	if _, err := ResolveCustomerOrigins(context.Background(), src2, "reports", "dup"); err != nil {
		t.Fatalf("list at row bound was refused: %v", err)
	}
}

type liveSource struct {
	origins map[string]bool
	err     error
}

func (s *liveSource) Origins(context.Context, string, string) ([]string, error) {
	out := make([]string, 0, len(s.origins))
	for o := range s.origins {
		out = append(out, o)
	}
	return out, nil
}

func (s *liveSource) Allows(_ context.Context, _, origin string) (bool, error) {
	if s.err != nil {
		return false, s.err
	}
	return s.origins[origin], nil
}

func sourceHost(t *testing.T, src OriginSource) *Host {
	t.Helper()
	return newSurfaceHost(t, Surface{
		Name: "reports", Screen: testScreen{"/reports"}, Origins: []string{"https://static.example"},
	}, func(c *Config) { c.OriginSource = src })
}

func TestSourceOriginCanObtainAGrantWithoutADeploy(t *testing.T) {
	src := &liveSource{origins: map[string]bool{}}
	h := sourceHost(t, src)
	const newCustomer = "https://shop.acme.example"
	if _, err := h.MintNonce(context.Background(), "reports", "u-1", newCustomer, nil); err == nil {
		t.Fatal("unadded origin should not mint")
	}
	src.origins[newCustomer] = true
	res := mustExchange(t, h, mustMintNonce(t, h, "reports", "u-1", newCustomer, nil), newCustomer)
	if _, err := h.VerifyGrant(context.Background(), res.Grant); err != nil {
		t.Fatalf("VerifyGrant: %v", err)
	}
}

func TestRemovingASourceOriginRevokesInFlightGrants(t *testing.T) {
	const customer = "https://shop.acme.example"
	src := &liveSource{origins: map[string]bool{customer: true}}
	h := sourceHost(t, src)
	res := mustExchange(t, h, mustMintNonce(t, h, "reports", "u-1", customer, nil), customer)
	if _, err := h.VerifyGrant(context.Background(), res.Grant); err != nil {
		t.Fatalf("grant should verify while live: %v", err)
	}
	delete(src.origins, customer)
	if _, err := h.VerifyGrant(context.Background(), res.Grant); err == nil {
		t.Fatal("grant kept verifying after origin removal")
	}
}

func TestSourceErrorFailsClosedOnTheGrantPath(t *testing.T) {
	src := &liveSource{origins: map[string]bool{"https://shop.acme.example": true}, err: errors.New("store down")}
	h := sourceHost(t, src)
	_, err := h.MintNonce(context.Background(), "reports", "u-1", "https://shop.acme.example", nil)
	if err == nil || !strings.Contains(err.Error(), "origin source") {
		t.Fatalf("err = %v, want error naming origin source", err)
	}
}

func TestStaticOriginsBypassTheSource(t *testing.T) {
	src := &liveSource{origins: map[string]bool{}, err: errors.New("must not be consulted")}
	if _, err := sourceHost(t, src).MintNonce(context.Background(), "reports", "u-1", "https://static.example", nil); err != nil {
		t.Fatalf("boot-listed origin consulted the source: %v", err)
	}
}

func TestSourceOriginsAreComparedCanonically(t *testing.T) {
	h := sourceHost(t, &liveSource{origins: map[string]bool{"https://shop.acme.example": true}})
	for _, spelling := range []string{
		"https://shop.acme.example", "https://shop.acme.example/",
		"https://SHOP.acme.example", "https://shop.acme.example:443",
	} {
		if _, err := h.MintNonce(context.Background(), "reports", "u-1", spelling, nil); err != nil {
			t.Fatalf("MintNonce(%q) = %v, want match", spelling, err)
		}
	}
	for _, bad := range []string{"https://evil.example", "http://shop.acme.example", "https://shop.acme.example:8443"} {
		if _, err := h.MintNonce(context.Background(), "reports", "u-1", bad, nil); err == nil {
			t.Fatalf("MintNonce(%q) succeeded, want rejection", bad)
		}
	}
}
