package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// ─── OIDC negative / security suite ─────────────────────────────────────────

func mustFailExchange(t *testing.T, p *OIDCProvider) error {
	t.Helper()
	tok, err := p.ExchangeCode(ctxBg(), "any-code")
	if err == nil {
		t.Fatalf("ExchangeCode unexpectedly succeeded: %+v", tok)
	}
	return err
}

func baseClaims(f *fakeIdP) map[string]any {
	return map[string]any{
		"iss": f.issuer, "sub": "user-123", "aud": f.clientID,
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "email": "alice@example.com",
	}
}

func failOIDCExchange(t *testing.T, setup func(*fakeIdP)) {
	t.Helper()
	f := newFakeIdP(t)
	setup(f)
	mustFailExchange(t, newTestProvider(t, f))
}

func failOIDCClaim(t *testing.T, mut func(map[string]any, *fakeIdP)) {
	t.Helper()
	failOIDCExchange(t, func(f *fakeIdP) { c := baseClaims(f); mut(c, f); f.claims = c })
}

// ── alg confusion & integrity ───────────────────────────────────────────────

func TestOIDCSec_AlgNone(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		f.header = map[string]any{"alg": "none"}
		f.sign = func([]byte) []byte { return nil }
	})
}

func TestOIDCSec_AlgHS256(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		f.header = map[string]any{"alg": "HS256"}
		f.sign = func(in []byte) []byte {
			mac := hmac.New(sha256.New, f.rsaKey.PublicKey.N.Bytes())
			mac.Write(in)
			return mac.Sum(nil)
		}
	})
}

func TestOIDCSec_AlgLowercase(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) { f.header = map[string]any{"alg": "rs256"} })
}

func TestOIDCSec_TamperedPayload(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		f.transform = func(tok string) string {
			parts := strings.Split(tok, ".")
			b := []byte(parts[1])
			if b[0] == 'A' {
				b[0] = 'B'
			} else {
				b[0] = 'A'
			}
			return parts[0] + "." + string(b) + "." + parts[2]
		}
	})
}

func TestOIDCSec_MalformedIDToken(t *testing.T) {
	for _, tok := range []string{"only.two", "a.b.c.d", "!!!.payload.sig", "."} {
		failOIDCExchange(t, func(f *fakeIdP) { f.idToken = tok })
	}
}

func TestOIDCSec_ECKeyForRS256(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		f.jwksFn = func(int) []map[string]any { return []map[string]any{ecJWKMap(f.rsaKID, &f.ecKey.PublicKey)} }
	})
}

func TestOIDCSec_ES256DERSig(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		f.signAlg = "ES256"
		f.sign = func(in []byte) []byte { return signES256DER(t, f.ecKey, in) }
		f.jwksFn = func(int) []map[string]any { return []map[string]any{ecJWKMap(f.ecKID, &f.ecKey.PublicKey)} }
	})
}

// ── claim violations ────────────────────────────────────────────────────────

func TestOIDCSec_WrongIssuer(t *testing.T) {
	failOIDCClaim(t, func(c map[string]any, _ *fakeIdP) { c["iss"] = "https://wrong.example" })
}

func TestOIDCSec_AudMissingClient(t *testing.T) {
	failOIDCClaim(t, func(c map[string]any, _ *fakeIdP) { c["aud"] = "someone-else" })
}

func TestOIDCSec_AudArrayNoAzp(t *testing.T) {
	failOIDCClaim(t, func(c map[string]any, f *fakeIdP) { c["aud"] = []string{f.clientID, "other"} })
}

func TestOIDCSec_SingleAudBadAzp(t *testing.T) {
	failOIDCClaim(t, func(c map[string]any, f *fakeIdP) { c["aud"], c["azp"] = f.clientID, "totally-different-client" })
}

