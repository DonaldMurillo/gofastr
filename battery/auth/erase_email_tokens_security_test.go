package auth

import (
	"context"
	"database/sql"
	"testing"
)

// Found in review of the emailed-code plugin: two ways an erasure missed the
// email-keyed sign-in tokens (magic link, emailed code). A user row stored
// before canonicalization ("Victim@...") bound its raw spelling against
// tokens holding the canonical one, and the in-memory token store's eraser
// ran after the user row was gone, with no email to match. Both stores are
// erased here through App.EraseUserData, from a mixed-case user row.
func TestEraseReachesEmailKeyedTokensFromLegacyRow(t *testing.T) {
	for _, store := range []struct {
		name string
		open func(*testing.T, *sql.DB) MagicLinkTokenStore
	}{
		{"sql", func(t *testing.T, db *sql.DB) MagicLinkTokenStore {
			sqlTokens, err := NewSQLMagicLinkTokenStore(db)
			if err != nil {
				t.Fatalf("token store: %v", err)
			}
			return sqlTokens
		}},
		{"memory", func(*testing.T, *sql.DB) MagicLinkTokenStore { return NewMemoryMagicLinkTokenStore() }},
	} {
		t.Run(store.name, func(t *testing.T) { eraseEmailKeyedTokens(t, store.open) })
	}
}

func eraseEmailKeyedTokens(t *testing.T, open func(*testing.T, *sql.DB) MagicLinkTokenStore) {
	ctx := context.Background()
	rig := newEraseRig(t)
	tokens := open(t, rig.db)
	cfg := rig.config()
	cfg.AllowInMemoryStores = true
	mgr := initAuthManager(t, cfg,
		NewCorePlugin(),
		NewMagicLinkPlugin(MagicLinkConfig{TokenStore: tokens, DevMode: true}),
		NewEmailCodePlugin(EmailCodeConfig{TokenStore: tokens, DevMode: true}),
	)
	t.Cleanup(func() { _ = mgr.OnStop(context.Background()) })

	victim := mintLegacyUser(t, rig, tokens, "Victim@Erase.Example", "victim@erase.example")
	mintLegacyUser(t, rig, tokens, "Keeper@Erase.Example", "keeper@erase.example")

	// Counted by purging what is left: the erasure must already
	// have taken every victim token, and none of the keeper's.
	peeker := tokens.(MagicLinkTokenPurger)
	rep := rig.erase(t, victim)
	for _, payload := range []string{"magiclink:victim@erase.example", "emailcode:victim@erase.example"} {
		if n, _ := peeker.DeleteTokensForPayload(ctx, payload); n != 0 {
			t.Errorf("token %q survived the erasure (%d); report %+v", payload, n, rep)
		}
	}
	for _, payload := range []string{"magiclink:keeper@erase.example", "emailcode:keeper@erase.example"} {
		if n, _ := peeker.DeleteTokensForPayload(ctx, payload); n != 1 {
			t.Errorf("keeper token %q: %d, want 1", payload, n)
		}
	}
}

// mintLegacyUser creates a user whose row keeps the stored spelling a row
// written before canonicalization kept, with a magic-link and an
// emailed-code token for the canonical address, and returns its id.
func mintLegacyUser(t *testing.T, rig *eraseRig, tokens MagicLinkTokenStore, stored, canonical string) string {
	t.Helper()
	ctx := context.Background()
	u, err := rig.users.CreateUser(ctx, canonical, "unused-hash", []string{"user"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if _, err := rig.db.ExecContext(ctx, `UPDATE users SET email = ? WHERE id = ?`, stored, u.GetID()); err != nil {
		t.Fatalf("legacy spelling: %v", err)
	}
	mintPurposeTokens(t, tokens, canonical, purposeMagicLink, purposeEmailCode)
	return u.GetID()
}
