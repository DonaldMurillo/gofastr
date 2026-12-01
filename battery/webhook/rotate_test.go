package webhook

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// capture records each delivery's headers and body.
type capture struct {
	mu   sync.Mutex
	reqs []captured
}

type captured struct {
	h    http.Header
	body []byte
}

func (c *capture) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.reqs = append(c.reqs, captured{h: r.Header.Clone(), body: body})
		c.mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (c *capture) last(t *testing.T) captured {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.reqs) == 0 {
		t.Fatal("no delivery arrived")
	}
	return c.reqs[len(c.reqs)-1]
}

// verifies reports whether secret verifies the delivery through the primary
// header alone and through VerifyRequest (either header).
func (r captured) verifies(secret string) (primary, either bool) {
	ev, id := r.h.Get(EventHeader), r.h.Get(DeliveryIDHeader)
	tol := 24 * time.Hour
	return VerifyTimestamped(secret, r.h.Get(SignatureHeader), ev, id, r.body, tol),
		VerifyRequest(secret, r.h, ev, id, r.body, tol)
}

func rotationManager(t *testing.T, sig *SignatureFormat) (*Manager, Subscriber, *capture) {
	t.Helper()
	c := &capture{}
	srv := c.server(t)
	m := New(NewMemoryStore(), Options{AllowPrivateNetworks: true, Signature: sig})
	sub, err := m.Subscribe(context.Background(), Subscriber{URL: srv.URL, Secret: "old-secret"})
	if err != nil {
		t.Fatal(err)
	}
	return m, sub, c
}

func deliverOne(t *testing.T, m *Manager) {
	t.Helper()
	ctx := context.Background()
	if n, err := m.Publish(ctx, "order.paid", []byte(`{"id":1}`)); err != nil || n != 1 {
		t.Fatalf("Publish = %d, %v", n, err)
	}
	m.tick(ctx)
}

// While a rotation overlaps, the primary header stays signed with the old
// secret, so a receiver that has not switched keeps verifying, and the next
// header is signed with the new one; after the overlap only the new secret
// signs.
func TestRotationOverlapSignsWithBothSecrets(t *testing.T) {
	m, sub, c := rotationManager(t, nil)
	start := time.Now()
	m.nowFn = func() time.Time { return start }
	rotated, err := m.RotateSecret(context.Background(), sub.ID, "new-secret", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if rotated.Secret != "new-secret" || rotated.PreviousSecret != "old-secret" || !rotated.PreviousSecretUntil.Equal(start.Add(time.Hour)) {
		t.Fatalf("rotated = %+v", rotated)
	}
	deliverOne(t, m)
	during := c.last(t)
	if during.h.Get(NextSignatureHeader) == "" {
		t.Fatal("no next signature during the overlap")
	}
	if p, _ := during.verifies("old-secret"); !p {
		t.Error("the old secret does not verify the primary header during the overlap")
	}
	if p, either := during.verifies("new-secret"); p || !either {
		t.Errorf("new secret: primary %v (want false), either %v (want true)", p, either)
	}

	m.nowFn = func() time.Time { return start.Add(time.Hour) }
	deliverOne(t, m)
	after := c.last(t)
	if after.h.Get(NextSignatureHeader) != "" {
		t.Error("a next signature after the overlap ended")
	}
	if p, _ := after.verifies("new-secret"); !p {
		t.Error("the new secret does not verify the primary header after the overlap")
	}
	if _, either := after.verifies("old-secret"); either {
		t.Error("the old secret still verifies after the overlap")
	}
}

// A zero overlap, or a format with no NextHeader, switches at once.
func TestRotationWithoutOverlapSwitchesAtOnce(t *testing.T) {
	custom := SignatureFormat{Header: "X-Acme-Sig", TimestampHeader: "X-Acme-Ts", Signed: "{timestamp}.{body}"}
	for name, tc := range map[string]struct {
		sig     *SignatureFormat
		overlap time.Duration
	}{
		"zero overlap":   {nil, 0},
		"no next header": {&custom, time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			m, sub, c := rotationManager(t, tc.sig)
			rotated, err := m.RotateSecret(context.Background(), sub.ID, "new-secret", tc.overlap)
			if err != nil {
				t.Fatal(err)
			}
			if rotated.PreviousSecret != "" {
				t.Errorf("PreviousSecret = %q, want none", rotated.PreviousSecret)
			}
			deliverOne(t, m)
			got := c.last(t)
			if got.h.Get(NextSignatureHeader) != "" {
				t.Error("a next signature without an overlap")
			}
			f := defaultSignatureFormat
			if tc.sig != nil {
				f = *tc.sig
			}
			if !f.Verify("new-secret", got.h, got.body, time.Minute) || f.Verify("old-secret", got.h, got.body, time.Minute) {
				t.Error("the delivery is not signed with the new secret alone")
			}
		})
	}
}

