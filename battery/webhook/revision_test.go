package webhook

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// Every store bumps a subscriber's revision on each write, writes a
// subscriber read earlier only while the record is still at its revision,
// and writes a zero revision unconditionally.
func TestSubscriberRevisionGuardsStaleWritesOnEveryStore(t *testing.T) {
	check := func(t *testing.T, s Store, scope Scope) {
		ctx := context.Background()
		base := Subscriber{ID: "r1", URL: "https://example.com/h", Secret: "x", Events: []string{"*"}, Active: true,
			Owner: scope.Owner, Tenant: scope.Tenant, Created: time.Now()}
		if err := s.AddSubscriber(ctx, base); err != nil {
			t.Fatal(err)
		}
		a, _ := s.GetSubscriber(ctx, "r1")
		b, _ := s.GetSubscriber(ctx, "r1")
		if a == nil || a.Revision != 1 {
			t.Fatalf("revision after the first write = %+v", a)
		}
		a.URL = "https://example.com/a"
		if err := s.AddSubscriber(ctx, *a); err != nil {
			t.Fatalf("write at the current revision = %v", err)
		}
		b.URL = "https://example.com/stale"
		if err := s.AddSubscriber(ctx, *b); !errors.Is(err, ErrConflict) {
			t.Errorf("write at a stale revision = %v, want ErrConflict", err)
		}
		if got, _ := s.GetSubscriber(ctx, "r1"); got.URL != "https://example.com/a" || got.Revision != 2 {
			t.Errorf("after the stale write = %s at revision %d, want /a at 2", got.URL, got.Revision)
		}
		blind := base
		blind.URL = "https://example.com/blind"
		if err := s.AddSubscriber(ctx, blind); err != nil {
			t.Errorf("a zero-revision write = %v", err)
		}
		if got, _ := s.GetSubscriber(ctx, "r1"); got.URL != "https://example.com/blind" || got.Revision != 3 {
			t.Errorf("after the blind write = %s at revision %d, want /blind at 3", got.URL, got.Revision)
		}
		ghost := base
		ghost.ID, ghost.Revision = "never-stored", 4
		if err := s.AddSubscriber(ctx, ghost); !errors.Is(err, ErrConflict) {
			t.Errorf("a revisioned write of a missing id = %v, want ErrConflict", err)
		}
		if got, _ := s.GetSubscriber(ctx, "never-stored"); got != nil {
			t.Error("a revisioned write of a missing id stored it")
		}
		if scope.IsGlobal() {
			return
		}
		moved, _ := s.GetSubscriber(ctx, "r1")
		moved.Owner, moved.Tenant = "someone-else", ""
		if err := s.AddSubscriber(ctx, *moved); !errors.Is(err, ErrScopeChange) {
			t.Errorf("a revisioned write into another scope = %v, want ErrScopeChange", err)
		}
	}
	eachScopedStore(t, func(t *testing.T, s ScopedStore) { check(t, s, Scope{Owner: "a", Tenant: "t1"}) })
	t.Run("sqlite-unscoped", func(t *testing.T) {
		s, err := NewSQLStore(scopeTestDB(t), WithSQLAllowPlaintext())
		if err != nil {
			t.Fatal(err)
		}
		check(t, s, Scope{})
	})
}

// A Subscribe of a subscriber read before a rotation cannot put the old
// secret back.
func TestStaleSubscribeCannotRevertARotation(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		m := New(s, Options{Scoped: true})
		sub, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "old"})
		if err != nil {
			t.Fatal(err)
		}
		stale, err := m.SubscriberIn(ctx, Scope{Owner: "a"}, sub.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.RotateSecret(ctx, sub.ID, "new", 0); err != nil {
			t.Fatal(err)
		}
		stale.Events = []string{"order.paid"}
		if _, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, stale); !errors.Is(err, ErrConflict) {
			t.Errorf("stale Subscribe = %v, want ErrConflict", err)
		}
		if got, _ := s.GetSubscriber(ctx, sub.ID); got.Secret != "new" {
			t.Errorf("the stale write reverted the rotation: secret %q", got.Secret)
		}
	})
}

// interleavingStore lets another writer change a subscriber between a
// caller's read and write, once.
type interleavingStore struct {
	*MemoryStore
	armed atomic.Bool
	write func(Subscriber)
}

func (s *interleavingStore) GetSubscriber(ctx context.Context, id string) (*Subscriber, error) {
	sub, err := s.MemoryStore.GetSubscriber(ctx, id)
	if sub != nil && s.armed.CompareAndSwap(true, false) {
		other := *sub
		s.write(other)
	}
	return sub, err
}

// RotateSecret reads again and reapplies when another write lands between
// its read and its write, keeping both changes.
func TestRotateSecretRetriesOnConflict(t *testing.T) {
	ctx := context.Background()
	store := &interleavingStore{MemoryStore: NewMemoryStore()}
	m := New(store, Options{})
	sub, err := m.Subscribe(ctx, Subscriber{URL: "https://example.com/h", Secret: "old"})
	if err != nil {
		t.Fatal(err)
	}
	store.write = func(other Subscriber) {
		other.Events = []string{"order.paid"}
		if err := store.MemoryStore.AddSubscriber(ctx, other); err != nil {
			t.Error(err)
		}
	}
	store.armed.Store(true)
	if _, err := m.RotateSecret(ctx, sub.ID, "new", 0); err != nil {
		t.Fatalf("RotateSecret over an interleaved write = %v", err)
	}
	got, _ := store.MemoryStore.GetSubscriber(ctx, sub.ID)
	if got.Secret != "new" || len(got.Events) != 1 || got.Events[0] != "order.paid" {
		t.Errorf("after the retry = secret %q events %v, want both changes", got.Secret, got.Events)
	}
}

