package auth

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func contractDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestSessionStoreContract(t *testing.T) {
	stores := map[string]func(t *testing.T) SessionStore{
		"memory": func(*testing.T) SessionStore { return NewMemorySessionStore() },
		"entity": func(t *testing.T) SessionStore {
			s := NewEntitySessionStore(contractDB(t), "sessions")
			if err := s.EnsureSchema(context.Background()); err != nil {
				t.Fatal(err)
			}
			return s
		},
	}
	for name, mk := range stores {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := mk(t)
			if _, err := s.Create(ctx, "u1", -time.Hour); err == nil {
				t.Error("a negative ttl minted a session")
			}
			a, err := s.Create(ctx, "u1", time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := s.Create(ctx, "u1", time.Hour)
			c, _ := s.Create(ctx, "u2", time.Hour)
			got, err := s.Get(ctx, a.Token)
			if err != nil || got.UserID != "u1" || got.TwoFactorVerified || got.PendingTwoFactor {
				t.Fatalf("get = %+v, %v", got, err)
			}
			if _, err := s.Get(ctx, "unknown"); !errors.Is(err, ErrSessionNotFound) {
				t.Errorf("unknown token: %v", err)
			}
			if err := s.(SessionPendingMarker).MarkPendingTwoFactor(ctx, a.Token); err != nil {
				t.Fatal(err)
			}
			if err := s.(SessionPendingMarker).MarkPendingTwoFactor(ctx, c.Token); err != nil {
				t.Fatal(err)
			}
			if got, _ := s.Get(ctx, a.Token); !got.PendingTwoFactor || got.TwoFactorVerified {
				t.Errorf("after MarkPendingTwoFactor = %+v", got)
			}
			if err := s.(SessionTwoFAMarker).MarkTwoFactorVerified(ctx, a.Token); err != nil {
				t.Fatal(err)
			}
			if got, _ := s.Get(ctx, a.Token); got.PendingTwoFactor || !got.TwoFactorVerified {
				t.Errorf("after MarkTwoFactorVerified = %+v", got)
			}
			if err := s.(SessionTwoFAMarker).MarkTwoFactorVerified(ctx, "unknown"); err != nil {
				t.Errorf("marking an unknown token: %v", err)
			}
			if n, err := s.(SessionPendingPurger).DeletePendingByUser(ctx, "u1"); n != 0 || err != nil {
				t.Errorf("DeletePendingByUser(u1) = %d, %v; want 0", n, err)
			}
			if n, err := s.(SessionPendingPurger).DeletePendingByUser(ctx, "u2"); n != 1 || err != nil {
				t.Errorf("DeletePendingByUser(u2) = %d, %v; want 1", n, err)
			}
			if err := s.Delete(ctx, b.Token); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Get(ctx, b.Token); !errors.Is(err, ErrSessionNotFound) {
				t.Errorf("deleted session: %v", err)
			}
			if err := s.Delete(ctx, b.Token); err != nil {
				t.Errorf("deleting twice: %v", err)
			}
			d, _ := s.Create(ctx, "u3", time.Hour)
			if n, err := s.(SessionUserPurger).DeleteByUser(ctx, "u1"); n != 1 || err != nil {
				t.Errorf("DeleteByUser(u1) = %d, %v; want 1", n, err)
			}
			if _, err := s.Get(ctx, d.Token); err != nil {
				t.Errorf("DeleteByUser(u1) took u3's session: %v", err)
			}
			if n, err := s.Cleanup(ctx); n != 0 || err != nil {
				t.Errorf("Cleanup with nothing expired = %d, %v", n, err)
			}
		})
	}
}

