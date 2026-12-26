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
)

func TestOtherCallersCannotReachAWebhook(t *testing.T) {
	e := newEnv(t, nil)
	id := e.create(alice, "/webhooks", hookPaidJSON)["id"].(string)
	e.seedDead("dead1", id, "alice")
	others := map[string]struct {
		c    caller
		base string
	}{
		"bob":             {caller{user: "bob", tenant: "t1"}, "/webhooks"},
		"alice elsewhere": {caller{user: "alice", tenant: "t2"}, "/webhooks"},
		"alice no tenant": {caller{user: "alice"}, "/webhooks"},
		"tenant admin":    {tenantAdmin(t), "/tenant-webhooks"},
	}
	for name, o := range others {
		checkOtherCallerBlocked(t, e, name, o.c, o.base, id)
	}
	ctx := context.Background()
	if sub, err := e.mgr.SubscriberIn(ctx, webhook.Scope{Owner: "alice", Tenant: "t1"}, id); err != nil || sub.URL != "https://example.com/h" {
		t.Fatalf("alice webhook changed = %+v, %v", sub, err)
	}
	if d, _ := e.store.GetDelivery(ctx, "dead1"); d == nil || d.Status != webhook.StatusDead {
		t.Errorf("other caller replayed delivery: %+v", d)
	}
	if got := e.do(alice, http.MethodPost, "/webhooks/"+id+"/deliveries/dead1/replay", ""); got.code != http.StatusAccepted {
		t.Errorf("alice replay = %d %s", got.code, got.raw)
	}
}

func checkOtherCallerBlocked(t *testing.T, e *env, name string, c caller, base, id string) {
	t.Helper()
	for _, req := range []struct{ method, path, body string }{
		{http.MethodGet, "/" + id, ""},
		{http.MethodPatch, "/" + id, `{"url":"https://evil.example/h"}`},
		{http.MethodPost, "/" + id + "/test", ""},
		{http.MethodGet, "/" + id + "/deliveries", ""},
		{http.MethodPost, "/" + id + "/deliveries/dead1/replay", ""},
		{http.MethodDelete, "/" + id, ""},
	} {
		if got := e.do(c, req.method, base+req.path, req.body); got.code != http.StatusNotFound {
			t.Errorf("%s: %s %s = %d, want 404", name, req.method, req.path, got.code)
		}
	}
	if got := e.do(c, http.MethodGet, base, ""); len(got.list()) != 0 {
		t.Errorf("%s lists alice webhook: %s", name, got.raw)
	}
}

func TestReplayChecksTheWebhookInThePath(t *testing.T) {
	e := newEnv(t, nil)
	a := e.create(alice, "/webhooks", `{"url":"https://example.com/a","events":["order.paid"]}`)["id"].(string)
	b := e.create(alice, "/webhooks", `{"url":"https://example.com/b","events":["order.paid"]}`)["id"].(string)
	e.seedDead("dead-a", a, "")
	if got := e.do(alice, http.MethodPost, "/webhooks/"+b+"/deliveries/dead-a/replay", ""); got.code != http.StatusNotFound {
		t.Errorf("wrong webhook replay = %d, want 404", got.code)
	}
	_ = e.store.AddDelivery(context.Background(), webhook.Delivery{
		ID: "pending-a", SubscriberID: a, Event: "order.paid", Payload: []byte(`{}`),
		Status: webhook.StatusPending, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	})
	if got := e.do(alice, http.MethodPost, "/webhooks/"+a+"/deliveries/pending-a/replay", ""); got.code != http.StatusConflict {
		t.Errorf("pending replay = %d, want 409", got.code)
	}
}

func TestBodyCannotChooseTheScope(t *testing.T) {
	e := newEnv(t, nil)
	for _, body := range []string{
		`{"url":"https://example.com/h","events":["order.paid"],"owner":"bob"}`,
		`{"url":"https://example.com/h","events":["order.paid"],"tenant":"t2"}`,
		`{"url":"https://example.com/h","events":["order.paid"],"id":"chosen"}`,
		`{"url":"https://example.com/h","events":["order.paid"],"secret":"mine"}`,
	} {
		if got := e.do(alice, http.MethodPost, "/webhooks", body); got.code != http.StatusBadRequest {
			t.Errorf("create with %s = %d, want 400", body, got.code)
		}
	}
	if all, _ := e.store.ListSubscribers(context.Background()); len(all) != 0 {
		t.Errorf("refused create stored %+v", all)
	}
}