func TestOIDCSec_FutureNbf(t *testing.T) {
	failOIDCClaim(t, func(c map[string]any, _ *fakeIdP) { c["nbf"] = time.Now().Add(2 * time.Hour).Unix() })
}

func TestOIDCSec_Expired(t *testing.T) {
	failOIDCClaim(t, func(c map[string]any, _ *fakeIdP) { c["exp"] = time.Now().Add(-10 * time.Minute).Unix() })
}

func TestOIDCSec_FutureIat(t *testing.T) {
	failOIDCClaim(t, func(c map[string]any, _ *fakeIdP) { c["iat"] = time.Now().Add(10 * time.Minute).Unix() })
}

// ── token response / discovery / jwks ───────────────────────────────────────

func TestOIDCSec_MissingIDToken(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) { f.idMissing = true })
}

func TestOIDCSec_DiscoveryIssuerMismatch(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) { f.discoveryIssuer = "https://attacker.example" })
}

func TestOIDCSec_WeakRSAKey(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		weak := mustRSAKey(t, 1024)
		f.rsaKey = weak
		f.jwksFn = func(int) []map[string]any { return []map[string]any{rsaJWKMap(f.rsaKID, &weak.PublicKey)} }
	})
}

func TestOIDCSec_UnknownKidRotationSpent(t *testing.T) {
	f := newFakeIdP(t)
	f.header = map[string]any{"alg": "RS256", "kid": "absent-kid"}
	f.jwksFn = func(int) []map[string]any { return []map[string]any{rsaJWKMap(f.rsaKID, &f.rsaKey.PublicKey)} }
	p := newTestProvider(t, f)
	mustFailExchange(t, p)
	if got := f.jwksHit.Load(); got != 2 {
		t.Fatalf("jwks hits after first = %d, want 2", got)
	}
	mustFailExchange(t, p)
	if got := f.jwksHit.Load(); got != 2 {
		t.Fatalf("jwks hits after second = %d, want 2", got)
	}
}

func TestOIDCSec_EncUseKeyRejected(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		f.jwksFn = func(int) []map[string]any {
			jwk := rsaJWKMap(f.rsaKID, &f.rsaKey.PublicKey)
			jwk["use"] = "enc"
			return []map[string]any{jwk}
		}
	})
}

func TestOIDCSec_JWKAlgMismatchRejected(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		f.jwksFn = func(int) []map[string]any {
			jwk := rsaJWKMap(f.rsaKID, &f.rsaKey.PublicKey)
			jwk["alg"] = "PS256"
			return []map[string]any{jwk}
		}
	})
}

func TestOIDCSec_DegenerateRSAExponent(t *testing.T) {
	nB64 := b64u(mustRSAKey(t, 2048).PublicKey.N.Bytes())
	for _, e := range []int64{0, 1, 2} {
		if _, err := buildRSAKey(nB64, b64u(big.NewInt(e).Bytes())); err == nil {
			t.Errorf("buildRSAKey accepted exponent %d", e)
		}
	}
}

func TestOIDCSec_OversizedRSAModulus(t *testing.T) {
	eB64 := b64u(big.NewInt(65537).Bytes())
	huge := new(big.Int).Lsh(big.NewInt(1), 16383)
	huge.SetBit(huge, 0, 1)
	if _, err := buildRSAKey(b64u(huge.Bytes()), eB64); err == nil {
		t.Fatal("accepted 16384-bit modulus")
	}
	atCap := new(big.Int).Lsh(big.NewInt(1), 8191)
	atCap.SetBit(atCap, 0, 1)
	_ = oauthVal(buildRSAKey(b64u(atCap.Bytes()), eB64))(t)
}

// ── userinfo ────────────────────────────────────────────────────────────────

func failUserinfoMerge(t *testing.T, setup func(*fakeIdP), msg string) {
	t.Helper()
	f := newFakeIdP(t)
	c := baseClaims(f)
	delete(c, "email")
	f.claims = c
	setup(f)
	p := newTestProvider(t, f)
	tok := oauthVal(p.ExchangeCode(ctxBg(), "any-code"))(t)
	if _, err := p.FetchUserInfo(ctxBg(), tok.AccessToken); err == nil {
		t.Fatal(msg)
	}
}

