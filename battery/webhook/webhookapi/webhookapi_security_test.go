package webhookapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/webhook"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

// Another user, the same user in another tenant, and the tenant routes all
// answer 404 for alice's webhook and its deliveries, and change nothing.
func TestOtherCallersCannotReachAWebhook(t *testing.T) {
	e := newEnv(t, nil)
	made := e.create(alice, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`)
	id := made["id"].(string)
	ctx := context.Background()
	scope := webhook.Scope{Owner: "alice", Tenant: "t1"}
	dead := webhook.Delivery{ID: "dead1", SubscriberID: id, Event: "order.paid", Payload: []byte(`{}`),
		Status: webhook.StatusDead, CreatedAt: time.Now(), UpdatedAt: time.Now(), Owner: "alice"}
	if err := e.store.AddDelivery(ctx, dead); err != nil {
		t.Fatal(err)
	}
	policy := access.NewRolePolicy()
	if err := policy.Grant("admin", "webhooks:manage_tenant"); err != nil {
		t.Fatal(err)
	}
	others := map[string]struct {
		c    caller
		base string
	}{
		"bob":             {caller{user: "bob", tenant: "t1"}, "/webhooks"},
		"alice elsewhere": {caller{user: "alice", tenant: "t2"}, "/webhooks"},
		"alice no tenant": {caller{user: "alice"}, "/webhooks"},
		"tenant admin":    {caller{user: "carol", tenant: "t1", roles: []string{"admin"}, policy: policy}, "/tenant-webhooks"},
	}
	for name, o := range others {
		for _, req := range []struct{ method, path, body string }{
			{http.MethodGet, "/" + id, ""},
			{http.MethodPatch, "/" + id, `{"url":"https://evil.example/h"}`},
			{http.MethodPost, "/" + id + "/test", ""},
			{http.MethodGet, "/" + id + "/deliveries", ""},
			{http.MethodPost, "/" + id + "/deliveries/dead1/replay", ""},
			{http.MethodDelete, "/" + id, ""},
		} {
			if got := e.do(o.c, req.method, o.base+req.path, req.body); got.code != http.StatusNotFound {
				t.Errorf("%s: %s %s = %d, want 404", name, req.method, req.path, got.code)
			}
		}
		if got := e.do(o.c, http.MethodGet, o.base, ""); len(got.list()) != 0 {
			t.Errorf("%s lists alice's webhook: %s", name, got.raw)
		}
	}
	sub, err := e.mgr.SubscriberIn(ctx, scope, id)
	if err != nil || sub.URL != "https://example.com/h" {
		t.Fatalf("alice's webhook after the attempts = %+v, %v", sub, err)
	}
	if d, _ := e.store.GetDelivery(ctx, "dead1"); d == nil || d.Status != webhook.StatusDead {
		t.Errorf("another caller replayed alice's delivery: %+v", d)
	}
	if got := e.do(alice, http.MethodPost, "/webhooks/"+id+"/deliveries/dead1/replay", ""); got.code != http.StatusAccepted {
		t.Errorf("alice's own replay = %d %s", got.code, got.raw)
	}
}

// A delivery id is reached only under its own webhook's path.
func TestReplayChecksTheWebhookInThePath(t *testing.T) {
	e := newEnv(t, nil)
	a := e.create(alice, "/webhooks", `{"url":"https://example.com/a","events":["order.paid"]}`)["id"].(string)
	b := e.create(alice, "/webhooks", `{"url":"https://example.com/b","events":["order.paid"]}`)["id"].(string)
	d := webhook.Delivery{ID: "dead-a", SubscriberID: a, Event: "order.paid", Payload: []byte(`{}`),
		Status: webhook.StatusDead, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := e.store.AddDelivery(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if got := e.do(alice, http.MethodPost, "/webhooks/"+b+"/deliveries/dead-a/replay", ""); got.code != http.StatusNotFound {
		t.Errorf("replay under the wrong webhook = %d, want 404", got.code)
	}
	pending := d
	pending.ID, pending.Status = "pending-a", webhook.StatusPending
	_ = e.store.AddDelivery(context.Background(), pending)
	if got := e.do(alice, http.MethodPost, "/webhooks/"+a+"/deliveries/pending-a/replay", ""); got.code != http.StatusConflict {
		t.Errorf("replay of a pending delivery = %d, want 409", got.code)
	}
}

// The scope comes from the session alone: a body naming an owner or tenant
// is refused, and nothing is stored.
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
	all, _ := e.store.ListSubscribers(context.Background())
	if len(all) != 0 {
		t.Errorf("a refused create stored %+v", all)
	}
}

// An anonymous caller is 401; an API-token or embed caller is 403 unless
// the app opts in, and then only with the scope the action needs.
func TestCallersAreAuthorized(t *testing.T) {
	e := newEnv(t, nil)
	if got := e.do(caller{tenant: "t1"}, http.MethodGet, "/webhooks", ""); got.code != http.StatusUnauthorized {
		t.Errorf("anonymous list = %d, want 401", got.code)
	}
	token := caller{user: "alice", tenant: "t1", scopes: []string{"*:*"}}
	if got := e.do(token, http.MethodGet, "/webhooks", ""); got.code != http.StatusForbidden {
		t.Errorf("token list by default = %d, want 403", got.code)
	}

	e = newEnv(t, func(c *Config) { c.Authorize = AllowTokenScopes("webhooks:read", "webhooks:write") })
	reader := caller{user: "alice", tenant: "t1", scopes: []string{"webhooks:read"}}
	if got := e.do(reader, http.MethodGet, "/webhooks", ""); got.code != http.StatusOK {
		t.Errorf("read-scoped list = %d, want 200", got.code)
	}
	if got := e.do(reader, http.MethodPost, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`); got.code != http.StatusForbidden {
		t.Errorf("read-scoped create = %d, want 403", got.code)
	}
	writer := caller{user: "alice", tenant: "t1", scopes: []string{"webhooks:*"}}
	e.create(writer, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`)
	if got := e.do(alice, http.MethodGet, "/webhooks", ""); len(got.list()) != 1 {
		t.Errorf("a session sees %d webhooks, want the token's 1", len(got.list()))
	}
}

// The tenant routes need a tenant and TenantPermission, manage only
// tenant-wide webhooks, and never list a user's own ones.
func TestTenantRoutes(t *testing.T) {
	e := newEnv(t, nil)
	policy := access.NewRolePolicy()
	if err := policy.Grant("admin", "webhooks:manage_tenant"); err != nil {
		t.Fatal(err)
	}
	admin := caller{user: "carol", tenant: "t1", roles: []string{"admin"}, policy: policy}
	if got := e.do(alice, http.MethodGet, "/tenant-webhooks", ""); got.code != http.StatusForbidden {
		t.Errorf("tenant list without the permission = %d, want 403", got.code)
	}
	noTenant := admin
	noTenant.tenant = ""
	if got := e.do(noTenant, http.MethodGet, "/tenant-webhooks", ""); got.code != http.StatusForbidden {
		t.Errorf("tenant list with no tenant = %d, want 403", got.code)
	}
	e.create(alice, "/webhooks", `{"url":"https://example.com/own","events":["order.paid"]}`)
	made := e.create(admin, "/tenant-webhooks", `{"url":"https://example.com/team","events":["order.paid"]}`)
	sub, err := e.mgr.SubscriberIn(context.Background(), webhook.Scope{Tenant: "t1"}, made["id"].(string))
	if err != nil || sub.Owner != "" {
		t.Fatalf("tenant webhook stored as %+v, %v", sub, err)
	}
	if got := e.do(admin, http.MethodGet, "/tenant-webhooks", ""); len(got.list()) != 1 || !strings.Contains(got.raw, "/team") {
		t.Errorf("tenant list = %s", got.raw)
	}
	if got := e.do(admin, http.MethodGet, "/webhooks", ""); len(got.list()) != 0 {
		t.Errorf("carol's own list shows the tenant webhook: %s", got.raw)
	}
	other := admin
	other.tenant = "t2"
	if got := e.do(other, http.MethodGet, "/tenant-webhooks/"+made["id"].(string), ""); got.code != http.StatusNotFound {
		t.Errorf("another tenant's admin = %d, want 404", got.code)
	}

	off := newEnv(t, func(c *Config) { c.TenantRoutes = false })
	req := httptest.NewRequest(http.MethodGet, "/tenant-webhooks", nil)
	req = req.WithContext(admin.ctx(req.Context()))
	rec := httptest.NewRecorder()
	off.h.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Error("tenant routes answered with TenantRoutes off")
	}
}
