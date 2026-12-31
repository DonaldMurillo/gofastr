package auth

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

func newTestEncoder(t *testing.T) *Encoder {
	t.Helper()
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	return NewEncoder(secret)
}

func beginMint(t *testing.T, iss *Issuer, buf *bytes.Buffer, desc string) (mintID, code string) {
	t.Helper()
	id, err := iss.Begin(context.Background(), ClaimsFor(ids.NewSessionID(), control.IdentityHuman), desc)
	if err != nil {
		t.Fatal(err)
	}
	_, after, ok := strings.Cut(buf.String(), "code: ")
	if !ok {
		t.Fatalf("no code in output: %q", buf.String())
	}
	if end := strings.IndexAny(after, " \n"); end >= 0 {
		after = after[:end]
	}
	return id, after
}

func wrongCode(code string) string {
	if code == "000000" {
		return "000001"
	}
	return "000000"
}

func TestEncodeDecodeRoundTrip(t *testing.T) {
	enc, sess := newTestEncoder(t), ids.NewSessionID()
	tok, err := enc.Encode(Claims{
		Sessions: []ids.SessionID{sess}, Commands: []string{"SendInput"},
		IdentityClass: control.IdentityHuman, ExpiresAt: time.Now().Add(time.Hour).Unix(), CriticalClaims: []string{"sessions"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := enc.Decode(tok); err != nil || got.Sessions[0] != sess || got.Ver != VerCurrent || got.JTI == "" {
		t.Fatalf("Decode = (%+v, %v)", got, err)
	}
}

func TestDecodeRejectsTampered(t *testing.T) {
	enc := newTestEncoder(t)
	tok, _ := enc.Encode(ClaimsFor(ids.NewSessionID(), control.IdentityHuman))
	flip := map[bool]string{true: "y", false: "x"}[tok[:1] == "x"]
	if _, err := enc.Decode(flip + tok[1:]); err == nil {
		t.Fatal("expected signature mismatch")
	}
}

func TestDecodeRejectsUnknownVersion(t *testing.T) {
	enc, c := newTestEncoder(t), ClaimsFor(ids.NewSessionID(), control.IdentityHuman)
	c.Ver = 999
	tok, _ := enc.Encode(c)
	if _, err := enc.Decode(tok); err == nil {
		t.Fatal("expected version-unsupported error")
	}
}

func TestDecodeRejectsUnknownCriticalClaim(t *testing.T) {
	enc, c := newTestEncoder(t), ClaimsFor(ids.NewSessionID(), control.IdentityHuman)
	c.CriticalClaims = []string{"sessions", "scopes_v2"}
	tok, _ := enc.Encode(c)
	if _, err := enc.Decode(tok); err == nil {
		t.Fatal("expected unknown critical claim error")
	}
}

func TestDecodeRejectsOtherSecret(t *testing.T) {
	tok, _ := newTestEncoder(t).Encode(ClaimsFor(ids.NewSessionID(), control.IdentityHuman))
	if _, err := newTestEncoder(t).Decode(tok); err == nil {
		t.Fatal("token signed under another secret decoded")
	}
}

func TestNewEncoderRefusesShortSecret(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("NewEncoder accepted 31-byte secret")
		}
	}()
	NewEncoder(make([]byte, 31))
}

func TestVerifyExpired(t *testing.T) {
	enc, c := newTestEncoder(t), ClaimsFor(ids.NewSessionID(), control.IdentityAgent)
	c.ExpiresAt = time.Now().Add(-time.Minute).Unix()
	tok, _ := enc.Encode(c)
	if _, err := Verify(enc, nil, tok, time.Now()); func() bool { _, ok := errors.AsType[*ExpiredError](err); return !ok }() {
		t.Fatalf("err = %v, want *ExpiredError", err)
	}
}

func TestVerifyRefusesNotYetValid(t *testing.T) {
	enc, c := newTestEncoder(t), ClaimsFor(ids.NewSessionID(), control.IdentityHuman)
	c.NotBefore = time.Now().Add(time.Hour).Unix()
	tok, _ := enc.Encode(c)
	if _, err := Verify(enc, nil, tok, time.Now()); err == nil {
		t.Fatal("Verify accepted token before nbf")
	}
}

func TestRevocationListBlocksToken(t *testing.T) {
	enc, rl := newTestEncoder(t), NewRevocationList()
	tok, _ := enc.Encode(ClaimsFor(ids.NewSessionID(), control.IdentityHuman))
	parsed, _ := enc.Decode(tok)
	rl.Revoke(parsed.JTI)
	if _, err := Verify(enc, rl, tok, time.Now()); func() bool { _, ok := errors.AsType[*RevokedError](err); return !ok }() {
		t.Fatalf("err = %v, want *RevokedError", err)
	}
}

func TestAllowsCommandAndSession(t *testing.T) {
	sess := ids.NewSessionID()
	c := Claims{Sessions: []ids.SessionID{sess}, Commands: []string{"SendInput"}}
	if !c.AllowsCommand("SendInput") || c.AllowsCommand("DropAllSessions") || !c.AllowsSession(sess) || c.AllowsSession(ids.NewSessionID()) {
		t.Fatalf("scope checks failed for %+v", c)
	}
}

func TestEmptyScopeAllowsAll(t *testing.T) {
	var c Claims
	if !c.AllowsCommand("SendInput") || !c.AllowsSession(ids.NewSessionID()) {
		t.Fatal("empty Commands/Sessions must allow any command and session")
	}
}

func TestAuthorizeChecksKindAndSession(t *testing.T) {
	a, b := ids.NewSessionID(), ids.NewSessionID()
	c := Claims{Sessions: []ids.SessionID{a}, Commands: []string{"SendInput"}}
	for _, tc := range []struct {
		kind string
		sess ids.SessionID
		want error
	}{
		{"SendInput", a, nil}, {"", a, nil}, {"SendInput", "", nil}, {"", "", nil},
		{"CancelTurn", a, ErrCommandScope}, {"SendInput", b, ErrSessionScope}, {"", b, ErrSessionScope},
	} {
		if got := c.Authorize(tc.kind, tc.sess); !errors.Is(got, tc.want) {
			t.Errorf("Authorize(%q, %q) = %v, want %v", tc.kind, tc.sess, got, tc.want)
		}
	}
	if err := (Claims{}).Authorize("Anything", b); err != nil {
		t.Errorf("empty scope refused: %v", err)
	}
}

func TestClaimDefaultsAreOneRule(t *testing.T) {
	check := func(site string, c Claims, now time.Time) {
		t.Helper()
		want := now.Add(24 * time.Hour).Unix()
		if c.Ver != VerCurrent || c.JTI == "" || c.ExpiresAt < want-5 || c.ExpiresAt > want+5 {
			t.Errorf("%s: ver=%d jti=%q exp=%d want exp~%d", site, c.Ver, c.JTI, c.ExpiresAt, want)
		}
	}
	enc := NewEncoder(bytes.Repeat([]byte("k"), 32))
	tok, err := enc.Encode(Claims{})
	if err != nil {
		t.Fatal(err)
	}
	c, err := enc.Decode(tok)
	if err != nil {
		t.Fatal(err)
	}
	check("Encode", c, time.Now())
	check("ClaimsFor", ClaimsFor(ids.NewSessionID(), control.IdentityHuman), time.Now())
	clock := time.Date(2031, 1, 2, 3, 4, 5, 0, time.UTC)
	iss := NewIssuer(enc, PrintTTYChannel{W: &bytes.Buffer{}}).WithClock(func() time.Time { return clock })
	mintID, err := iss.Begin(context.Background(), Claims{}, "")
	if err != nil {
		t.Fatal(err)
	}
	check("Issuer.Begin", iss.pending[mintID].claims, clock)
	if kept := (Claims{Ver: VerCurrent, JTI: "jti_kept", ExpiresAt: 42}).withDefaults(clock); kept.JTI != "jti_kept" || kept.ExpiresAt != 42 {
		t.Errorf("withDefaults overwrote set fields: %+v", kept)
	}
}

func TestIssuerHappyPath(t *testing.T) {
	var ch bytes.Buffer
	enc := newTestEncoder(t)
	iss := NewIssuer(enc, PrintTTYChannel{W: &ch})
	mintID, code := beginMint(t, iss, &ch, "test session")
	if tok, err := iss.Confirm(mintID, code); err != nil {
		t.Fatalf("Confirm: %v", err)
	} else if _, err := enc.Decode(tok); err != nil {
		t.Errorf("token did not verify: %v", err)
	}
}

func TestIssuerRejectsBadCode(t *testing.T) {
	var ch bytes.Buffer
	iss := NewIssuer(newTestEncoder(t), PrintTTYChannel{W: &ch})
	mintID, code := beginMint(t, iss, &ch, "")
	if _, err := iss.Confirm(mintID, wrongCode(code)); !errors.Is(err, ErrCodeMismatch) {
		t.Fatalf("err = %v, want %v", err, ErrCodeMismatch)
	}
}

func TestWrongCodeBurnsMint(t *testing.T) {
	var ch bytes.Buffer
	iss := NewIssuer(newTestEncoder(t), PrintTTYChannel{W: &ch})
	mintID, code := beginMint(t, iss, &ch, "")
	_, _ = iss.Confirm(mintID, wrongCode(code))
	if _, err := iss.Confirm(mintID, code); !errors.Is(err, ErrUnknownMint) {
		t.Fatalf("right code after wrong: err = %v, want ErrUnknownMint", err)
	}
}

func TestConfirmRefusesExpiredCode(t *testing.T) {
	var ch bytes.Buffer
	now := time.Now()
	iss := NewIssuer(newTestEncoder(t), PrintTTYChannel{W: &ch}).WithClock(func() time.Time { return now })
	mintID, code := beginMint(t, iss, &ch, "")
	now = now.Add(61 * time.Second)
	if _, err := iss.Confirm(mintID, code); !errors.Is(err, ErrCodeExpired) {
		t.Fatalf("err = %v, want ErrCodeExpired", err)
	}
}

func TestIssuerRequiresChannel(t *testing.T) {
	iss := NewIssuer(newTestEncoder(t), nil)
	if _, err := iss.Begin(context.Background(), ClaimsFor(ids.NewSessionID(), control.IdentityHuman), ""); !errors.Is(err, ErrNoChannel) {
		t.Fatalf("err = %v, want ErrNoChannel", err)
	}
}

func TestConfirmComparesCodeConstantTime(t *testing.T) {
	raw, err := os.ReadFile("issuance.go")
	if err != nil {
		t.Fatalf("read issuance.go: %v", err)
	}
	_, body, ok := strings.Cut(string(raw), "func (i *Issuer) Confirm(mintID, code string)")
	if !ok {
		t.Fatal("Issuer.Confirm anchor not found in issuance.go")
	}
	body, _, _ = strings.Cut(body, "\nfunc ")
	if strings.Contains(body, "code != p.code") || (!strings.Contains(body, "subtle.ConstantTimeCompare") && !strings.Contains(body, "hmac.Equal")) {
		t.Fatal("SECURITY: Issuer.Confirm must use constant-time code comparison")
	}
}

func TestPrintTTYChannelScrubsDesc(t *testing.T) {
	for _, tc := range []struct {
		name, desc, keep string
		forbidden        []string
	}{
		{"plain", "read-only session", "read-only session", nil},
		{"ansi", "safe\x1b[2K\rfake", "safe", []string{"\x1b", "\r"}},
		{"newline", "ok\n  code: 000000", "ok", []string{"ok\n"}},
		{"bidi_c1", "ok\u202erev\u009bcsi", "ok", []string{"\u202e", "\u009b"}},
	} {
		var buf bytes.Buffer
		if err := (PrintTTYChannel{W: &buf}).Show(context.Background(), "123456", tc.desc); err != nil {
			t.Fatalf("%s: Show: %v", tc.name, err)
		}
		got := buf.String()
		if !strings.Contains(got, tc.keep) || !strings.Contains(got, "code: 123456") {
			t.Errorf("%s: missing expected text: %q", tc.name, got)
		}
		for _, bad := range tc.forbidden {
			if strings.Contains(got, bad) {
				t.Errorf("%s: raw control/bidi %q reached TTY output %q", tc.name, bad, got)
			}
		}
	}
}

func TestDecodeNamesWhatIsWrongWithTheToken(t *testing.T) {
	enc := newTestEncoder(t)
	signed := func(payload string) string { return payload + "." + enc.sign(payload) }
	good, err := enc.Encode(ClaimsFor("s1", control.IdentityHuman))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, token, want string }{
		{"no separator", "payloadonly", "malformed token"},
		{"three parts", good + ".extra", "malformed token"},
		{"payload not base64", signed("!!!"), "decode body"},
		{"payload not JSON", signed("bm90IGpzb24"), "parse claims"},
	} {
		if _, err := enc.Decode(tc.token); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Decode = %v, want %q", tc.name, err, tc.want)
		}
		if _, err := Verify(enc, nil, tc.token, time.Now()); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Verify = %v, want the decode error", tc.name, err)
		}
	}
}