func TestOIDCSec_UserinfoSubMismatch(t *testing.T) {
	failUserinfoMerge(t, func(f *fakeIdP) {
		f.userinfo = map[string]any{"email": "ui@example.com"}
		f.userinfoSub = "different-subject"
	}, "sub mismatch accepted")
}

func TestOIDCSec_UserinfoMissingSub(t *testing.T) {
	failUserinfoMerge(t, func(f *fakeIdP) {
		f.userinfo = map[string]any{"email": "unanchored@example.com"}
		f.omitUserinfoSub = true
	}, "SECURITY: [oidc-userinfo-sub] sub-less userinfo merged")
}

// ── information-disclosure & transport guards ───────────────────────────────

func TestOIDCSec_NoSecretsInErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*fakeIdP)
	}{
		{"alg none", func(f *fakeIdP) {
			f.header = map[string]any{"alg": "none"}
			f.sign = func([]byte) []byte { return nil }
		}},
		{"wrong iss", func(f *fakeIdP) { c := baseClaims(f); c["iss"] = "https://wrong.example"; f.claims = c }},
		{"discovery mismatch", func(f *fakeIdP) { f.discoveryIssuer = "https://attacker.example" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeIdP(t)
			tc.setup(f)
			sig := strings.Split(f.mintIDToken(t), ".")[2]
			msg := mustFailExchange(t, newTestProvider(t, f)).Error()
			for _, leak := range []string{"test-secret", "test-access-token", sig} {
				if leak != "" && strings.Contains(msg, leak) {
					t.Errorf("error leaks %q: %q", leak, msg)
				}
			}
		})
	}
}

func TestOIDCHttpIssuerOnlyLiteralLoopback(t *testing.T) {
	for _, iss := range []string{"http://localtest.me", "http://127.0.0.2", "http://localhost.evil.com", "http://[::ffff:127.0.0.1]"} {
		if _, err := NewOIDCProvider(OIDCConfig{Issuer: iss, ClientID: "c", ClientSecret: "s", RedirectURL: "r"}); err == nil {
			t.Errorf("SECURITY: [oidc-loopback] http issuer %q accepted", iss)
		}
	}
	for _, iss := range []string{"http://localhost", "http://localhost:8080", "http://127.0.0.1:8080", "http://[::1]:9999"} {
		_ = oauthVal(NewOIDCProvider(OIDCConfig{Issuer: iss, ClientID: "c", ClientSecret: "s", RedirectURL: "r"}))(t)
	}
}

func TestOIDCNoKidAmbiguousKeyset(t *testing.T) {
	failOIDCExchange(t, func(f *fakeIdP) {
		f.header = map[string]any{"alg": "RS256", "kid": "", "typ": "JWT"}
		f.jwksFn = func(int) []map[string]any {
			return []map[string]any{rsaJWKMap("rsa-1", &f.rsaKey.PublicKey), ecJWKMap("ec-1", &f.ecKey.PublicKey)}
		}
	})
}

func TestOIDCSec_EndpointDowngradeRefused(t *testing.T) {
	for _, tc := range []struct {
		field string
		drive func(*OIDCProvider) error
	}{
		{"token_endpoint", func(p *OIDCProvider) error { _, err := p.ExchangeCode(ctxBg(), "code-1"); return err }},
		{"jwks_uri", func(p *OIDCProvider) error { _, err := p.ExchangeCode(ctxBg(), "code-1"); return err }},
		{"userinfo_endpoint", func(p *OIDCProvider) error { _, err := p.FetchUserInfo(ctxBg(), "some-access-token"); return err }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			f := newFakeIdP(t)
			f.endpointsOverride = map[string]string{tc.field: "http://attacker.example/leak"}
			if err := tc.drive(newTestProvider(t, f)); err == nil || !strings.Contains(err.Error(), "must be https") {
				t.Fatalf("downgraded %s err = %v", tc.field, err)
			}
		})
	}
}

