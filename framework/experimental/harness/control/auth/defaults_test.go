package auth

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

func TestClaimDefaultsAreOneRule(t *testing.T) {
	check := func(t *testing.T, site string, c Claims, now time.Time) {
		t.Helper()
		if c.Ver != VerCurrent || c.JTI == "" {
			t.Errorf("%s: ver %d, jti %q; want ver %d and a fresh jti", site, c.Ver, c.JTI, VerCurrent)
		}
		if want := now.Add(24 * time.Hour).Unix(); c.ExpiresAt < want-5 || c.ExpiresAt > want+5 {
			t.Errorf("%s: exp %d, want %d (24h from its clock)", site, c.ExpiresAt, want)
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
	check(t, "Encode", c, time.Now())

	check(t, "ClaimsFor", ClaimsFor(ids.NewSessionID(), control.IdentityHuman), time.Now())

	clock := time.Date(2031, 1, 2, 3, 4, 5, 0, time.UTC)
	iss := NewIssuer(enc, PrintTTYChannel{W: &bytes.Buffer{}}).WithClock(func() time.Time { return clock })
	mintID, err := iss.Begin(context.Background(), Claims{}, "")
	if err != nil {
		t.Fatal(err)
	}
	check(t, "Issuer.Begin", iss.pending[mintID].claims, clock)

	kept := Claims{Ver: VerCurrent, JTI: "jti_kept", ExpiresAt: 42}.withDefaults(clock)
	if kept.JTI != "jti_kept" || kept.ExpiresAt != 42 {
		t.Errorf("withDefaults overwrote set fields: %+v", kept)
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
		{"SendInput", a, nil},
		{"", a, nil},
		{"SendInput", "", nil},
		{"", "", nil},
		{"CancelTurn", a, ErrCommandScope},
		{"SendInput", b, ErrSessionScope},
		{"", b, ErrSessionScope},
	} {
		if got := c.Authorize(tc.kind, tc.sess); !errors.Is(got, tc.want) {
			t.Errorf("Authorize(%q, %q) = %v, want %v", tc.kind, tc.sess, got, tc.want)
		}
	}
	if err := (Claims{}).Authorize("Anything", b); err != nil {
		t.Errorf("empty scope refused: %v", err)
	}
}