func TestTwoFAStoreContract(t *testing.T) {
	stores := map[string]func(t *testing.T) TwoFAStore{
		"memory": func(*testing.T) TwoFAStore { return NewMemoryTwoFAStore() },
		"entity": func(t *testing.T) TwoFAStore {
			s, err := NewEntityTwoFAStore(contractDB(t), "auth_twofa", testTwoFAStoreConfig())
			if err != nil {
				t.Fatal(err)
			}
			if err := s.EnsureSchema(context.Background()); err != nil {
				t.Fatal(err)
			}
			return s
		},
	}
	hash := func(code string) string {
		h, err := bcrypt.GenerateFromPassword([]byte(code), bcrypt.MinCost)
		if err != nil {
			t.Fatal(err)
		}
		return string(h)
	}
	codes := []string{hash("aaaa-1111"), hash("bbbb-2222")}
	for name, mk := range stores {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := mk(t)
			cas := s.(TwoFAStateSwapper)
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
				t.Fatalf("after insert = %+v, %v; the store must not share the caller's slice", got, err)
			}
			stale := &TwoFAState{Secret: "JBSWY3DPEHPK3PXP", BackupCodes: slices.Clone(codes), Enabled: true}
			if ok, _ := cas.CompareAndSwapTwoFA(ctx, "u1", stale, &TwoFAState{}); ok {
				t.Error("a stale expect swapped")
			}
			next := &TwoFAState{Secret: "JBSWY3DPEHPK3PXP", BackupCodes: slices.Clone(codes), Enabled: true, Verified: true, LastUsedStep: 7}
			if ok, err := cas.CompareAndSwapTwoFA(ctx, "u1", got, next); !ok || err != nil {
				t.Fatalf("CAS = %v, %v", ok, err)
			}
			if ok, err := s.ConsumeBackupCode(ctx, "u1", "aaaa-1111"); !ok || err != nil {
				t.Fatalf("consume = %v, %v", ok, err)
			}
			if ok, _ := s.ConsumeBackupCode(ctx, "u1", "aaaa-1111"); ok {
				t.Error("a backup code redeemed twice")
			}
			if ok, _ := s.ConsumeBackupCode(ctx, "u1", "zzzz-9999"); ok {
				t.Error("an unknown backup code redeemed")
			}
			if ok, _ := s.ConsumeBackupCode(ctx, "u2", "bbbb-2222"); ok {
				t.Error("a code redeemed for a user with no 2FA")
			}
			got, _ = s.GetTwoFA(ctx, "u1")
			if !got.Enabled || !got.Verified || got.LastUsedStep != 7 || !slices.Equal(got.BackupCodes, codes[1:]) {
				t.Errorf("after consume = %+v", got)
			}
			if ok, err := cas.CompareAndSwapTwoFA(ctx, "u1", got, nil); !ok || err != nil {
				t.Fatalf("delete CAS = %v, %v", ok, err)
			}
			if got, _ := s.GetTwoFA(ctx, "u1"); got != nil {
				t.Errorf("after delete CAS = %+v", got)
			}
			set := &TwoFAState{Secret: "S", BackupCodes: slices.Clone(codes)}
			if err := s.SetTwoFA(ctx, "u1", set); err != nil {
				t.Fatal(err)
			}
			set.BackupCodes[0] = "tampered"
			if got, err := s.GetTwoFA(ctx, "u1"); err != nil || got == nil || !slices.Equal(got.BackupCodes, codes) {
				t.Fatalf("after SetTwoFA = %+v, %v; the store must not share the caller's slice", got, err)
			}
			if err := s.DeleteTwoFA(ctx, "u1"); err != nil {
				t.Fatal(err)
			}
			if got, _ := s.GetTwoFA(ctx, "u1"); got != nil {
				t.Errorf("after DeleteTwoFA = %+v", got)
			}
		})
	}
}

func TestMagicLinkTokenStoreContract(t *testing.T) {
	stores := map[string]func(t *testing.T) MagicLinkTokenStore{
		"memory": func(*testing.T) MagicLinkTokenStore { return NewMemoryMagicLinkTokenStore() },
		"sql":    func(t *testing.T) MagicLinkTokenStore { return newSQLStore(t) },
	}
	for name, mk := range stores {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := mk(t)
			peek := s.(MagicLinkTokenPeeker)
			live, err := s.CreateToken(ctx, "magiclink:a@example.com", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if got, err := peek.PeekToken(ctx, live); got != "magiclink:a@example.com" || err != nil {
					t.Fatalf("peek = %q, %v", got, err)
				}
			}
			if got, err := s.RedeemToken(ctx, live); got != "magiclink:a@example.com" || err != nil {
				t.Fatalf("redeem = %q, %v", got, err)
			}
			if _, err := s.RedeemToken(ctx, live); !errors.Is(err, ErrTokenNotFound) {
				t.Errorf("second redeem: %v", err)
			}
			if _, err := peek.PeekToken(ctx, live); !errors.Is(err, ErrTokenNotFound) {
				t.Errorf("peek after redeem: %v", err)
			}
			expired, _ := s.CreateToken(ctx, "magiclink:b@example.com", -time.Minute)
			if _, err := peek.PeekToken(ctx, expired); !errors.Is(err, ErrTokenNotFound) {
				t.Errorf("peek of an expired token: %v", err)
			}
			if _, err := s.RedeemToken(ctx, expired); !errors.Is(err, ErrTokenNotFound) {
				t.Errorf("redeem of an expired token: %v", err)
			}
			old, _ := s.CreateToken(ctx, "magiclink:c@example.com", -time.Minute)
			if n, err := s.Cleanup(ctx); n != 1 || err != nil {
				t.Errorf("Cleanup = %d, %v; want 1", n, err)
			}
			if _, err := s.RedeemToken(ctx, old); !errors.Is(err, ErrTokenNotFound) {
				t.Errorf("a cleaned-up token: %v", err)
			}
			if _, err := s.RedeemToken(ctx, "unknown"); !errors.Is(err, ErrTokenNotFound) {
				t.Errorf("unknown token: %v", err)
			}
		})
	}
}