func TestRotationRefusals(t *testing.T) {
	m, sub, _ := rotationManager(t, nil)
	ctx := context.Background()
	for name, tc := range map[string]struct {
		next    string
		overlap time.Duration
	}{
		"negative overlap": {"n", -time.Second},
		"overlap too long": {"n", MaxRotationOverlap + time.Second},
		"same secret":      {"old-secret", time.Hour},
		"empty secret":     {"", time.Hour},
	} {
		if _, err := m.RotateSecret(ctx, sub.ID, tc.next, tc.overlap); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: err = %v, want ErrRefused", name, err)
		}
	}
	if _, err := m.RotateSecret(ctx, "missing", "n", 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown id: err = %v", err)
	}
	got, _ := m.store.GetSubscriber(ctx, sub.ID)
	if got.Secret != "old-secret" || got.PreviousSecret != "" {
		t.Errorf("a refused rotation changed the subscriber: %+v", got)
	}
}

// RotateSecretIn reaches only a subscriber of the caller's scope.
func TestRotateSecretInRefusesOtherScopes(t *testing.T) {
	m := New(NewMemoryStore(), Options{Scoped: true})
	ctx := context.Background()
	alice := Scope{Owner: "alice"}
	sub, err := m.SubscribeIn(ctx, alice, Subscriber{URL: "https://example.com/h", Secret: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.RotateSecretIn(ctx, Scope{Owner: "bob"}, sub.ID, "evil", 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("bob's rotate = %v, want ErrNotFound", err)
	}
	if got, _ := m.SubscriberIn(ctx, alice, sub.ID); got.Secret != "s1" {
		t.Error("another scope rotated alice's secret")
	}
}

// Every store keeps the previous secret and its deadline, and the SQL store
// seals the previous secret like the current one.
func TestPreviousSecretRoundTripsOnEveryStore(t *testing.T) {
	until := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		sub := Subscriber{ID: "r1", URL: "https://example.com/h", Secret: "cur", Events: []string{"*"}, Active: true,
			PreviousSecret: "prev", PreviousSecretUntil: until}
		if err := s.AddSubscriber(ctx, sub); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetSubscriber(ctx, "r1")
		if err != nil || got == nil {
			t.Fatalf("GetSubscriber = %v, %v", got, err)
		}
		if got.PreviousSecret != "prev" || !got.PreviousSecretUntil.Equal(until) {
			t.Errorf("read back previous = %q until %v", got.PreviousSecret, got.PreviousSecretUntil)
		}
		sub.PreviousSecret, sub.PreviousSecretUntil = "", time.Time{}
		if err := s.AddSubscriber(ctx, sub); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.GetSubscriber(ctx, "r1"); got.PreviousSecret != "" || !got.PreviousSecretUntil.IsZero() {
			t.Errorf("a cleared previous secret read back as %q until %v", got.PreviousSecret, got.PreviousSecretUntil)
		}
	})

	db := scopeTestDB(t)
	codec, err := NewAESGCMSecretCodec([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewSQLStore(db, WithSQLSecretCodec(codec))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.AddSubscriber(ctx, Subscriber{ID: "sealed", URL: "https://example.com/h", Secret: "cur",
		Active: true, PreviousSecret: "previous-plaintext", PreviousSecretUntil: until}); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := db.QueryRow("SELECT previous_secret FROM webhook_subscribers WHERE id = 'sealed'").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw == "" || strings.Contains(raw, "previous-plaintext") {
		t.Errorf("previous_secret stored as %q, want it sealed", raw)
	}
	if got, _ := store.GetSubscriber(ctx, "sealed"); got.PreviousSecret != "previous-plaintext" {
		t.Errorf("sealed previous secret read back as %q", got.PreviousSecret)
	}
}

// The inbound verifier and SignatureFormat.Verify accept the next header,
// and a format may not name its next header twice.
func TestVerifiersAcceptTheNextHeader(t *testing.T) {
	body := []byte(`{"a":1}`)
	ts := time.Now().Unix()
	h := http.Header{}
	h.Set(EventHeader, "order.paid")
	h.Set(DeliveryIDHeader, "d1")
	h.Set("X-GoFastr-Timestamp", strconv.FormatInt(ts, 10))
	h.Set(SignatureHeader, SignWithTimestamp("old", ts, "order.paid", "d1", body))
	h.Set(NextSignatureHeader, SignWithTimestamp("new", ts, "order.paid", "d1", body))
	req := httptest.NewRequest(http.MethodPost, "/in", nil)
	req.Header = h
	for _, secret := range []string{"old", "new"} {
		if err := TimestampedVerifier(secret, time.Minute)(req, body); err != nil {
			t.Errorf("TimestampedVerifier(%s) = %v", secret, err)
		}
		if !defaultSignatureFormat.Verify(secret, h, body, time.Minute) {
			t.Errorf("Verify(%s) refused", secret)
		}
	}
	if err := TimestampedVerifier("other", time.Minute)(req, body); err == nil {
		t.Error("a third secret verified")
	}
	bad := defaultSignatureFormat
	bad.NextHeader = SignatureHeader
	if bad.Validate() == nil {
		t.Error("a NextHeader equal to Header passed Validate")
	}
}
