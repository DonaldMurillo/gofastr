package webhookapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/webhook"
	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

const hookPaidJSON = `{"url":"https://example.com/h","events":["order.paid"]}`

var (
	catalog = []Event{{Name: "order.created", Description: "An order was placed."}, {Name: "order.paid"}}
	alice   = caller{user: "alice", tenant: "t1"}
)

func allowAll(context.Context, webhook.Subscriber, string) bool { return true }

type env struct {
	t     *testing.T
	store *webhook.MemoryStore
	mgr   *webhook.Manager
	h     http.Handler
}

func newEnv(t *testing.T, mutate func(*Config)) *env {
	t.Helper()
	return newEnvStore(t, webhook.NewMemoryStore(), mutate)
}

func newEnvStore(t *testing.T, store webhook.Store, mutate func(*Config)) *env {
	t.Helper()
	owner.SetExtractor(func(ctx context.Context) (any, bool) { return handler.GetUser(ctx) })
	t.Cleanup(func() { owner.SetExtractor(nil) })
	mgr := webhook.New(store, webhook.Options{Scoped: true, AuthorizeScoped: allowAll})
	cfg := Config{Manager: mgr, Events: catalog, TenantRoutes: true}
	if mutate != nil {
		mutate(&cfg)
	}
	api, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r := router.New()
	api.RegisterRoutes(r)
	mem, _ := store.(*webhook.MemoryStore)
	return &env{t: t, store: mem, mgr: mgr, h: r}
}

type caller struct {
	user, tenant string
	roles        []string
	policy       *access.RolePolicy
	scopes       []string
}

func tenantAdmin(t *testing.T) caller {
	t.Helper()
	policy := access.NewRolePolicy()
	if err := policy.Grant("admin", "webhooks:manage_tenant"); err != nil {
		t.Fatal(err)
	}
	return caller{user: "carol", tenant: "t1", roles: []string{"admin"}, policy: policy}
}

func (c caller) ctx(ctx context.Context) context.Context {
	if c.user != "" {
		ctx = handler.SetUser(ctx, c.user)
	}
	if c.tenant != "" {
		ctx = tenant.SetTenantID(ctx, c.tenant)
	}
	if c.policy != nil {
		ctx = access.WithRoles(access.WithPolicy(ctx, c.policy), c.roles)
	}
	if c.scopes != nil {
		ctx = access.WithHeldScopes(ctx, c.scopes)
	}
	return ctx
}

type reply struct {
	code int
	body map[string]any
	raw  string
}

func (e *env) do(c caller, method, path, body string) reply {
	e.t.Helper()
	var hdrs map[string]string
	if body != "" {
		hdrs = map[string]string{"Content-Type": "application/json"}
	}
	rec := e.raw(c, method, path, body, hdrs)
	out := reply{code: rec.Code, raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.body)
	return out
}