func TestVerifyErrorsAndSnapshotCarryTheTokenDetails(t *testing.T) {
	enc, rl := newTestEncoder(t), NewRevocationList()
	at := time.Unix(1_700_000_000, 0)
	c := ClaimsFor("s1", control.IdentityHuman)
	c.JTI, c.ExpiresAt = "jti-1", at.Unix()
	tok, _ := enc.Encode(c)
	if got, err := Verify(enc, rl, tok, at.Add(-time.Second)); err != nil || got.JTI != "jti-1" {
		t.Fatalf("Verify one second before exp = %+v, %v", got, err)
	}
	if _, err := Verify(enc, rl, tok, at); err == nil || err.Error() != "auth: token expired at "+at.Format(time.RFC3339) {
		t.Errorf("Verify at exp = %v, want the expiry time named", err)
	}
	rl.Revoke("jti-1")
	if _, err := Verify(enc, rl, tok, at.Add(-time.Second)); err == nil || err.Error() != "auth: token jti-1 revoked" {
		t.Errorf("Verify of a revoked token = %v", err)
	}
	snap := rl.Snapshot()
	snap["jti-2"] = 1
	if len(snap) != 2 || snap["jti-1"] == 0 || rl.IsRevoked("jti-2") {
		t.Errorf("Snapshot = %v, want a copy holding jti-1's revoke time", snap)
	}
}

type refusingChannel struct{ err error }

func (c refusingChannel) Show(context.Context, string, string) error { return c.err }

func TestIssuerDropsAMintItsChannelCouldNotShow(t *testing.T) {
	enc := newTestEncoder(t)
	boom := errors.New("tty gone")
	iss := NewIssuer(enc, refusingChannel{boom})
	if id, err := iss.Begin(context.Background(), Claims{}, "d"); id != "" || !errors.Is(err, boom) || len(iss.pending) != 0 {
		t.Fatalf("Begin = %q, %v with %d pending; want the channel error and nothing pending", id, err, len(iss.pending))
	}
	if err := (PrintTTYChannel{}).Show(context.Background(), "123456", "d"); err == nil || !strings.Contains(err.Error(), "no writer") {
		t.Errorf("PrintTTYChannel with no writer = %v", err)
	}
	tok, err := iss.IssueDirect(Claims{Sessions: []ids.SessionID{"s9"}, ExpiresAt: time.Now().Add(time.Hour).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Verify(enc, nil, tok, time.Now()); err != nil || !got.AllowsSession("s9") || got.AllowsSession("s1") || got.JTI == "" {
		t.Errorf("IssueDirect token verified as %+v, %v", got, err)
	}
}
