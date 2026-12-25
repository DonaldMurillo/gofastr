package auth

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestSessionStoreContract(t *testing.T) {
	stores := map[string]func(*testing.T) SessionStore{
		"memory": func(*testing.T) SessionStore { return NewMemorySessionStore() },
		"entity": func(t *testing.T) SessionStore {
			s := NewEntitySessionStore(sqltest.OpenMemory(t), "sessions")
			okErr(t, s.EnsureSchema(context.Background()))
			return s
		},
	}
	for name, mk := range stores {
		t.Run(name, func(t *testing.T) {
			s := mk(t)
			a, b, c := checkSessionCreateAndGet(t, s)
			checkSessionTwoFAFlags(t, s, a, c)
			checkSessionDeleteAndCleanup(t, s, b)
		})
	}
}

func checkSessionCreateAndGet(t *testing.T, s SessionStore) (a, b, c *Session) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.Create(ctx, "u1", -time.Hour); err == nil {
		t.Error("a negative ttl minted a session")
	}
	var err error
	a, err = s.Create(ctx, "u1", time.Hour)
	okErr(t, err)
	b, _ = s.Create(ctx, "u1", time.Hour)
	c, _ = s.Create(ctx, "u2", time.Hour)
	if got, err := s.Get(ctx, a.Token); err != nil || got.UserID != "u1" || got.TwoFactorVerified || got.PendingTwoFactor {
		t.Fatalf("get = %+v, %v", got, err)
	}
	_, err = s.Get(ctx, "unknown")
	wantIs(t, err, ErrSessionNotFound)
	return a, b, c
}

func checkSessionTwoFAFlags(t *testing.T, s SessionStore, a, c *Session) {
	t.Helper()
	ctx := context.Background()
	okErr(t, s.(SessionPendingMarker).MarkPendingTwoFactor(ctx, a.Token))
	okErr(t, s.(SessionPendingMarker).MarkPendingTwoFactor(ctx, c.Token))
	if got, _ := s.Get(ctx, a.Token); !got.PendingTwoFactor || got.TwoFactorVerified {
		t.Errorf("after MarkPendingTwoFactor = %+v", got)
	}
	okErr(t, s.(SessionTwoFAMarker).MarkTwoFactorVerified(ctx, a.Token))
	if got, _ := s.Get(ctx, a.Token); got.PendingTwoFactor || !got.TwoFactorVerified {
		t.Errorf("after MarkTwoFactorVerified = %+v", got)
	}
	okErr(t, s.(SessionTwoFAMarker).MarkTwoFactorVerified(ctx, "unknown"))
	if n, err := s.(SessionPendingPurger).DeletePendingByUser(ctx, "u1"); n != 0 || err != nil {
		t.Errorf("DeletePendingByUser(u1) = %d, %v; want 0", n, err)
	}
	if n, err := s.(SessionPendingPurger).DeletePendingByUser(ctx, "u2"); n != 1 || err != nil {
		t.Errorf("DeletePendingByUser(u2) = %d, %v; want 1", n, err)
	}
}

func checkSessionDeleteAndCleanup(t *testing.T, s SessionStore, b *Session) {
	t.Helper()
	ctx := context.Background()
	okErr(t, s.Delete(ctx, b.Token))
	_, err := s.Get(ctx, b.Token)
	wantIs(t, err, ErrSessionNotFound)
	okErr(t, s.Delete(ctx, b.Token))
	d, _ := s.Create(ctx, "u3", time.Hour)
	if n, err := s.(SessionUserPurger).DeleteByUser(ctx, "u1"); n != 1 || err != nil {
		t.Errorf("DeleteByUser(u1) = %d, %v; want 1", n, err)
	}
	_, err = s.Get(ctx, d.Token)
	okErr(t, err)
	if n, err := s.Cleanup(ctx); n != 0 || err != nil {
		t.Errorf("Cleanup with nothing expired = %d, %v", n, err)
	}
}

func TestTwoFAStoreContract(t *testing.T) {
	stores := map[string]func(*testing.T) TwoFAStore{
		"memory": func(*testing.T) TwoFAStore { return NewMemoryTwoFAStore() },
		"entity": func(t *testing.T) TwoFAStore { return newTwoFAStore(t) },
	}
	codes := []string{hashCode(t, "aaaa-1111"), hashCode(t, "bbbb-2222")}
	for name, mk := range stores {
		t.Run(name, func(t *testing.T) {
			s := mk(t)
			checkTwoFACAS(t, s, codes)
			checkTwoFABackupConsume(t, s, codes)
			checkTwoFASetAndDelete(t, s, codes)
		})
	}
}

func checkTwoFACAS(t *testing.T, s TwoFAStore, codes []string) {
	t.Helper()
	ctx, cas := context.Background(), s.(TwoFAStateSwapper)
	if got, err := s.GetTwoFA(ctx, "u1"); got != nil || err != nil {
		t.Fatalf("unenrolled = %+v, %v", got, err)
	}
	first := &TwoFAState{Secret: "JBSWY3DPEHPK3PXP", BackupCodes: slices.Clone(codes)}
	if ok, err := cas.CompareAndSwapTwoFA(ctx, "u1", nil, first); !ok || err != nil {
		t.Fatalf("insert CAS = %v, %v", ok, err)
	}
	if ok, _ := cas.CompareAndSwapTwoFA(ctx, "u1", nil, first); ok {
		t.Error("a nil expect overwrote a stored state")
	}
	first.BackupCodes[0] = "tampered"
	got, err := s.GetTwoFA(ctx, "u1")
	if err != nil || got == nil || got.Secret != "JBSWY3DPEHPK3PXP" || !slices.Equal(got.BackupCodes, codes) {
		t.Fatalf("after insert = %+v, %v", got, err)
	}
	stale := &TwoFAState{Secret: "JBSWY3DPEHPK3PXP", BackupCodes: slices.Clone(codes), Enabled: true}
	if ok, _ := cas.CompareAndSwapTwoFA(ctx, "u1", stale, &TwoFAState{}); ok {
		t.Error("a stale expect swapped")
	}
	next := &TwoFAState{Secret: "JBSWY3DPEHPK3PXP", BackupCodes: slices.Clone(codes), Enabled: true, Verified: true, LastUsedStep: 7}
	if ok, err := cas.CompareAndSwapTwoFA(ctx, "u1", got, next); !ok || err != nil {
		t.Fatalf("CAS = %v, %v", ok, err)
	}
}

