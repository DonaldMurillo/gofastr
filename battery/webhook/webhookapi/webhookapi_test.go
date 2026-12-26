package webhookapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/webhook"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

var catalog = []Event{
	{Name: "order.created", Description: "An order was placed."},
	{Name: "order.paid"},
}

// env is the routes over a scoped MemoryStore Manager.
type env struct {
	t     *testing.T
	store *webhook.MemoryStore
	mgr   *webhook.Manager
	h     http.Handler
}

func newEnv(t *testing.T, mutate func(*Config)) *env {
	t.Helper()
	owner.SetExtractor(func(ctx context.Context) (any, bool) { return handler.GetUser(ctx) })
	t.Cleanup(func() { owner.SetExtractor(nil) })
	store := webhook.NewMemoryStore()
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
	return &env{t: t, store: store, mgr: mgr, h: r}
}

// caller is who a request comes from.
type caller struct {
	user, tenant string
	roles        []string
	policy       *access.RolePolicy
	scopes       []string // non-nil: an API token holding these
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
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	req = req.WithContext(c.ctx(req.Context()))
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	out := reply{code: rec.Code, raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.body)
	return out
}

func (r reply) data() map[string]any {
	d, _ := r.body["data"].(map[string]any)
	return d
}

func (r reply) list() []any {
	d, _ := r.body["data"].([]any)
	return d
}

func (e *env) create(c caller, base, body string) map[string]any {
	e.t.Helper()
	got := e.do(c, http.MethodPost, base, body)
	if got.code != http.StatusCreated {
		e.t.Fatalf("create = %d %s", got.code, got.raw)
	}
	return got.data()
}

var alice = caller{user: "alice", tenant: "t1"}