func TestCallersAreAuthorized(t *testing.T) {
	e := newEnv(t, nil)
	if got := e.do(caller{tenant: "t1"}, http.MethodGet, "/webhooks", ""); got.code != http.StatusUnauthorized {
		t.Errorf("anonymous = %d, want 401", got.code)
	}
	if got := e.do(caller{user: "alice", tenant: "t1", scopes: []string{"*:*"}}, http.MethodGet, "/webhooks", ""); got.code != http.StatusForbidden {
		t.Errorf("default token = %d, want 403", got.code)
	}
	e = newEnv(t, func(c *Config) { c.Authorize = AllowTokenScopes("webhooks:read", "webhooks:write") })
	reader := caller{user: "alice", tenant: "t1", scopes: []string{"webhooks:read"}}
	if got := e.do(reader, http.MethodGet, "/webhooks", ""); got.code != http.StatusOK {
		t.Errorf("read token list = %d, want 200", got.code)
	}
	if got := e.do(reader, http.MethodPost, "/webhooks", hookPaidJSON); got.code != http.StatusForbidden {
		t.Errorf("read token create = %d, want 403", got.code)
	}
	e.create(caller{user: "alice", tenant: "t1", scopes: []string{"webhooks:*"}}, "/webhooks", hookPaidJSON)
	if got := e.do(alice, http.MethodGet, "/webhooks", ""); len(got.list()) != 1 {
		t.Errorf("session list = %d, want 1", len(got.list()))
	}
}

func TestTenantRoutes(t *testing.T) {
	e := newEnv(t, nil)
	admin := tenantAdmin(t)
	if got := e.do(alice, http.MethodGet, "/tenant-webhooks", ""); got.code != http.StatusForbidden {
		t.Errorf("without perm = %d, want 403", got.code)
	}
	noTenant := admin
	noTenant.tenant = ""
	if got := e.do(noTenant, http.MethodGet, "/tenant-webhooks", ""); got.code != http.StatusForbidden {
		t.Errorf("without tenant = %d, want 403", got.code)
	}
	e.create(alice, "/webhooks", `{"url":"https://example.com/own","events":["order.paid"]}`)
	made := e.create(admin, "/tenant-webhooks", `{"url":"https://example.com/team","events":["order.paid"]}`)
	if sub, err := e.mgr.SubscriberIn(context.Background(), webhook.Scope{Tenant: "t1"}, made["id"].(string)); err != nil || sub.Owner != "" {
		t.Fatalf("tenant webhook stored as %+v, %v", sub, err)
	}
	if got := e.do(admin, http.MethodGet, "/tenant-webhooks", ""); len(got.list()) != 1 || !strings.Contains(got.raw, "/team") {
		t.Errorf("tenant list = %s", got.raw)
	}
	if got := e.do(admin, http.MethodGet, "/webhooks", ""); len(got.list()) != 0 {
		t.Errorf("carol own list shows tenant webhook: %s", got.raw)
	}
	other := admin
	other.tenant = "t2"
	if got := e.do(other, http.MethodGet, "/tenant-webhooks/"+made["id"].(string), ""); got.code != http.StatusNotFound {
		t.Errorf("other tenant admin = %d, want 404", got.code)
	}
	off := newEnv(t, func(c *Config) { c.TenantRoutes = false })
	if rec := off.raw(admin, http.MethodGet, "/tenant-webhooks", "", nil); rec.Code == http.StatusOK {
		t.Error("tenant routes answered with TenantRoutes off")
	}
}

func TestCrossSiteFormPostsAreRefused(t *testing.T) {
	e := newEnv(t, nil)
	id := e.create(alice, "/webhooks", hookPaidJSON)["id"].(string)
	e.seedDead("dead1", id, "")
	forged := map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}
	for _, path := range []string{"/webhooks/" + id + "/test", "/webhooks/" + id + "/deliveries/dead1/replay", "/webhooks/" + id + "/rotate-secret"} {
		if rec := e.raw(alice, http.MethodPost, path, "", forged); rec.Code != http.StatusForbidden {
			t.Errorf("cross-site POST %s = %d, want 403", path, rec.Code)
		}
	}
	if rec := e.raw(alice, http.MethodPost, "/webhooks", "url=https://evil.example&events=order.paid", forged); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site create = %d, want 403", rec.Code)
	}
	if ds, _ := e.store.ListDeliveries(context.Background(), id, 0); len(ds) != 1 || ds[0].Status != webhook.StatusDead {
		t.Errorf("cross-site post mutated deliveries: %+v", ds)
	}
}