func checkTwoFABackupConsume(t *testing.T, s TwoFAStore, codes []string) {
	t.Helper()
	ctx, cas := context.Background(), s.(TwoFAStateSwapper)
	if ok, err := s.ConsumeBackupCode(ctx, "u1", "aaaa-1111"); !ok || err != nil {
		t.Fatalf("consume = %v, %v", ok, err)
	}
	for _, tc := range []struct{ uid, code, msg string }{
		{"u1", "aaaa-1111", "a backup code redeemed twice"},
		{"u1", "zzzz-9999", "an unknown backup code redeemed"},
		{"u2", "bbbb-2222", "a code redeemed for a user with no 2FA"},
	} {
		if ok, _ := s.ConsumeBackupCode(ctx, tc.uid, tc.code); ok {
			t.Error(tc.msg)
		}
	}
	got, _ := s.GetTwoFA(ctx, "u1")
	if !got.Enabled || !got.Verified || got.LastUsedStep != 7 || !slices.Equal(got.BackupCodes, codes[1:]) {
		t.Errorf("after consume = %+v", got)
	}
	if ok, err := cas.CompareAndSwapTwoFA(ctx, "u1", got, nil); !ok || err != nil {
		t.Fatalf("delete CAS = %v, %v", ok, err)
	}
	if got, _ := s.GetTwoFA(ctx, "u1"); got != nil {
		t.Errorf("after delete CAS = %+v", got)
	}
}

func checkTwoFASetAndDelete(t *testing.T, s TwoFAStore, codes []string) {
	t.Helper()
	ctx := context.Background()
	set := &TwoFAState{Secret: "S", BackupCodes: slices.Clone(codes)}
	okErr(t, s.SetTwoFA(ctx, "u1", set))
	set.BackupCodes[0] = "tampered"
	if got, err := s.GetTwoFA(ctx, "u1"); err != nil || got == nil || !slices.Equal(got.BackupCodes, codes) {
		t.Fatalf("after SetTwoFA = %+v, %v", got, err)
	}
	okErr(t, s.DeleteTwoFA(ctx, "u1"))
	if got, _ := s.GetTwoFA(ctx, "u1"); got != nil {
		t.Errorf("after DeleteTwoFA = %+v", got)
	}
}

func TestMagicLinkTokenStoreContract(t *testing.T) {
	stores := map[string]func(*testing.T) MagicLinkTokenStore{
		"memory": func(*testing.T) MagicLinkTokenStore { return NewMemoryMagicLinkTokenStore() },
		"sql":    func(t *testing.T) MagicLinkTokenStore { return newSQLStore(t) },
	}
	for name, mk := range stores {
		t.Run(name, func(t *testing.T) {
			s := mk(t)
			checkMagicLinkLiveToken(t, s)
			checkMagicLinkExpiredAndCleanup(t, s)
		})
	}
}

func checkMagicLinkLiveToken(t *testing.T, s MagicLinkTokenStore) {
	t.Helper()
	ctx, peek := context.Background(), s.(MagicLinkTokenPeeker)
	live, err := s.CreateToken(ctx, "magiclink:a@example.com", time.Minute)
	okErr(t, err)
	for range 2 {
		if got, err := peek.PeekToken(ctx, live); got != "magiclink:a@example.com" || err != nil {
			t.Fatalf("peek = %q, %v", got, err)
		}
	}
	if got, err := s.RedeemToken(ctx, live); got != "magiclink:a@example.com" || err != nil {
		t.Fatalf("redeem = %q, %v", got, err)
	}
	_, err = s.RedeemToken(ctx, live)
	wantIs(t, err, ErrTokenNotFound)
	_, err = peek.PeekToken(ctx, live)
	wantIs(t, err, ErrTokenNotFound)
}

func checkMagicLinkExpiredAndCleanup(t *testing.T, s MagicLinkTokenStore) {
	t.Helper()
	ctx, peek := context.Background(), s.(MagicLinkTokenPeeker)
	expired, _ := s.CreateToken(ctx, "magiclink:b@example.com", -time.Minute)
	_, err := peek.PeekToken(ctx, expired)
	wantIs(t, err, ErrTokenNotFound)
	_, err = s.RedeemToken(ctx, expired)
	wantIs(t, err, ErrTokenNotFound)
	old, _ := s.CreateToken(ctx, "magiclink:c@example.com", -time.Minute)
	if n, err := s.Cleanup(ctx); n != 1 || err != nil {
		t.Errorf("Cleanup = %d, %v; want 1", n, err)
	}
	_, err = s.RedeemToken(ctx, old)
	wantIs(t, err, ErrTokenNotFound)
	_, err = s.RedeemToken(ctx, "unknown")
	wantIs(t, err, ErrTokenNotFound)
}
