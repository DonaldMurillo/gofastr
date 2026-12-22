package webhookapi

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/webhook"
	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

// raw sends body with exactly the given headers, none added.
func (e *env) raw(c caller, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req = req.WithContext(c.ctx(req.Context()))
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

// A cross-site form post is refused before any route runs, the bodyless
// ones (test, replay) included, and changes nothing.
func TestCrossSiteFormPostsAreRefused(t *testing.T) {
	e := newEnv(t, nil)
	id := e.create(alice, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`)["id"].(string)
	ctx := context.Background()
	dead := webhook.Delivery{ID: "dead1", SubscriberID: id, Event: "order.paid", Payload: []byte(`{}`), Status: webhook.StatusDead}
	if err := e.store.AddDelivery(ctx, dead); err != nil {
		t.Fatal(err)
	}
	forged := map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}
	for _, path := range crossSitePaths(id) {
		if rec := e.raw(alice, http.MethodPost, path, "", forged); rec.Code != http.StatusForbidden {
			t.Errorf("cross-site form POST %s = %d, want 403", path, rec.Code)
		}
	}
	if rec := e.raw(alice, http.MethodPost, "/webhooks", "url=https://evil.example&events=order.paid", forged); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site form create = %d, want 403", rec.Code)
	}
	if ds, _ := e.store.ListDeliveries(ctx, id, 0); len(ds) != 1 || ds[0].Status != webhook.StatusDead {
		t.Errorf("a refused cross-site post changed the deliveries: %+v", ds)
	}
}

var crossSitePaths = func(id string) []string {
	return []string{"/webhooks/" + id + "/test", "/webhooks/" + id + "/deliveries/dead1/replay", "/webhooks/" + id + "/rotate-secret"}
}

// The routes read only a JSON body of at most 64 KiB.
func TestBodyGuards(t *testing.T) {
	e := newEnv(t, nil)
	for _, ct := range []string{"text/plain", "application/x-www-form-urlencoded", ""} {
		rec := e.raw(alice, http.MethodPost, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`, map[string]string{"Content-Type": ct})
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("create as %q = %d, want 415", ct, rec.Code)
		}
	}
	huge := `{"url":"https://example.com/h","events":["order.paid"],"x":"` + strings.Repeat("a", 64<<10) + `"}`
	if rec := e.raw(alice, http.MethodPost, "/webhooks", huge, map[string]string{"Content-Type": "application/json"}); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("a body over 64 KiB = %d, want 413", rec.Code)
	}
	if all, _ := e.store.ListSubscribers(context.Background()); len(all) != 0 {
		t.Errorf("a refused body stored %d webhooks", len(all))
	}
}

// A body that fails to read is 400 and stores nothing; 413 is only for one
// past the cap.
func TestBodyReadFailureNamesTheUnreadableBody(t *testing.T) {
	e := newEnv(t, nil)
	id := e.create(alice, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`)["id"].(string)
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/webhooks"},
		{http.MethodPatch, "/webhooks/" + id},
		{http.MethodPost, "/webhooks/" + id + "/rotate-secret"},
	} {
		body := io.MultiReader(strings.NewReader(`{"url":`), iotest.ErrReader(errors.New("malformed chunked encoding")))
		req := httptest.NewRequest(c.method, c.path, body)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, req.WithContext(alice.ctx(req.Context())))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"reason":"body_unreadable"`) {
			t.Errorf("%s %s with a body that fails to read = %d %s, want 400 body_unreadable", c.method, c.path, rec.Code, rec.Body)
		}
	}
	if all, _ := e.store.ListSubscribers(context.Background()); len(all) != 1 {
		t.Errorf("a refused body left %d webhooks, want the 1 made before", len(all))
	}
}