// Subscribe refuses a previous secret that is not storable text or that
// would keep signing past MaxRotationOverlap, and a negative revision.
func TestSubscribeRefusesBadRotationState(t *testing.T) {
	m := New(NewMemoryStore(), Options{})
	ctx := context.Background()
	for name, sub := range map[string]Subscriber{
		"nul previous":  {PreviousSecret: "old\x00", PreviousSecretUntil: time.Now().Add(time.Hour)},
		"far overlap":   {PreviousSecret: "old", PreviousSecretUntil: time.Now().Add(MaxRotationOverlap + time.Hour)},
		"negative rev":  {Revision: -1},
		"invalid utf-8": {PreviousSecret: "\xff", PreviousSecretUntil: time.Now().Add(time.Hour)},
	} {
		sub.URL, sub.Secret = "https://example.com/h", "x"
		if _, err := m.Subscribe(ctx, sub); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: Subscribe = %v, want ErrRefused", name, err)
		}
	}
	if subs, _ := m.Subscribers(ctx); len(subs) != 0 {
		t.Errorf("refused subscribers were stored: %d", len(subs))
	}
}

// An expired previous secret is dropped on read without being decoded, so
// a codec key retired after the overlap cannot break the lookup.
func TestExpiredPreviousSecretIsNotDecoded(t *testing.T) {
	ctx := context.Background()
	db := scopeTestDB(t)
	oldKey, err := NewAESGCMSecretCodec([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	newKey, err := NewAESGCMSecretCodec([]byte("fedcba9876543210fedcba9876543210"))
	if err != nil {
		t.Fatal(err)
	}
	old, err := NewSQLStore(db, WithSQLSecretCodec(oldKey))
	if err != nil {
		t.Fatal(err)
	}
	for id, until := range map[string]time.Time{"expired": time.Now().Add(-time.Minute), "live": time.Now().Add(time.Hour)} {
		if err := old.AddSubscriber(ctx, Subscriber{ID: id, URL: "https://example.com/h", Secret: "s", Events: []string{"*"},
			Active: true, PreviousSecret: "p", PreviousSecretUntil: until, Created: time.Now()}); err != nil {
			t.Fatal(err)
		}
		resealed, _ := newKey.Encode("s")
		if _, err := db.Exec("UPDATE webhook_subscribers SET secret = ? WHERE id = ?", resealed, id); err != nil {
			t.Fatal(err)
		}
	}
	current, err := NewSQLStore(db, WithSQLSecretCodec(newKey))
	if err != nil {
		t.Fatal(err)
	}
	got, err := current.GetSubscriber(ctx, "expired")
	if err != nil || got == nil || got.Secret != "s" || got.PreviousSecret != "" || !got.PreviousSecretUntil.IsZero() {
		t.Errorf("subscriber with an expired previous secret under a new key = %+v, %v", got, err)
	}
	if _, err := current.GetSubscriber(ctx, "live"); err == nil {
		t.Error("a live previous secret sealed with a retired key decoded: the test does not reach the decode")
	}
}

// A credential may not ride a custom format's NextHeader: Subscribe refuses
// it, and a stored one is refused at send without the request going out.
func TestAuthOnNextHeaderIsRefused(t *testing.T) {
	f := SignatureFormat{Header: "X-Acme-Sig", TimestampHeader: "X-Acme-Ts", Signed: "{timestamp}.{body}", NextHeader: "X-Acme-Sig-Next"}
	c := &capture{}
	srv := c.server(t)
	m := New(NewMemoryStore(), Options{AllowPrivateNetworks: true, AllowPlaintextAuth: true, Signature: &f})
	ctx := context.Background()
	bad := Subscriber{URL: srv.URL, Secret: "x", Auth: Auth{Kind: AuthAPIKey, Token: "k", Header: "x-acme-sig-next"}}
	if _, err := m.Subscribe(ctx, bad); !errors.Is(err, errAuthOnSignatureHeader) {
		t.Errorf("Subscribe with the key on NextHeader = %v", err)
	}
	bad.ID, bad.Active, bad.Events = "stored", true, []string{"*"}
	if err := m.store.AddSubscriber(ctx, bad); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Publish(ctx, "order.paid", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	ds, _ := m.store.ListDeliveries(ctx, "stored", 0)
	m.attempt(ctx, ds[0])
	if len(c.reqs) != 0 {
		t.Error("a delivery with the key on NextHeader was sent")
	}
	ds, _ = m.store.ListDeliveries(ctx, "stored", 0)
	if ds[0].LastError != errAuthOnSignatureHeader.Error() {
		t.Errorf("stored delivery error = %q", ds[0].LastError)
	}
}

// VerifyRequest reads the caller's headers without changing them.
func TestVerifyRequestLeavesHeadersUnchanged(t *testing.T) {
	h := http.Header{}
	h.Set(SignatureHeader, "t=1,v1=00")
	before := h.Clone()
	VerifyRequest("secret", h, "order.paid", "d1", []byte(`{}`), time.Minute)
	if len(h) != len(before) || h.Get(EventHeader) != "" || h.Get(DeliveryIDHeader) != "" {
		t.Errorf("VerifyRequest changed the caller's headers: %v", h)
	}
}