func allowAll(context.Context, webhook.Subscriber, string) bool { return true }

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
	stored, err := e.mgr.SubscriberIn(context.Background(), webhook.Scope{Owner: "alice", Tenant: "t1"}, id)
	if err != nil || stored.Secret != secret {
		t.Fatalf("stored subscriber = %+v, %v", stored, err)
	}
	list := e.do(alice, http.MethodGet, "/webhooks", "")
	if len(list.list()) != 1 || strings.Contains(list.raw, secret) {
		t.Fatalf("list = %s", list.raw)
	}
	got := e.do(alice, http.MethodGet, "/webhooks/"+id, "")
	if got.code != 200 || strings.Contains(got.raw, secret) || got.data()["url"] != "https://example.com/hook" {
		t.Fatalf("get = %d %s", got.code, got.raw)
	}
	upd := e.do(alice, http.MethodPatch, "/webhooks/"+id, `{"events":["order.paid"],"paused":true}`)
	if upd.code != 200 || upd.data()["paused"] != true || len(upd.data()["events"].([]any)) != 1 {
		t.Fatalf("patch = %d %s", upd.code, upd.raw)
	}
	if got := e.do(alice, http.MethodPost, "/webhooks/"+id+"/test", ""); got.code != http.StatusConflict {
		t.Fatalf("test while paused = %d, want 409", got.code)
	}
	e.do(alice, http.MethodPatch, "/webhooks/"+id, `{"paused":false}`)
	if got := e.do(alice, http.MethodPost, "/webhooks/"+id+"/test", ""); got.code != http.StatusAccepted {
		t.Fatalf("test = %d %s", got.code, got.raw)
	}
	again := e.do(alice, http.MethodPost, "/webhooks/"+id+"/test", "")
	if again.code != http.StatusTooManyRequests || again.raw == "" {
		t.Fatalf("second test = %d, want 429", again.code)
	}
	ds := e.do(alice, http.MethodGet, "/webhooks/"+id+"/deliveries?limit=5", "")
	if ds.code != 200 || len(ds.list()) != 1 {
		t.Fatalf("deliveries = %d %s", ds.code, ds.raw)
	}
	if after, _ := e.mgr.SubscriberIn(context.Background(), webhook.Scope{Owner: "alice", Tenant: "t1"}, id); after.Secret != secret {
		t.Error("an update replaced the secret")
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
		got := e.do(alice, http.MethodPost, "/webhooks", `{"url":"https://example.com/h","events":`+events+`}`)
		if got.code != http.StatusBadRequest {
			t.Errorf("create with events %s = %d, want 400", events, got.code)
		}
	}
	made := e.create(alice, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`)
	if got := e.do(alice, http.MethodPatch, "/webhooks/"+made["id"].(string), `{"events":["**"]}`); got.code != http.StatusBadRequest {
		t.Errorf("patch to ** = %d, want 400", got.code)
	}
	for _, bad := range [][]Event{nil, {{Name: "order.*"}}, {{Name: ""}}, {{Name: webhook.TestEvent}}} {
		if _, err := New(Config{Manager: e.mgr, Events: bad}); err == nil {
			t.Errorf("New with catalog %v succeeded", bad)
		}
	}
	unscoped := webhook.New(webhook.NewMemoryStore(), webhook.Options{})
	if _, err := New(Config{Manager: unscoped, Events: catalog}); err == nil {
		t.Error("New over an unscoped Manager succeeded")
	}
}

func TestLimitsAndBadURL(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.MaxPerOwner = 2 })
	for range 2 {
		e.create(alice, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`)
	}
	if got := e.do(alice, http.MethodPost, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`); got.code != http.StatusConflict {
		t.Errorf("third create = %d, want 409", got.code)
	}
	other := caller{user: "bob", tenant: "t1"}
	for _, url := range []string{"http://127.0.0.1/h", "https://169.254.169.254/latest", "https://user:pw@example.com/h", "ftp://example.com/h"} {
		got := e.do(other, http.MethodPost, "/webhooks", `{"url":"`+url+`","events":["order.paid"]}`)
		if got.code != http.StatusBadRequest {
			t.Errorf("create with %s = %d %s, want 400", url, got.code, got.raw)
		}
	}
	if got := e.do(alice, http.MethodPost, "/webhooks", `url=x`); got.code != http.StatusBadRequest {
		t.Errorf("a non-JSON body = %d", got.code)
	}
}

// Registered as a plugin, the API mounts its routes on the app's router.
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

// Rotating answers the new secret once, keeps the old one signing for the
// overlap, and refuses an overlap out of range; another user gets 404.
func TestRotateSecret(t *testing.T) {
	e := newEnv(t, nil)
	made := e.create(alice, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`)
	id, first := made["id"].(string), made["secret"].(string)
	got := e.do(alice, http.MethodPost, "/webhooks/"+id+"/rotate-secret", "")
	next, _ := got.data()["secret"].(string)
	if got.code != http.StatusOK || !strings.HasPrefix(next, "whsec_") || next == first || got.data()["oldSecretUntil"] == nil {
		t.Fatalf("rotate = %d %s", got.code, got.raw)
	}
	stored, _ := e.mgr.SubscriberIn(context.Background(), webhook.Scope{Owner: "alice", Tenant: "t1"}, id)
	if stored.Secret != next || stored.PreviousSecret != first {
		t.Errorf("stored after rotate: secret new=%v previous old=%v", stored.Secret == next, stored.PreviousSecret == first)
	}
	if list := e.do(alice, http.MethodGet, "/webhooks", ""); strings.Contains(list.raw, next) || strings.Contains(list.raw, first) {
		t.Errorf("the list shows a secret: %s", list.raw)
	}
	now := e.do(alice, http.MethodPost, "/webhooks/"+id+"/rotate-secret", `{"overlapSeconds":0}`)
	if now.code != http.StatusOK || now.data()["oldSecretUntil"] != nil {
		t.Errorf("rotate with no overlap = %d %s", now.code, now.raw)
	}
	for _, body := range []string{`{"overlapSeconds":-1}`, `{"overlapSeconds":604801}`, `{"overlap":5}`} {
		if got := e.do(alice, http.MethodPost, "/webhooks/"+id+"/rotate-secret", body); got.code != http.StatusBadRequest {
			t.Errorf("rotate with %s = %d, want 400", body, got.code)
		}
	}
	if got := e.do(caller{user: "bob", tenant: "t1"}, http.MethodPost, "/webhooks/"+id+"/rotate-secret", ""); got.code != http.StatusNotFound {
		t.Errorf("bob's rotate = %d, want 404", got.code)
	}
}

