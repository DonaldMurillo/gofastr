package auth

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func (m mailTap) Send(_ context.Context, to, body string) error {
	m.ch <- invitedMail{to, body}
	return nil
}

type addressRig struct {
	db    *sql.DB
	store *EntityUserStore
	links *MagicLinkPlugin
	reset *PasswordResetPlugin
	mgr   *AuthManager
	mail  mailTap
	r     *router.Router
}

func newAddressRig(t *testing.T, canonicalize func(string) (string, error)) *addressRig {
	t.Helper()
	f := &addressRig{db: sqltest.OpenMemory(t), mail: mailTap{ch: make(chan invitedMail, 8)}}
	f.store = NewEntityUserStore(f.db, "accounts")
	if err := f.store.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mgr = New(AuthConfig{JWTSecret: "change-address-test-secret", SessionTTL: time.Hour, SessionCookie: "session_id", UserStore: f.store, AllowInMemoryStores: true, CanonicalizeEmail: canonicalize})
	f.links = NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "https://app.test", EmailSender: f.mail})
	f.reset = NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "https://app.test", EmailSender: f.mail})
	f.mgr.Use(NewCorePlugin()).Use(f.links).Use(f.reset)
	if err := f.mgr.Init(nil); err != nil {
		t.Fatal(err)
	}
	f.r = router.New()
	f.mgr.RegisterRoutes(f.r)
	t.Cleanup(func() { _ = f.mgr.OnStop(context.Background()) })
	return f
}

func (f *addressRig) post(path, body string) *httptest.ResponseRecorder {
	req, rec := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)), httptest.NewRecorder()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	f.r.ServeHTTP(rec, req)
	return rec
}