// A user-entered URL must be https unless Config.AllowHTTP says otherwise.
func TestUserURLsMustBeHTTPS(t *testing.T) {
	e := newEnv(t, nil)
	if got := e.do(alice, http.MethodPost, "/webhooks", `{"url":"http://example.com/h","events":["order.paid"]}`); got.code != http.StatusBadRequest {
		t.Errorf("create with http = %d %s, want 400", got.code, got.raw)
	}
	id := e.create(alice, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`)["id"].(string)
	if got := e.do(alice, http.MethodPatch, "/webhooks/"+id, `{"url":"http://example.com/h"}`); got.code != http.StatusBadRequest {
		t.Errorf("patch to http = %d %s, want 400", got.code, got.raw)
	}
	dev := newEnv(t, func(c *Config) { c.AllowHTTP = true })
	dev.create(alice, "/webhooks", `{"url":"http://example.com/h","events":["order.paid"]}`)
}

// Every answer, the create answer that carries the secret above all, is
// marked no-store.
func TestEveryAnswerIsNoStore(t *testing.T) {
	e := newEnv(t, nil)
	id := e.create(alice, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`)["id"].(string)
	for _, req := range []struct{ method, path, body string }{
		{http.MethodPost, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`},
		{http.MethodGet, "/webhooks", ""},
		{http.MethodGet, "/webhooks/events", ""},
		{http.MethodGet, "/webhooks/" + id, ""},
		{http.MethodGet, "/webhooks/" + id + "/deliveries", ""},
		{http.MethodGet, "/webhooks/missing", ""},
	} {
		headers := map[string]string{}
		if req.body != "" {
			headers["Content-Type"] = "application/json"
		}
		if rec := e.raw(alice, req.method, req.path, req.body, headers); rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s Cache-Control = %q, want no-store", req.method, req.path, rec.Header().Get("Cache-Control"))
		}
	}
	if rec := e.raw(caller{}, http.MethodGet, "/webhooks", "", nil); rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("the 401 answer is not no-store")
	}
}

// A refused address is answered with a fixed detail, never the address the
// host resolved to.
func TestAddressRefusalHidesTheResolvedAddress(t *testing.T) {
	e := newEnv(t, nil)
	literal := e.do(alice, http.MethodPost, "/webhooks", `{"url":"https://10.1.2.3/h","events":["order.paid"]}`)
	if literal.code != http.StatusBadRequest || !strings.Contains(literal.raw, "the URL points to a private or internal address") {
		t.Errorf("a literal internal address = %d %s, want 400 with the fixed detail", literal.code, literal.raw)
	}
	host, err := os.Hostname()
	if err != nil || host == "" || netguard.IsInternalName(host) {
		t.Skip("no usable host name")
	}
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 || !netguard.IsInternal(ips[0]) {
		t.Skipf("host name %q does not resolve to an internal address", host)
	}
	got := e.do(alice, http.MethodPost, "/webhooks", `{"url":"https://`+host+`/h","events":["order.paid"]}`)
	if got.code != http.StatusBadRequest {
		t.Fatalf("create = %d %s, want 400", got.code, got.raw)
	}
	for _, ip := range ips {
		if strings.Contains(got.raw, ip.String()) {
			t.Errorf("the refusal names the resolved address %s: %s", ip, got.raw)
		}
	}
}

// A delivery the dial-time guard refused (a host that resolved to an
// internal address after create) shows a fixed last error in the
// deliveries answer, never the address.
func TestDeliveriesHideARefusedAddress(t *testing.T) {
	e := newEnv(t, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	ctx := context.Background()
	if err := e.store.AddSubscriber(ctx, webhook.Subscriber{ID: "rebound", URL: srv.URL, Secret: "x",
		Events: []string{"order.paid"}, Active: true, Owner: alice.user, Tenant: alice.tenant}); err != nil {
		t.Fatal(err)
	}
	if got := e.do(alice, http.MethodPost, "/webhooks/rebound/test", ""); got.code != http.StatusAccepted {
		t.Fatalf("test = %d %s", got.code, got.raw)
	}
	e.mgr.Start()
	deadline := time.Now().Add(10 * time.Second)
	for {
		ds, _ := e.store.ListDeliveries(ctx, "rebound", 0)
		if len(ds) == 1 && ds[0].LastError != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the delivery was never attempted")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := e.mgr.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	got := e.do(alice, http.MethodGet, "/webhooks/rebound/deliveries", "")
	if got.code != http.StatusOK || !strings.Contains(got.raw, "the URL points to a private or internal address") {
		t.Fatalf("deliveries = %d %s, want the fixed last error", got.code, got.raw)
	}
	if ip := regexp.MustCompile(`\d{1,3}(\.\d{1,3}){3}|::1`).FindString(got.raw); ip != "" {
		t.Errorf("the deliveries answer names the address %s: %s", ip, got.raw)
	}
}

// New refuses route prefixes the mux cannot serve side by side.
func TestNewRefusesPrefixesThatCollide(t *testing.T) {
	e := newEnv(t, nil)
	for _, c := range []Config{
		{Prefix: "/"},
		{Prefix: "//"},
		{TenantRoutes: true, TenantPrefix: "/"},
		{TenantRoutes: true, Prefix: "/webhooks", TenantPrefix: "/webhooks/tenant"},
		{TenantRoutes: true, Prefix: "/hooks/user", TenantPrefix: "/hooks"},
	} {
		c.Manager, c.Events = e.mgr, catalog
		if _, err := New(c); err == nil {
			t.Errorf("New(Prefix %q, TenantPrefix %q) succeeded", c.Prefix, c.TenantPrefix)
		}
	}
}

// Guards the other tests leave unpinned: an update answer carries no
// secret, a 429 says when to retry, the tenant cap is 409, and a token
// caller is refused on the tenant routes by default.
func TestRouteAnswersHoldTheirLimits(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.MaxPerTenant = 1 })
	made := e.create(alice, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`)
	id, secret := made["id"].(string), made["secret"].(string)
	if got := e.do(alice, http.MethodPatch, "/webhooks/"+id, `{"events":["order.created"]}`); got.code != 200 || strings.Contains(got.raw, secret) || strings.Contains(got.raw, `"secret"`) {
		t.Errorf("patch answer = %d %s, want no secret", got.code, got.raw)
	}
	e.do(alice, http.MethodPost, "/webhooks/"+id+"/test", "")
	if rec := e.raw(alice, http.MethodPost, "/webhooks/"+id+"/test", "", nil); rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Errorf("a second test = %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	policy := access.NewRolePolicy()
	if err := policy.Grant("admin", "webhooks:manage_tenant"); err != nil {
		t.Fatal(err)
	}
	admin := caller{user: "carol", tenant: "t1", roles: []string{"admin"}, policy: policy}
	e.create(admin, "/tenant-webhooks", `{"url":"https://example.com/team","events":["order.paid"]}`)
	if got := e.do(admin, http.MethodPost, "/tenant-webhooks", `{"url":"https://example.com/team2","events":["order.paid"]}`); got.code != http.StatusConflict {
		t.Errorf("a tenant create past MaxPerTenant = %d, want 409", got.code)
	}
	token := admin
	token.scopes = []string{"*:*"}
	if got := e.do(token, http.MethodGet, "/tenant-webhooks", ""); got.code != http.StatusForbidden {
		t.Errorf("a token caller on the tenant routes = %d, want 403", got.code)
	}
}

// interleavingStore lets another writer change a webhook between a route's
// read and its write, once.
type interleavingStore struct {
	*webhook.MemoryStore
	armed atomic.Bool
	write func(webhook.Subscriber)
}

func (s *interleavingStore) GetSubscriber(ctx context.Context, id string) (*webhook.Subscriber, error) {
	sub, err := s.MemoryStore.GetSubscriber(ctx, id)
	if sub != nil && s.armed.CompareAndSwap(true, false) {
		s.write(*sub)
	}
	return sub, err
}

// A PATCH that loses to a rotation landing between its read and its write
// reads again and keeps the rotated secret: it never writes back the
// secret it read.
func TestPatchKeepsAConcurrentRotation(t *testing.T) {
	store := &interleavingStore{MemoryStore: webhook.NewMemoryStore()}
	e := newEnv(t, nil)
	e.mgr = webhook.New(store, webhook.Options{Scoped: true, AuthorizeScoped: allowAll})
	api, err := New(Config{Manager: e.mgr, Events: catalog})
	if err != nil {
		t.Fatal(err)
	}
	r := router.New()
	api.RegisterRoutes(r)
	e.h = r
	id := e.create(alice, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`)["id"].(string)
	ctx := context.Background()
	store.write = func(cur webhook.Subscriber) {
		if _, err := e.mgr.RotateSecret(ctx, cur.ID, "rotated-meanwhile", 0); err != nil {
			t.Error(err)
		}
	}
	store.armed.Store(true)
	if got := e.do(alice, http.MethodPatch, "/webhooks/"+id, `{"events":["order.created"]}`); got.code != http.StatusOK {
		t.Fatalf("patch = %d %s", got.code, got.raw)
	}
	got, _ := store.MemoryStore.GetSubscriber(ctx, id)
	if got.Secret != "rotated-meanwhile" || len(got.Events) != 1 || got.Events[0] != "order.created" {
		t.Errorf("after the patch = secret %q events %v, want the rotation and the patch both kept", got.Secret, got.Events)
	}
}

// A PATCH that loses to an auto-pause landing between its read and its
// write reads again and keeps the webhook paused.
func TestPatchCannotResumeAnAutoPausedWebhook(t *testing.T) {
	store := &interleavingStore{MemoryStore: webhook.NewMemoryStore()}
	e := newEnv(t, nil)
	e.mgr = webhook.New(store, webhook.Options{Scoped: true, AuthorizeScoped: allowAll})
	api, err := New(Config{Manager: e.mgr, Events: catalog})
	if err != nil {
		t.Fatal(err)
	}
	r := router.New()
	api.RegisterRoutes(r)
	e.h = r
	id := e.create(alice, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`)["id"].(string)
	ctx := context.Background()
	store.write = func(cur webhook.Subscriber) {
		if _, err := store.MemoryStore.RecordOutcome(ctx, cur.ID, true, 1); err != nil {
			t.Error(err)
		}
	}
	store.armed.Store(true)
	if got := e.do(alice, http.MethodPatch, "/webhooks/"+id, `{"events":["order.created"]}`); got.code != http.StatusOK {
		t.Fatalf("patch = %d %s", got.code, got.raw)
	}
	got, _ := store.MemoryStore.GetSubscriber(ctx, id)
	if got.Active || got.Events[0] != "order.created" {
		t.Errorf("after the patch = active %v events %v, want still paused with the new events", got.Active, got.Events)
	}
}

// New refuses a Manager that cannot re-check users unless the app opts out,
// and a create records who made the webhook.
func TestReauthorizationIsRequiredAndCreatorRecorded(t *testing.T) {
	bare := webhook.New(webhook.NewMemoryStore(), webhook.Options{Scoped: true})
	if _, err := New(Config{Manager: bare, Events: catalog}); err == nil {
		t.Error("New over a Manager without AuthorizeScoped succeeded")
	}
	if _, err := New(Config{Manager: bare, Events: catalog, SkipReauthorization: true}); err != nil {
		t.Errorf("New with SkipReauthorization = %v", err)
	}
	e := newEnv(t, nil)
	policy := access.NewRolePolicy()
	if err := policy.Grant("admin", "webhooks:manage_tenant"); err != nil {
		t.Fatal(err)
	}
	admin := caller{user: "carol", tenant: "t1", roles: []string{"admin"}, policy: policy}
	own := e.create(alice, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`)["id"].(string)
	team := e.create(admin, "/tenant-webhooks", `{"url":"https://example.com/t","events":["order.paid"]}`)["id"].(string)
	ctx := context.Background()
	for id, want := range map[string]string{own: "alice", team: "carol"} {
		if got, _ := e.store.GetSubscriber(ctx, id); got == nil || got.CreatedBy != want {
			t.Errorf("webhook %s CreatedBy = %+v, want %s", id, got, want)
		}
	}
}

// SetPaused, which a page calls, rereads and reapplies when a rotation
// lands between its read and its write, and Create records the signed-in
// caller of its context as the creator.
func TestOperationsKeepConcurrentChangesAndTheCreator(t *testing.T) {
	store := &interleavingStore{MemoryStore: webhook.NewMemoryStore()}
	newEnv(t, nil) // installs the owner extractor Create reads the creator through
	mgr := webhook.New(store, webhook.Options{Scoped: true, AuthorizeScoped: allowAll})
	api, err := New(Config{Manager: mgr, Events: catalog})
	if err != nil {
		t.Fatal(err)
	}
	ctx := alice.ctx(context.Background())
	s := webhook.Scope{Owner: "alice", Tenant: "t1"}
	sub, _, err := api.Create(ctx, s, "https://example.com/h", []string{"order.paid"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if sub.CreatedBy != "alice" {
		t.Errorf("Create recorded CreatedBy %q, want alice", sub.CreatedBy)
	}
	store.write = func(cur webhook.Subscriber) {
		if _, err := mgr.RotateSecret(ctx, cur.ID, "rotated-meanwhile", 0); err != nil {
			t.Error(err)
		}
	}
	store.armed.Store(true)
	if _, err := api.SetPaused(ctx, s, sub.ID, true); err != nil {
		t.Fatalf("SetPaused over an interleaved rotation = %v", err)
	}
	got, _ := store.MemoryStore.GetSubscriber(ctx, sub.ID)
	if got.Secret != "rotated-meanwhile" || got.Active {
		t.Errorf("after SetPaused = secret %q active %v, want the rotation kept and the webhook paused", got.Secret, got.Active)
	}
}

// losingStore lets another write land between every read and the write
// that follows it, so a read-modify-write never wins.
type losingStore struct{ *webhook.MemoryStore }

func (s losingStore) GetSubscriber(ctx context.Context, id string) (*webhook.Subscriber, error) {
	sub, err := s.MemoryStore.GetSubscriber(ctx, id)
	if sub != nil {
		other := *sub
		other.Revision = 0
		_ = s.MemoryStore.AddSubscriber(ctx, other)
	}
	return sub, err
}

// A PATCH or rotate-secret that keeps losing to other writes answers 409
// with the busy reason, never 500.
func TestWriteThatKeepsLosingIsBusy(t *testing.T) {
	store := losingStore{MemoryStore: webhook.NewMemoryStore()}
	e := newEnv(t, nil)
	e.mgr = webhook.New(store, webhook.Options{Scoped: true, AuthorizeScoped: allowAll})
	api, err := New(Config{Manager: e.mgr, Events: catalog})
	if err != nil {
		t.Fatal(err)
	}
	r := router.New()
	api.RegisterRoutes(r)
	e.h = r
	id := e.create(alice, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`)["id"].(string)
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPatch, "/webhooks/" + id, `{"events":["order.created"]}`},
		{http.MethodPost, "/webhooks/" + id + "/rotate-secret", ""},
	} {
		got := e.do(alice, c.method, c.path, c.body)
		if got.code != http.StatusConflict || !strings.Contains(got.raw, "changed while saving") {
			t.Errorf("%s %s that keeps losing = %d %s, want 409 busy", c.method, c.path, got.code, got.raw)
		}
	}
}