// The view shows the failure run, and resuming a paused webhook clears it.
func TestResumeClearsTheFailureRun(t *testing.T) {
	e := newEnv(t, nil)
	id := e.create(alice, "/webhooks", `{"url":"https://example.com/h","events":["order.paid"]}`)["id"].(string)
	ctx := context.Background()
	for range 3 {
		if _, err := e.store.RecordOutcome(ctx, id, true, 3); err != nil {
			t.Fatal(err)
		}
	}
	got := e.do(alice, http.MethodGet, "/webhooks/"+id, "")
	if got.data()["paused"] != true || got.data()["consecutiveFailures"] != float64(3) {
		t.Fatalf("auto-paused view = %s", got.raw)
	}
	resumed := e.do(alice, http.MethodPatch, "/webhooks/"+id, `{"paused":false}`)
	if resumed.data()["paused"] != false || resumed.data()["consecutiveFailures"] != float64(0) {
		t.Errorf("resumed view = %s", resumed.raw)
	}
}

// The Go operations a page calls apply the routes' rules: the scope is the
// session's, the catalog and the cap hold, a resume clears the failure
// run, a rotation's overlap is bounded, and only a dead delivery of the
// named webhook replays.
func TestOperationsApplyTheRouteRules(t *testing.T) {
	owner.SetExtractor(func(ctx context.Context) (any, bool) { return handler.GetUser(ctx) })
	t.Cleanup(func() { owner.SetExtractor(nil) })
	store := webhook.NewMemoryStore()
	mgr := webhook.New(store, webhook.Options{Scoped: true, AuthorizeScoped: allowAll})
	api, err := New(Config{Manager: mgr, Events: catalog, MaxPerOwner: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	req := func(c caller) *http.Request {
		return httptest.NewRequest(http.MethodPost, "/", nil).WithContext(c.ctx(ctx))
	}
	if _, err := api.OwnerScope(req(caller{}), ActionWrite); !errors.Is(err, ErrSignIn) {
		t.Errorf("anonymous OwnerScope = %v, want ErrSignIn", err)
	}
	if _, err := api.OwnerScope(req(caller{user: "alice", scopes: []string{"webhooks:write"}}), ActionWrite); !errors.Is(err, ErrForbidden) {
		t.Errorf("a token's OwnerScope = %v, want ErrForbidden", err)
	}
	s, err := api.OwnerScope(req(alice), ActionWrite)
	if err != nil || s != (webhook.Scope{Owner: "alice", Tenant: "t1"}) {
		t.Fatalf("alice's OwnerScope = %+v, %v", s, err)
	}
	if _, _, err := api.Create(ctx, s, "https://example.com/h", []string{"order.*"}, false); !errors.Is(err, ErrBadEvents) {
		t.Errorf("a pattern create = %v, want ErrBadEvents", err)
	}
	if _, _, err := api.Create(ctx, s, "https://localhost/h", []string{"order.paid"}, false); !errors.Is(err, webhook.ErrRefused) {
		t.Errorf("an internal URL create = %v, want webhook.ErrRefused", err)
	}
	if _, _, err := api.Create(ctx, s, "http://example.com/h", []string{"order.paid"}, false); !errors.Is(err, ErrNeedHTTPS) {
		t.Errorf("a plain http create = %v, want ErrNeedHTTPS", err)
	}
	sub, secret, err := api.Create(ctx, s, "https://example.com/h", []string{"order.paid"}, false)
	if err != nil || !strings.HasPrefix(secret, "whsec_") || sub.Secret != secret {
		t.Fatalf("create = %+v %q %v", sub, secret, err)
	}
	if _, _, err := api.Create(ctx, s, "https://example.com/h2", []string{"order.paid"}, false); !errors.Is(err, ErrLimit) {
		t.Errorf("a create past MaxPerOwner = %v, want ErrLimit", err)
	}
	if _, err := store.RecordOutcome(ctx, sub.ID, true, 1); err != nil {
		t.Fatal(err)
	}
	if resumed, err := api.SetPaused(ctx, s, sub.ID, false); err != nil || !resumed.Active || resumed.ConsecutiveFailures != 0 {
		t.Errorf("resume = %+v %v, want active with the run cleared", resumed, err)
	}
	bob := webhook.Scope{Owner: "bob", Tenant: "t1"}
	if _, err := api.SetPaused(ctx, bob, sub.ID, true); !errors.Is(err, webhook.ErrNotFound) {
		t.Errorf("bob's pause = %v, want ErrNotFound", err)
	}
	if _, _, err := api.RotateSecret(ctx, s, sub.ID, MaxOverlap+time.Second); !errors.Is(err, ErrBadOverlap) {
		t.Errorf("rotate past MaxOverlap = %v, want ErrBadOverlap", err)
	}
	if _, _, err := api.RotateSecret(ctx, bob, sub.ID, 0); !errors.Is(err, webhook.ErrNotFound) {
		t.Errorf("bob's rotate = %v, want ErrNotFound", err)
	}
	d, err := mgr.TestIn(ctx, s, sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.Replay(ctx, s, sub.ID, d.ID); !errors.Is(err, ErrNotDead) {
		t.Errorf("replay of a pending delivery = %v, want ErrNotDead", err)
	}
	if err := api.Replay(ctx, s, "another-webhook", d.ID); !errors.Is(err, webhook.ErrNotFound) {
		t.Errorf("replay under another webhook's id = %v, want ErrNotFound", err)
	}
}

func TestCreateConcurrentCapEnforced(t *testing.T) {
	stores := []struct {
		name  string
		store func(t *testing.T) webhook.Store
	}{
		{"memory", func(*testing.T) webhook.Store { return webhook.NewMemoryStore() }},
		{"sqlite", openConcurrentSQLiteWebhookStore},
	}
	for _, tc := range stores {
		t.Run(tc.name, func(t *testing.T) {
			assertConcurrentCap(t, tc.store(t))
		})
	}
}

func openConcurrentSQLiteWebhookStore(t *testing.T) webhook.Store {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "webhooks.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s, err := webhook.NewSQLStore(db, webhook.WithSQLAllowPlaintext(), webhook.WithSQLScoping())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func assertConcurrentCap(t *testing.T, store webhook.Store) {
	t.Helper()
	mgr := webhook.New(store, webhook.Options{Scoped: true, AuthorizeScoped: allowAll})
	api, err := New(Config{Manager: mgr, Events: catalog, MaxPerOwner: 2})
	if err != nil {
		t.Fatal(err)
	}
	sc := webhook.Scope{Owner: "alice", Tenant: "t1"}
	const workers = 16
	created, limited, other := fireConcurrentCreates(api, sc, workers)
	if created != 2 || limited != workers-2 || other != 0 {
		t.Fatalf("created=%d limited=%d other=%d; want 2, %d, 0", created, limited, other, workers-2)
	}
	subs, err := mgr.SubscribersIn(context.Background(), sc)
	if err != nil || len(subs) != 2 {
		t.Fatalf("stored subscribers = %d, err=%v; want 2", len(subs), err)
	}
	if _, _, err := api.Create(context.Background(), sc, "https://127.0.0.1/hook", []string{"order.paid"}, false); !errors.Is(err, webhook.ErrRefused) {
		t.Fatalf("internal URL at cap = %v, want webhook.ErrRefused", err)
	}
}

func fireConcurrentCreates(api *API, sc webhook.Scope, workers int) (int32, int32, int32) {
	start := make(chan struct{})
	var created, limited, other atomic.Int32
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _, err := api.Create(context.Background(), sc, "https://example.com/hook", []string{"order.paid"}, false)
			switch {
			case err == nil:
				created.Add(1)
			case errors.Is(err, ErrLimit):
				limited.Add(1)
			default:
				other.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	return created.Load(), limited.Load(), other.Load()
}