// tx runs fn as the documented recipes do, in a transaction of the app's.
func (f *addressRig) tx(t *testing.T, fn func(*sql.Tx) error) error {
	t.Helper()
	tx, err := f.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (f *addressRig) resetLink(t *testing.T, address string) string {
	t.Helper()
	if got := f.post("/auth/forgot-password", `{"email":"`+address+`"}`).Code; got != http.StatusOK {
		t.Fatalf("forgot-password answers %d", got)
	}
	u, err := url.Parse(f.mail.one(t).body)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("token")
}

// The recipe in auth.md: an address change, then WithdrawMailedSignIns. The old mailbox gets no way back in.
func TestAnAddressChangeEndsTheOldMailboxesResetLink(t *testing.T) {
	f, ctx := newAddressRig(t, nil), context.Background()
	u, err := f.store.CreateUserNoPassword(ctx, "old@client.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.store.CreateUserNoPassword(ctx, "other@client.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	old, others := f.resetLink(t, "old@client.test"), f.resetLink(t, other.GetEmail())
	if err := f.tx(t, func(tx *sql.Tx) error { return f.store.ChangeEmailTx(ctx, tx, u.GetID(), "new@client.test") }); err != nil {
		t.Fatal(err)
	}
	if err := f.mgr.WithdrawMailedSignIns(ctx, u.GetID(), "old@client.test"); err != nil {
		t.Fatal(err)
	}
	const password = `"password":"correct horse battery"`
	if got := f.post("/auth/reset-password", `{"token":"`+old+`",`+password+`}`).Code; got != http.StatusUnauthorized {
		t.Errorf("the old mailbox's link answers %d, want 401", got)
	}
	if got := f.post("/auth/login", `{"email":"new@client.test",`+password+`}`).Code; got == http.StatusOK {
		t.Error("the old mailbox set the password of the account")
	}
	for token, whose := range map[string]string{others: "another account's", f.resetLink(t, "new@client.test"): "the new mailbox's"} {
		if got := f.post("/auth/reset-password", `{"token":"`+token+`",`+password+`}`).Code; got != http.StatusOK {
			t.Errorf("%s link answers %d", whose, got)
		}
	}
	if err := f.mgr.WithdrawMailedSignIns(ctx, "", "old@client.test"); err == nil {
		t.Error("a call without the account's id says the links ended")
	}
	f.reset.store = struct{ MagicLinkTokenStore }{NewMemoryMagicLinkTokenStore()}
	if err := f.mgr.WithdrawMailedSignIns(ctx, u.GetID(), "old@client.test"); err == nil {
		t.Error("a store that cannot withdraw a reset link was not reported")
	}
}

// changeOnMint changes the account's address, and withdraws, as a reset link is minted.
type changeOnMint struct {
	*MemoryMagicLinkTokenStore
	before func()
}

func (s *changeOnMint) CreateToken(ctx context.Context, payload string, ttl time.Duration) (string, error) {
	if s.before != nil && strings.HasPrefix(payload, string(purposeReset)) {
		s.before()
	}
	return s.MemoryMagicLinkTokenStore.CreateToken(ctx, payload, ttl)
}

func TestAResetAskedForDuringAnAddressChangeMailsNothing(t *testing.T) {
	f, ctx := newAddressRig(t, nil), context.Background()
	u, err := f.store.CreateUserNoPassword(ctx, "old@client.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	tokens := &changeOnMint{MemoryMagicLinkTokenStore: NewMemoryMagicLinkTokenStore()}
	tokens.before = func() {
		if err := f.tx(t, func(tx *sql.Tx) error { return f.store.ChangeEmailTx(ctx, tx, u.GetID(), "new@client.test") }); err != nil {
			t.Error(err)
		}
		if err := f.mgr.WithdrawMailedSignIns(ctx, u.GetID(), "old@client.test"); err != nil {
			t.Error(err)
		}
	}
	f.reset.store = tokens
	if got := f.post("/auth/forgot-password", `{"email":"old@client.test"}`).Code; got != http.StatusOK {
		t.Fatalf("it answers %d", got)
	}
	select {
	case got := <-f.mail.ch:
		t.Fatalf("a link to the account went to %q", got.to)
	case <-time.After(100 * time.Millisecond):
	}
	if n, _, err := purgePurposeTokens(ctx, tokens, purposeReset, u.GetID()); err != nil || n != 0 {
		t.Errorf("%d links are left, %v", n, err)
	}
}

func TestTxAccountWritesStoreTheCanonicalAddress(t *testing.T) {
	plus := func(s string) (string, error) {
		s = strings.ToLower(strings.TrimSpace(s))
		if name, rest, ok := strings.Cut(s, "+"); ok {
			_, host, _ := strings.Cut(rest, "@")
			s = name + "@" + host
		}
		return s, nil
	}
	for _, tc := range []canonicalCase{
		{"default", " Elena@Client.test", "elena@client.test", "Elena.R@Client.test ", "elena.r@client.test", nil},
		{"own rule", "Elena+portal@Client.test", "elena@client.test", "E+new@Client.test", "e@client.test", plus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAddressRig(t, tc.rule)
			id := f.createsCanonical(t, tc)
			f.movesCanonical(t, tc, id)
			f.refusesEmpty(t, id)
		})
	}
}

type canonicalCase struct {
	name, typed, stored, moved, lands string
	rule                              func(string) (string, error)
}

func (f *addressRig) create(t *testing.T, email string) (u User, err error) {
	t.Helper()
	err = f.tx(t, func(tx *sql.Tx) (err error) {
		u, err = f.store.CreateUserNoPasswordTx(context.Background(), tx, email, nil)
		return err
	})
	return u, err
}

func (f *addressRig) change(t *testing.T, id, email string) error {
	t.Helper()
	return f.tx(t, func(tx *sql.Tx) error { return f.store.ChangeEmailTx(context.Background(), tx, id, email) })
}

func (f *addressRig) createsCanonical(t *testing.T, tc canonicalCase) string {
	t.Helper()
	u, err := f.create(t, tc.typed)
	if err != nil || u.GetEmail() != tc.stored {
		t.Fatalf("created %v, %v", u, err)
	}
	if _, err := f.links.CreateLink(context.Background(), tc.typed, MagicLinkOptions{}); err != nil {
		t.Errorf("a link for the address as typed: %v", err)
	}
	if _, err := f.create(t, tc.stored); !errors.Is(err, ErrEmailTaken) {
		t.Errorf("a second account for one address: %v", err)
	}
	if _, err := f.store.CreateUserNoPassword(context.Background(), tc.typed, nil); !errors.Is(err, ErrEmailTaken) {
		t.Errorf("a second account outside a transaction: %v", err)
	}
	return u.GetID()
}

func (f *addressRig) movesCanonical(t *testing.T, tc canonicalCase, id string) {
	t.Helper()
	if err := f.change(t, id, tc.moved); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.FindByEmail(context.Background(), tc.lands); err != nil {
		t.Errorf("the account is not under %q: %v", tc.lands, err)
	}
	if _, err := f.links.CreateLink(context.Background(), tc.moved, MagicLinkOptions{}); err != nil {
		t.Errorf("a link for the new address as typed: %v", err)
	}
}

func (f *addressRig) refusesEmpty(t *testing.T, id string) {
	t.Helper()
	for _, empty := range []string{"", "  "} {
		if err := f.change(t, id, empty); err == nil {
			t.Errorf("an account moved to %q", empty)
		}
		if _, err := f.create(t, empty); err == nil {
			t.Errorf("an account was created for %q", empty)
		}
	}
}