func TestBodyGuards(t *testing.T) {
	e := newEnv(t, nil)
	for _, ct := range []string{"text/plain", "application/x-www-form-urlencoded", ""} {
		if rec := e.raw(alice, http.MethodPost, "/webhooks", hookPaidJSON, map[string]string{"Content-Type": ct}); rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("create as %q = %d, want 415", ct, rec.Code)
		}
	}
	huge := `{"url":"https://example.com/h","events":["order.paid"],"x":"` + strings.Repeat("a", 64<<10) + `"}`
	if rec := e.raw(alice, http.MethodPost, "/webhooks", huge, map[string]string{"Content-Type": "application/json"}); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversize body = %d, want 413", rec.Code)
	}
	if all, _ := e.store.ListSubscribers(context.Background()); len(all) != 0 {
		t.Errorf("refused body stored %d webhooks", len(all))
	}
}

func TestBodyReadFailureNamesTheUnreadableBody(t *testing.T) {
	e := newEnv(t, nil)
	id := e.create(alice, "/webhooks", hookPaidJSON)["id"].(string)
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/webhooks"},
		{http.MethodPatch, "/webhooks/" + id},
		{http.MethodPost, "/webhooks/" + id + "/rotate-secret"},
	} {
		req := httptest.NewRequest(c.method, c.path, io.MultiReader(strings.NewReader(`{"url":`), iotest.ErrReader(errors.New("malformed chunked encoding"))))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, req.WithContext(alice.ctx(req.Context())))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"reason":"body_unreadable"`) {
			t.Errorf("%s %s = %d %s, want 400 body_unreadable", c.method, c.path, rec.Code, rec.Body)
		}
	}
	if all, _ := e.store.ListSubscribers(context.Background()); len(all) != 1 {
		t.Errorf("left %d webhooks, want 1", len(all))
	}
}

func TestUserURLsMustBeHTTPS(t *testing.T) {
	e := newEnv(t, nil)
	if got := e.do(alice, http.MethodPost, "/webhooks", `{"url":"http://example.com/h","events":["order.paid"]}`); got.code != http.StatusBadRequest {
		t.Errorf("create http = %d %s", got.code, got.raw)
	}
	id := e.create(alice, "/webhooks", hookPaidJSON)["id"].(string)
	if got := e.do(alice, http.MethodPatch, "/webhooks/"+id, `{"url":"http://example.com/h"}`); got.code != http.StatusBadRequest {
		t.Errorf("patch http = %d %s", got.code, got.raw)
	}
	newEnv(t, func(c *Config) { c.AllowHTTP = true }).create(alice, "/webhooks", `{"url":"http://example.com/h","events":["order.paid"]}`)
}

func TestEveryAnswerIsNoStore(t *testing.T) {
	e := newEnv(t, nil)
	id := e.create(alice, "/webhooks", hookPaidJSON)["id"].(string)
	for _, req := range []struct{ method, path, body string }{
		{http.MethodPost, "/webhooks", hookPaidJSON},
		{http.MethodGet, "/webhooks", ""},
		{http.MethodGet, "/webhooks/events", ""},
		{http.MethodGet, "/webhooks/" + id, ""},
		{http.MethodGet, "/webhooks/" + id + "/deliveries", ""},
		{http.MethodGet, "/webhooks/missing", ""},
	} {
		hdrs := map[string]string{}
		if req.body != "" {
			hdrs["Content-Type"] = "application/json"
		}
		if rec := e.raw(alice, req.method, req.path, req.body, hdrs); rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s Cache-Control = %q", req.method, req.path, rec.Header().Get("Cache-Control"))
		}
	}
	if rec := e.raw(caller{}, http.MethodGet, "/webhooks", "", nil); rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("401 answer is not no-store")
	}
}

func TestAddressRefusalHidesTheResolvedAddress(t *testing.T) {
	e := newEnv(t, nil)
	if lit := e.do(alice, http.MethodPost, "/webhooks", `{"url":"https://10.1.2.3/h","events":["order.paid"]}`); lit.code != http.StatusBadRequest || !strings.Contains(lit.raw, "the URL points to a private or internal address") {
		t.Errorf("literal internal address = %d %s", lit.code, lit.raw)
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
			t.Errorf("refusal names resolved IP %s: %s", ip, got.raw)
		}
	}
}

func TestDeliveriesHideARefusedAddress(t *testing.T) {
	e := newEnv(t, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer srv.Close()
	ctx := context.Background()
	if err := e.store.AddSubscriber(ctx, webhook.Subscriber{
		ID: "rebound", URL: srv.URL, Secret: "x", Events: []string{"order.paid"}, Active: true, Owner: alice.user, Tenant: alice.tenant,
	}); err != nil {
		t.Fatal(err)
	}
	if got := e.do(alice, http.MethodPost, "/webhooks/rebound/test", ""); got.code != http.StatusAccepted {
		t.Fatalf("test = %d %s", got.code, got.raw)
	}
	e.mgr.Start()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ds, _ := e.store.ListDeliveries(ctx, "rebound", 0); len(ds) == 1 && ds[0].LastError != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := e.mgr.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	got := e.do(alice, http.MethodGet, "/webhooks/rebound/deliveries", "")
	if got.code != http.StatusOK || !strings.Contains(got.raw, "the URL points to a private or internal address") {
		t.Fatalf("deliveries = %d %s", got.code, got.raw)
	}
	if ip := regexp.MustCompile(`\d{1,3}(\.\d{1,3}){3}|::1`).FindString(got.raw); ip != "" {
		t.Errorf("deliveries names address %s: %s", ip, got.raw)
	}
}

func TestNewRefusesPrefixesThatCollide(t *testing.T) {
	e := newEnv(t, nil)
	for _, c := range []Config{
		{Prefix: "/"}, {Prefix: "//"}, {TenantRoutes: true, TenantPrefix: "/"},
		{TenantRoutes: true, Prefix: "/webhooks", TenantPrefix: "/webhooks/tenant"},
		{TenantRoutes: true, Prefix: "/hooks/user", TenantPrefix: "/hooks"},
	} {
		c.Manager, c.Events = e.mgr, catalog
		if _, err := New(c); err == nil {
			t.Errorf("New(%q, %q) succeeded", c.Prefix, c.TenantPrefix)
		}
	}
}

func TestRouteAnswersHoldTheirLimits(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.MaxPerTenant = 1 })
	made := e.create(alice, "/webhooks", hookPaidJSON)
	id, secret := made["id"].(string), made["secret"].(string)
	if got := e.do(alice, http.MethodPatch, "/webhooks/"+id, `{"events":["order.created"]}`); got.code != 200 || strings.Contains(got.raw, secret) || strings.Contains(got.raw, `"secret"`) {
		t.Errorf("patch leaked secret: %d %s", got.code, got.raw)
	}
	e.do(alice, http.MethodPost, "/webhooks/"+id+"/test", "")
	if rec := e.raw(alice, http.MethodPost, "/webhooks/"+id+"/test", "", nil); rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Errorf("second test = %d Retry-After=%q", rec.Code, rec.Header().Get("Retry-After"))
	}
	admin := tenantAdmin(t)
	e.create(admin, "/tenant-webhooks", `{"url":"https://example.com/team","events":["order.paid"]}`)
	if got := e.do(admin, http.MethodPost, "/tenant-webhooks", `{"url":"https://example.com/team2","events":["order.paid"]}`); got.code != http.StatusConflict {
		t.Errorf("tenant cap = %d, want 409", got.code)
	}
	token := admin
	token.scopes = []string{"*:*"}
	if got := e.do(token, http.MethodGet, "/tenant-webhooks", ""); got.code != http.StatusForbidden {
		t.Errorf("token on tenant routes = %d, want 403", got.code)
	}
}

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

func TestPatchKeepsAConcurrentRotation(t *testing.T) {
	store := &interleavingStore{MemoryStore: webhook.NewMemoryStore()}
	e := newEnvStore(t, store, func(c *Config) { c.TenantRoutes = false })
	id := e.create(alice, "/webhooks", hookPaidJSON)["id"].(string)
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
	if got, _ := store.MemoryStore.GetSubscriber(ctx, id); got.Secret != "rotated-meanwhile" || len(got.Events) != 1 || got.Events[0] != "order.created" {
		t.Errorf("after patch = %q %v", got.Secret, got.Events)
	}
}

func TestPatchCannotResumeAnAutoPausedWebhook(t *testing.T) {
	store := &interleavingStore{MemoryStore: webhook.NewMemoryStore()}
	e := newEnvStore(t, store, func(c *Config) { c.TenantRoutes = false })
	id := e.create(alice, "/webhooks", hookPaidJSON)["id"].(string)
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
	if got, _ := store.MemoryStore.GetSubscriber(ctx, id); got.Active || got.Events[0] != "order.created" {
		t.Errorf("after patch = active %v events %v", got.Active, got.Events)
	}
}

func TestReauthorizationIsRequiredAndCreatorRecorded(t *testing.T) {
	bare := webhook.New(webhook.NewMemoryStore(), webhook.Options{Scoped: true})
	if _, err := New(Config{Manager: bare, Events: catalog}); err == nil {
		t.Error("New without AuthorizeScoped succeeded")
	}
	if _, err := New(Config{Manager: bare, Events: catalog, SkipReauthorization: true}); err != nil {
		t.Errorf("SkipReauthorization = %v", err)
	}
	e := newEnv(t, nil)
	own := e.create(alice, "/webhooks", hookPaidJSON)["id"].(string)
	team := e.create(tenantAdmin(t), "/tenant-webhooks", `{"url":"https://example.com/t","events":["order.paid"]}`)["id"].(string)
	for id, want := range map[string]string{own: "alice", team: "carol"} {
		if got, _ := e.store.GetSubscriber(context.Background(), id); got == nil || got.CreatedBy != want {
			t.Errorf("webhook %s CreatedBy = %+v, want %s", id, got, want)
		}
	}
}

func TestOperationsKeepConcurrentChangesAndTheCreator(t *testing.T) {
	store := &interleavingStore{MemoryStore: webhook.NewMemoryStore()}
	e := newEnvStore(t, store, func(c *Config) { c.TenantRoutes = false })
	api, err := New(Config{Manager: e.mgr, Events: catalog})
	if err != nil {
		t.Fatal(err)
	}
	ctx := alice.ctx(context.Background())
	s := webhook.Scope{Owner: "alice", Tenant: "t1"}
	sub, _, err := api.Create(ctx, s, "https://example.com/h", []string{"order.paid"}, false)
	if err != nil || sub.CreatedBy != "alice" {
		t.Fatalf("Create = %+v, %v", sub, err)
	}
	store.write = func(cur webhook.Subscriber) {
		if _, err := e.mgr.RotateSecret(ctx, cur.ID, "rotated-meanwhile", 0); err != nil {
			t.Error(err)
		}
	}
	store.armed.Store(true)
	if _, err := api.SetPaused(ctx, s, sub.ID, true); err != nil {
		t.Fatalf("SetPaused = %v", err)
	}
	if got, _ := store.MemoryStore.GetSubscriber(ctx, sub.ID); got.Secret != "rotated-meanwhile" || got.Active {
		t.Errorf("after SetPaused = secret %q active %v", got.Secret, got.Active)
	}
}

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

func TestWriteThatKeepsLosingIsBusy(t *testing.T) {
	e := newEnvStore(t, losingStore{MemoryStore: webhook.NewMemoryStore()}, func(c *Config) { c.TenantRoutes = false })
	id := e.create(alice, "/webhooks", hookPaidJSON)["id"].(string)
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPatch, "/webhooks/" + id, `{"events":["order.created"]}`},
		{http.MethodPost, "/webhooks/" + id + "/rotate-secret", ""},
	} {
		if got := e.do(alice, c.method, c.path, c.body); got.code != http.StatusConflict || !strings.Contains(got.raw, "changed while saving") {
			t.Errorf("%s %s = %d %s, want 409 busy", c.method, c.path, got.code, got.raw)
		}
	}
}

func TestOpaqueOriginCrossSiteRefused(t *testing.T) {
	var limiterHits atomic.Int32
	limiter := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { limiterHits.Add(1); next.ServeHTTP(w, r) })
	}
	e := newEnv(t, func(c *Config) { c.Middleware = append(c.Middleware, limiter) })
	made := e.create(alice, "/webhooks", hookPaidJSON)
	id, origSecret := made["id"].(string), made["secret"].(string)
	e.seedDead("dead1", id, "")
	admin := tenantAdmin(t)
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
			t.Errorf("Origin: null POST %s = %d, want 403", req.path, rec.Code)
		}
	}
	if hits := limiterHits.Load(); hits != 0 {
		t.Errorf("limiter counted %d refused cross-site POSTs", hits)
	}
	ctx := context.Background()
	if sub, err := e.mgr.SubscriberIn(ctx, webhook.Scope{Owner: "alice", Tenant: "t1"}, id); err != nil || sub.Secret != origSecret {
		t.Error("Origin: null POST rotated secret")
	}
	if ds, _ := e.store.ListDeliveries(ctx, id, 0); len(ds) != 1 || ds[0].Status != webhook.StatusDead {
		t.Errorf("Origin: null POST mutated deliveries: %+v", ds)
	}
	if rec := e.raw(alice, http.MethodPost, "/webhooks", `{"url":"https://example.com/ok","events":["order.paid"]}`, map[string]string{"Origin": "http://example.com", "Content-Type": "application/json"}); rec.Code != http.StatusCreated {
		t.Errorf("same-origin JSON POST = %d, want 201", rec.Code)
	}
}