// A forgeable POST carrying an opaque Origin: null (sandboxed iframe / data:
// URL with no Fetch Metadata) is refused with 403 before Config.Middleware
// (rate limiters) or any route runs, on owner and tenant routes alike.
func TestOpaqueOriginCrossSiteRefused(t *testing.T) {
	var limiterHits atomic.Int32
	limiter := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			limiterHits.Add(1)
			next.ServeHTTP(w, r)
		})
	}
	e := newEnv(t, func(c *Config) { c.Middleware = append(c.Middleware, limiter) })
	made := e.create(alice, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`)
	id, origSecret := made["id"].(string), made["secret"].(string)
	ctx := context.Background()
	dead := webhook.Delivery{ID: "dead1", SubscriberID: id, Event: "order.paid", Payload: []byte(`{}`), Status: webhook.StatusDead}
	if err := e.store.AddDelivery(ctx, dead); err != nil {
		t.Fatal(err)
	}
	policy := access.NewRolePolicy()
	if err := policy.Grant("admin", "webhooks:manage_tenant"); err != nil {
		t.Fatal(err)
	}
	admin := caller{user: "carol", tenant: "t1", roles: []string{"admin"}, policy: policy}
	teamID := e.create(admin, "/tenant-webhooks", `{"url":"https://example.com/t","events":["order.paid"]}`)["id"].(string)

	opaqueForm := map[string]string{"Origin": "null", "Content-Type": "application/x-www-form-urlencoded"}
	limiterHits.Store(0)
	for _, req := range []struct {
		who        caller
		path, body string
	}{
		{alice, "/webhooks", "url=https://evil.example/h&events=order.paid"},
		{alice, "/webhooks/" + id + "/test", ""},
		{alice, "/webhooks/" + id + "/deliveries/dead1/replay", ""},
		{alice, "/webhooks/" + id + "/rotate-secret", ""},
		{admin, "/tenant-webhooks/" + teamID + "/rotate-secret", ""},
	} {
		if rec := e.raw(req.who, http.MethodPost, req.path, req.body, opaqueForm); rec.Code != http.StatusForbidden {
			t.Errorf("Origin: null form POST %s = %d, want 403", req.path, rec.Code)
		}
	}
	if hits := limiterHits.Load(); hits != 0 {
		t.Errorf("Config.Middleware limiter counted %d refused cross-site POST(s), want 0", hits)
	}
	if sub, err := e.mgr.SubscriberIn(ctx, webhook.Scope{Owner: "alice", Tenant: "t1"}, id); err != nil || sub.Secret != origSecret {
		t.Errorf("Origin: null POST rotated alice's secret")
	}
	if ds, _ := e.store.ListDeliveries(ctx, id, 0); len(ds) != 1 || ds[0].Status != webhook.StatusDead {
		t.Errorf("Origin: null POST mutated deliveries: %+v", ds)
	}
	sameOrigin := map[string]string{"Origin": "http://example.com", "Content-Type": "application/json"}
	if rec := e.raw(alice, http.MethodPost, "/webhooks", `{"url":"https://example.com/ok","events":["order.paid"]}`, sameOrigin); rec.Code != http.StatusCreated {
		t.Errorf("same-origin JSON POST = %d, want 201", rec.Code)
	}
}
