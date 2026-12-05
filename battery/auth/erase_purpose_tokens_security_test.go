package auth

import (
	"context"
	"testing"
)

// The token table stores each payload tagged with its flow
// ("magiclink:<email>", "pwreset:<user id>", "verify:<user id>"), but the
// magic-link eraser matched the bare email and nothing matched the other
// two. An erasure reported success while every live magic link, reset link
// and verification link of the erased user survived it. The earlier tests
// seeded bare emails, a row shape the battery never writes.
func TestEraseReachesTaggedTokens(t *testing.T) {
	rig := newEraseRig(t)
	links, err := NewSQLMagicLinkTokenStore(rig.db)
	if err != nil {
		t.Fatalf("token store: %v", err)
	}
	initAuthManager(t, rig.config(),
		NewCorePlugin(),
		NewMagicLinkPlugin(MagicLinkConfig{TokenStore: links, DevMode: true}),
		NewPasswordResetPlugin(PasswordResetConfig{TokenStore: links, DevMode: true}),
		NewEmailVerificationPlugin(EmailVerificationConfig{TokenStore: links, DevMode: true}),
	)

	mint := func(email string) string {
		t.Helper()
		u, err := rig.users.CreateUser(context.Background(), email, "unused-hash", []string{"user"})
		if err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		id := u.GetID()
		mintPurposeTokens(t, links, email, purposeMagicLink)
		mintPurposeTokens(t, links, id, purposeReset, purposeVerify)
		return id
	}
	victim := mint("victim@erase.example")
	keeper := mint("keeper@erase.example")
	count := func(payload string) int {
		t.Helper()
		return countRows(t, rig.db, "magic_link_tokens WHERE email = ?", payload)
	}

	rig.erase(t, victim)
	for _, payload := range []string{"magiclink:victim@erase.example", "pwreset:" + victim, "verify:" + victim} {
		if n := count(payload); n != 0 {
			t.Errorf("token %q survived the erasure (%d row)", payload, n)
		}
	}
	for _, payload := range []string{"magiclink:keeper@erase.example", "pwreset:" + keeper, "verify:" + keeper} {
		if n := count(payload); n != 1 {
			t.Errorf("keeper token %q: %d rows, want 1", payload, n)
		}
	}
}