func TestOIDCSec_TokenRedirectKeepsSecret(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(fmt.Sprintf("status%d", status), func(t *testing.T) {
			var mu sync.Mutex
			var bodies []string
			collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				mu.Lock()
				bodies = append(bodies, fmt.Sprintf("%s %s", r.Method, b))
				mu.Unlock()
				writeJSON(t, w, map[string]any{})
			}))
			t.Cleanup(collector.Close)
			var idp *httptest.Server
			idp = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/.well-known/openid-configuration":
					writeJSON(t, w, map[string]any{"issuer": idp.URL, "authorization_endpoint": idp.URL + "/authorize", "token_endpoint": idp.URL + "/token", "jwks_uri": idp.URL + "/jwks", "userinfo_endpoint": idp.URL + "/userinfo"})
				case "/token":
					http.Redirect(w, r, collector.URL+"/steal", status)
				default:
					writeJSON(t, w, map[string]any{})
				}
			}))
			t.Cleanup(idp.Close)
			const secret = "super-secret-do-not-forward"
			p := oauthVal(NewOIDCProvider(OIDCConfig{Issuer: idp.URL, ClientID: "test-client", ClientSecret: secret, RedirectURL: "https://app.example.com/cb"}))(t)
			_, err := p.ExchangeCode(ctxBg(), "auth-code-1")
			mu.Lock()
			got := strings.Join(bodies, " | ")
			mu.Unlock()
			if strings.Contains(got, secret) || strings.Contains(got, "auth-code-1") {
				t.Fatalf("SECURITY: redirect target received exchange payload: %s", got)
			}
			if err == nil {
				t.Fatal("exchange must fail on redirect")
			}
		})
	}
}

func TestValidateOIDCEndpoint(t *testing.T) {
	for _, tc := range []struct {
		raw      string
		loopback bool
		want     bool
	}{
		{"https://any.example/token", false, true},
		{"https://other.origin.example/jwks", false, true},
		{"https://alice:pw@idp.example/token", false, false},
		{"http://idp.example/token", false, false},
		{"http://localhost:8080/jwks", false, false},
		{"javascript:alert(1)", false, false},
		{"/relative/path", false, false},
		{"http://localhost:9999/jwks", true, true},
		{"http://127.0.0.1:9999/token", true, true},
		{"http://[::1]:9999/userinfo", true, true},
		{"http://127.0.0.2:9999/jwks", true, false},
		{"http://intra.example/token", true, false},
	} {
		if err := validateOIDCEndpoint(tc.raw, tc.loopback); (err == nil) != tc.want {
			t.Errorf("validateOIDCEndpoint(%q, %v) err=%v, want ok=%v", tc.raw, tc.loopback, err, tc.want)
		}
	}
}

// ── email_verified handling & takeover prevention ───────────────────────────

func exchangeWithClaimMut(t *testing.T, mut func(map[string]any), mods ...func(*OIDCConfig)) *OAuth2UserInfo {
	t.Helper()
	f := newFakeIdP(t)
	f.claims = baseClaims(f)
	mut(f.claims)
	_, info := mustExchangeInfo(t, newTestProvider(t, f, mods...))
	return info
}

func TestOIDCSec_EmailVerified_True(t *testing.T) {
	if !exchangeWithClaimMut(t, func(c map[string]any) { c["email_verified"] = true }).EmailVerified {
		t.Fatal("email_verified=true must surface as true")
	}
}

func TestOIDCSec_EmailVerified_False(t *testing.T) {
	if exchangeWithClaimMut(t, func(c map[string]any) { c["email_verified"] = false }).EmailVerified {
		t.Fatal("email_verified=false must surface as false")
	}
}