func (e *env) raw(c caller, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req = req.WithContext(c.ctx(req.Context()))
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (r reply) data() map[string]any { d, _ := r.body["data"].(map[string]any); return d }
func (r reply) list() []any          { d, _ := r.body["data"].([]any); return d }

func (e *env) create(c caller, base, body string) map[string]any {
	e.t.Helper()
	got := e.do(c, http.MethodPost, base, body)
	if got.code != http.StatusCreated {
		e.t.Fatalf("create = %d %s", got.code, got.raw)
	}
	return got.data()
}

func (e *env) seedDead(id, subID, own string) {
	e.t.Helper()
	d := webhook.Delivery{
		ID: id, SubscriberID: subID, Event: "order.paid", Payload: []byte(`{}`),
		Status: webhook.StatusDead, CreatedAt: time.Now(), UpdatedAt: time.Now(), Owner: own,
	}
	if err := e.store.AddDelivery(context.Background(), d); err != nil {
		e.t.Fatal(err)
	}
}

func TestAPIAsksItsManagerAboutTheDeployShape(t *testing.T) {
	m := webhook.New(webhook.NewMemoryStore(), webhook.Options{Scoped: true})
	api, err := New(Config{Manager: m, Events: catalog, SkipReauthorization: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := api.CheckDeployShape(deploy.Shape{Replicas: 2}); len(got) != 1 || !got[0].Refuse {
		t.Fatalf("2-replica memory deploy shape = %+v", got)
	}
}

func TestDefaultWebhookCaps(t *testing.T) {
	admin := tenantAdmin(t)
	for _, c := range []struct {
		who  caller
		path string
		most int
	}{{alice, "/webhooks", 10}, {admin, "/tenant-webhooks", 25}} {
		e := newEnv(t, nil)
		for range c.most {
			e.create(c.who, c.path, hookPaidJSON)
		}
		if got := e.do(c.who, http.MethodPost, c.path, hookPaidJSON); got.code != http.StatusConflict {
			t.Errorf("%s: create %d = %d, want 409", c.path, c.most+1, got.code)
		}
	}
}

func TestSelfServiceLifecycle(t *testing.T) {
	e := newEnv(t, nil)
	if got := e.do(alice, http.MethodGet, "/webhooks/events", ""); got.code != 200 || len(got.list()) != 2 {
		t.Fatalf("events = %d %s", got.code, got.raw)
	}
	made := e.create(alice, "/webhooks", `{"url":"https://example.com/hook","events":["order.paid","order.created"]}`)
	id, _ := made["id"].(string)
	secret, _ := made["secret"].(string)
	if id == "" || !strings.HasPrefix(secret, "whsec_") {
		t.Fatalf("create answer = %v", made)
	}
	scope := webhook.Scope{Owner: "alice", Tenant: "t1"}
	if stored, err := e.mgr.SubscriberIn(context.Background(), scope, id); err != nil || stored.Secret != secret {
		t.Fatalf("stored subscriber = %+v, %v", stored, err)
	}
	if list := e.do(alice, http.MethodGet, "/webhooks", ""); len(list.list()) != 1 || strings.Contains(list.raw, secret) {
		t.Fatalf("list = %s", list.raw)
	}
	if got := e.do(alice, http.MethodGet, "/webhooks/"+id, ""); got.code != 200 || strings.Contains(got.raw, secret) || got.data()["url"] != "https://example.com/hook" {
		t.Fatalf("get = %d %s", got.code, got.raw)
	}
	checkSelfServiceMutateAndDelete(t, e, scope, id, secret)
}

func checkSelfServiceMutateAndDelete(t *testing.T, e *env, scope webhook.Scope, id, secret string) {
	t.Helper()
	if upd := e.do(alice, http.MethodPatch, "/webhooks/"+id, `{"events":["order.paid"],"paused":true}`); upd.code != 200 || upd.data()["paused"] != true || len(upd.data()["events"].([]any)) != 1 {
		t.Fatalf("patch = %d %s", upd.code, upd.raw)
	}
	if got := e.do(alice, http.MethodPost, "/webhooks/"+id+"/test", ""); got.code != http.StatusConflict {
		t.Fatalf("test while paused = %d, want 409", got.code)
	}
	e.do(alice, http.MethodPatch, "/webhooks/"+id, `{"paused":false}`)
	if got := e.do(alice, http.MethodPost, "/webhooks/"+id+"/test", ""); got.code != http.StatusAccepted {
		t.Fatalf("test = %d %s", got.code, got.raw)
	}
	if again := e.do(alice, http.MethodPost, "/webhooks/"+id+"/test", ""); again.code != http.StatusTooManyRequests || again.raw == "" {
		t.Fatalf("second test = %d, want 429", again.code)
	}
	if ds := e.do(alice, http.MethodGet, "/webhooks/"+id+"/deliveries?limit=5", ""); ds.code != 200 || len(ds.list()) != 1 {
		t.Fatalf("deliveries = %d %s", ds.code, ds.raw)
	}
	if after, _ := e.mgr.SubscriberIn(context.Background(), scope, id); after.Secret != secret {
		t.Error("update replaced secret")
	}
	if got := e.do(alice, http.MethodDelete, "/webhooks/"+id, ""); got.code != http.StatusNoContent {
		t.Fatalf("delete = %d", got.code)
	}
	if got := e.do(alice, http.MethodGet, "/webhooks/"+id, ""); got.code != http.StatusNotFound {
		t.Fatalf("get after delete = %d", got.code)
	}
}

func TestCatalogIsEnforced(t *testing.T) {
	e := newEnv(t, nil)
	for _, events := range []string{`[]`, `["order.shipped"]`, `["*"]`, `["order.*"]`, `["order.paid","order.paid"]`, `["webhook.test"]`} {
		if got := e.do(alice, http.MethodPost, "/webhooks", `{"url":"https://example.com/h","events":`+events+`}`); got.code != http.StatusBadRequest {
			t.Errorf("create with events %s = %d, want 400", events, got.code)
		}
	}
	id := e.create(alice, "/webhooks", hookPaidJSON)["id"].(string)
	if got := e.do(alice, http.MethodPatch, "/webhooks/"+id, `{"events":["**"]}`); got.code != http.StatusBadRequest {
		t.Errorf("patch to ** = %d, want 400", got.code)
	}
	for _, bad := range [][]Event{nil, {{Name: "order.*"}}, {{Name: ""}}, {{Name: webhook.TestEvent}}} {
		if _, err := New(Config{Manager: e.mgr, Events: bad}); err == nil {
			t.Errorf("New with catalog %v succeeded", bad)
		}
	}
	if _, err := New(Config{Manager: webhook.New(webhook.NewMemoryStore(), webhook.Options{}), Events: catalog}); err == nil {
		t.Error("New over unscoped Manager succeeded")
	}
}

func TestLimitsAndBadURL(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.MaxPerOwner = 2 })
	for range 2 {
		e.create(alice, "/webhooks", hookPaidJSON)
	}
	if got := e.do(alice, http.MethodPost, "/webhooks", hookPaidJSON); got.code != http.StatusConflict {
		t.Errorf("third create = %d, want 409", got.code)
	}
	other := caller{user: "bob", tenant: "t1"}
	for _, url := range []string{"http://127.0.0.1/h", "https://169.254.169.254/latest", "https://user:pw@example.com/h", "ftp://example.com/h"} {
		if got := e.do(other, http.MethodPost, "/webhooks", `{"url":"`+url+`","events":["order.paid"]}`); got.code != http.StatusBadRequest {
			t.Errorf("create with %s = %d %s, want 400", url, got.code, got.raw)
		}
	}
	if got := e.do(alice, http.MethodPost, "/webhooks", `url=x`); got.code != http.StatusBadRequest {
		t.Errorf("non-JSON body = %d", got.code)
	}
}

func TestMountsAsAPlugin(t *testing.T) {
	e := newEnv(t, nil)
	api, err := New(Config{Manager: e.mgr, Events: catalog})
	if err != nil {
		t.Fatal(err)
	}
	app := framework.NewApp(framework.WithoutDefaultMiddleware())
	app.RegisterPlugin(api)
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	e.h = app.Router()
	if got := e.do(alice, http.MethodGet, "/webhooks/events", ""); got.code != http.StatusOK {
		t.Errorf("plugin-mounted events = %d %s", got.code, got.raw)
	}
}

func TestRotateSecret(t *testing.T) {
	e := newEnv(t, nil)
	made := e.create(alice, "/webhooks", hookPaidJSON)
	id, first := made["id"].(string), made["secret"].(string)
	got := e.do(alice, http.MethodPost, "/webhooks/"+id+"/rotate-secret", "")
	next, _ := got.data()["secret"].(string)
	if got.code != http.StatusOK || !strings.HasPrefix(next, "whsec_") || next == first || got.data()["oldSecretUntil"] == nil {
		t.Fatalf("rotate = %d %s", got.code, got.raw)
	}
	stored, _ := e.mgr.SubscriberIn(context.Background(), webhook.Scope{Owner: "alice", Tenant: "t1"}, id)
	if stored.Secret != next || stored.PreviousSecret != first {
		t.Errorf("stored after rotate mismatch")
	}
	if list := e.do(alice, http.MethodGet, "/webhooks", ""); strings.Contains(list.raw, next) || strings.Contains(list.raw, first) {
		t.Errorf("list shows secret: %s", list.raw)
	}
	if now := e.do(alice, http.MethodPost, "/webhooks/"+id+"/rotate-secret", `{"overlapSeconds":0}`); now.code != http.StatusOK || now.data()["oldSecretUntil"] != nil {
		t.Errorf("rotate with no overlap = %d %s", now.code, now.raw)
	}
	for _, body := range []string{`{"overlapSeconds":-1}`, `{"overlapSeconds":604801}`, `{"overlap":5}`} {
		if got := e.do(alice, http.MethodPost, "/webhooks/"+id+"/rotate-secret", body); got.code != http.StatusBadRequest {
			t.Errorf("rotate %s = %d, want 400", body, got.code)
		}
	}
	if got := e.do(caller{user: "bob", tenant: "t1"}, http.MethodPost, "/webhooks/"+id+"/rotate-secret", ""); got.code != http.StatusNotFound {
		t.Errorf("bob rotate = %d, want 404", got.code)
	}
}

func TestResumeClearsTheFailureRun(t *testing.T) {
	e := newEnv(t, nil)
	id := e.create(alice, "/webhooks", hookPaidJSON)["id"].(string)
	for range 3 {
		if _, err := e.store.RecordOutcome(context.Background(), id, true, 3); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.do(alice, http.MethodGet, "/webhooks/"+id, ""); got.data()["paused"] != true || got.data()["consecutiveFailures"] != float64(3) {
		t.Fatalf("auto-paused view = %s", got.raw)
	}
	if resumed := e.do(alice, http.MethodPatch, "/webhooks/"+id, `{"paused":false}`); resumed.data()["paused"] != false || resumed.data()["consecutiveFailures"] != float64(0) {
		t.Errorf("resumed view = %s", resumed.raw)
	}
}

func TestOperationsApplyTheRouteRules(t *testing.T) {
	e := newEnv(t, nil)
	api, err := New(Config{Manager: e.mgr, Events: catalog, MaxPerOwner: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	req := func(c caller) *http.Request {
		return httptest.NewRequest(http.MethodPost, "/", nil).WithContext(c.ctx(ctx))
	}
	if _, err := api.OwnerScope(req(caller{}), ActionWrite); !errors.Is(err, ErrSignIn) {
		t.Errorf("anonymous OwnerScope = %v", err)
	}
	if _, err := api.OwnerScope(req(caller{user: "alice", scopes: []string{"webhooks:write"}}), ActionWrite); !errors.Is(err, ErrForbidden) {
		t.Errorf("token OwnerScope = %v", err)
	}
	s, err := api.OwnerScope(req(alice), ActionWrite)
	if err != nil || s != (webhook.Scope{Owner: "alice", Tenant: "t1"}) {
		t.Fatalf("alice OwnerScope = %+v, %v", s, err)
	}
	checkOperationsCreateAndMutate(t, e, api, s)
}

func checkOperationsCreateAndMutate(t *testing.T, e *env, api *API, s webhook.Scope) {
	t.Helper()
	ctx := context.Background()
	for _, tc := range []struct {
		url    string
		events []string
		want   error
	}{
		{"https://example.com/h", []string{"order.*"}, ErrBadEvents},
		{"https://localhost/h", []string{"order.paid"}, webhook.ErrRefused},
		{"http://example.com/h", []string{"order.paid"}, ErrNeedHTTPS},
	} {
		if _, _, err := api.Create(ctx, s, tc.url, tc.events, false); !errors.Is(err, tc.want) {
			t.Errorf("Create(%s, %v) = %v, want %v", tc.url, tc.events, err, tc.want)
		}
	}
	sub, secret, err := api.Create(ctx, s, "https://example.com/h", []string{"order.paid"}, false)
	if err != nil || !strings.HasPrefix(secret, "whsec_") || sub.Secret != secret {
		t.Fatalf("create = %+v %q %v", sub, secret, err)
	}
	if _, _, err := api.Create(ctx, s, "https://example.com/h2", []string{"order.paid"}, false); !errors.Is(err, ErrLimit) {
		t.Errorf("create past MaxPerOwner = %v", err)
	}
	if _, err := e.store.RecordOutcome(ctx, sub.ID, true, 1); err != nil {
		t.Fatal(err)
	}
	if resumed, err := api.SetPaused(ctx, s, sub.ID, false); err != nil || !resumed.Active || resumed.ConsecutiveFailures != 0 {
		t.Errorf("resume = %+v %v", resumed, err)
	}
	bob := webhook.Scope{Owner: "bob", Tenant: "t1"}
	if _, err := api.SetPaused(ctx, bob, sub.ID, true); !errors.Is(err, webhook.ErrNotFound) {
		t.Errorf("bob pause = %v", err)
	}
	if _, _, err := api.RotateSecret(ctx, s, sub.ID, MaxOverlap+time.Second); !errors.Is(err, ErrBadOverlap) {
		t.Errorf("rotate past MaxOverlap = %v", err)
	}
	if _, _, err := api.RotateSecret(ctx, bob, sub.ID, 0); !errors.Is(err, webhook.ErrNotFound) {
		t.Errorf("bob rotate = %v", err)
	}
	d, err := e.mgr.TestIn(ctx, s, sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.Replay(ctx, s, sub.ID, d.ID); !errors.Is(err, ErrNotDead) {
		t.Errorf("replay pending = %v", err)
	}
	if err := api.Replay(ctx, s, "another-webhook", d.ID); !errors.Is(err, webhook.ErrNotFound) {
		t.Errorf("replay wrong webhook = %v", err)
	}
}