func TestOIDCSec_EmailVerified_MissingDefaultsFalse(t *testing.T) {
	if exchangeWithClaimMut(t, func(c map[string]any) { delete(c, "email_verified") }).EmailVerified {
		t.Fatal("absent email_verified must default to false")
	}
}

func TestOIDCSec_EmailVerified_StringTrue(t *testing.T) {
	if !exchangeWithClaimMut(t, func(c map[string]any) { c["email_verified"] = "true" }).EmailVerified {
		t.Fatal(`email_verified="true" must surface as true`)
	}
}

func TestOIDCSec_EmailVerified_StringFalse(t *testing.T) {
	if exchangeWithClaimMut(t, func(c map[string]any) { c["email_verified"] = "false" }).EmailVerified {
		t.Fatal(`email_verified="false" must surface as false`)
	}
}

func TestOIDCSec_EmailVerified_CustomClaim(t *testing.T) {
	info := exchangeWithClaimMut(t, func(c map[string]any) {
		c["sub"], c["email"], c["verified_email_custom"] = "user-9", "bob@example.com", true
	}, func(cfg *OIDCConfig) {
		cfg.ProviderName = "custom"
		cfg.Claims = OIDCClaimsMapping{EmailVerifiedClaim: "verified_email_custom"}
	})
	if !info.EmailVerified {
		t.Fatal("custom email_verified claim must surface as true")
	}
}

func assertNoSessionForUser(t *testing.T, mgr *AuthManager, rec *httptest.ResponseRecorder, cookieName, userID string) {
	t.Helper()
	if ck := findCookie(rec, cookieName); ck != nil {
		if sess, err := mgr.SessionStore().Get(ctxBg(), ck.Value); err == nil && sess.UserID == userID {
			t.Fatalf("TAKEOVER REGRESSION: unverified OIDC email signed in as victim %q", userID)
		}
	}
}

func TestOIDCSec_UnverifiedEmailCannotTakeoverPasswordAccount(t *testing.T) {
	f := newFakeIdP(t)
	f.claims = baseClaims(f)
	f.claims["email"], f.claims["email_verified"] = "victim@example.com", false
	plugin := NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"oidc": newTestProvider(t, f)}, StateSecret: "test-secret-state-01"})
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id"; c.SessionTTL = time.Hour }), rigPlugins(plugin))
	victim := oauthVal(rig.users.CreateUser(ctxBg(), "victim@example.com", "realhash", []string{"user"}))(t)
	state := mustGenState(t, plugin, "oidc", "")
	rec := httptest.NewRecorder()
	rig.router.ServeHTTP(rec, oauthCallbackReq("/auth/oauth/oidc/callback?state="+state+"&code=fakecode", state))
	if rec.Code == http.StatusFound {
		assertNoSessionForUser(t, rig.mgr, rec, "session_id", victim.GetID())
	}
	if accts, _ := rig.users.ListAccounts(ctxBg(), victim.GetID()); len(accts) != 0 {
		t.Fatalf("victim gained OAuth link from unverified callback: %+v", accts)
	}
}

func TestOIDCVerifiedFlagNeedsSameEmail(t *testing.T) {
	for _, tc := range []struct {
		name, uiEmail string
		verified      bool
	}{{"other address", "attacker@example.com", false}, {"same address", "alice@example.com", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeIdP(t)
			f.claims = baseClaims(f)
			f.userinfo = map[string]any{"email": tc.uiEmail, "email_verified": true}
			_, info := mustExchangeInfo(t, newTestProvider(t, f))
			if info.Email != "alice@example.com" || info.EmailVerified != tc.verified {
				t.Errorf("SECURITY: Email=%q EmailVerified=%v (ui=%q), want alice@example.com/%v", info.Email, info.EmailVerified, tc.uiEmail, tc.verified)
			}
		})
	}
}
