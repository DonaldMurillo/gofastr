package auth_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/pluginhost"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestPluginHostAllowRespectsAuthTokenScopes(t *testing.T) {
	ctx := auth.WithTokenScopes(context.Background(), []string{"document:write"})
	granted := []string{"document:write", "upload:images"}
	if !pluginhost.Allow(ctx, granted, "document:write") {
		t.Error("pluginhost.Allow denied document:write despite both plugin grant and auth token scope")
	}
	if pluginhost.Allow(ctx, granted, "upload:images") {
		t.Error("pluginhost.Allow allowed upload:images despite auth token lacking that scope")
	}
}

func TestDevMode_MintsRandomJWTSecretWhenEmpty(t *testing.T) {
	cfg := auth.New(auth.AuthConfig{DevMode: true}).Config()
	if len(cfg.JWTSecret) < 32 {
		t.Fatalf("minted secret looks too short: len=%d", len(cfg.JWTSecret))
	}
	if other := auth.New(auth.AuthConfig{DevMode: true}).Config().JWTSecret; other == cfg.JWTSecret {
		t.Fatal("two dev-mode managers minted the SAME secret")
	}
}

func TestDevMode_PreservesExplicitJWTSecret(t *testing.T) {
	if got := auth.New(auth.AuthConfig{DevMode: true, JWTSecret: "explicit-key"}).Config().JWTSecret; got != "explicit-key" {
		t.Fatalf("explicit secret overridden: %q", got)
	}
}

func TestProdMode_DoesNotAutoMintSecret(t *testing.T) {
	cfg := auth.New(auth.AuthConfig{}).Config()
	if cfg.JWTSecret != "" {
		t.Fatalf("prod-mode auto-minted JWTSecret: %q", cfg.JWTSecret)
	}
	if !strings.HasPrefix(cfg.SessionCookie, "__Host-") {
		t.Fatalf("prod-mode SessionCookie = %q, want __Host- prefix", cfg.SessionCookie)
	}
}

func TestCrossSiteArrivalHopsOnlyOnSessionPolicyRedirects(t *testing.T) {
	site := app.NewApp("t")
	site.RegisterScreen(app.NewScreen("/dash", &stubComp{tag: "dash"}).WithPolicy(auth.SessionPolicy()), nil)
	site.RegisterScreen(app.NewScreen("/en", &stubComp{tag: "en"}), nil)
	site.RegisterScreen(app.NewScreen("/", &stubComp{tag: "home"}).WithPolicy(
		app.PolicyFunc(func(context.Context) app.Decision { return decide.Redirect("/en") })), nil)
	host := framework.NewUIHostApp(uihost.New(site), framework.WithoutDefaultMiddleware())
	mgr := auth.New(auth.AuthConfig{JWTSecret: "test-secret", UserStore: minimumNonLinkerStore{}, DevMode: true})
	h := auth.SessionMiddleware(mgr, auth.WithSessionLogger(nil))(host.Router())

	arrive := func(path, fetchSite string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Sec-Fetch-Site", fetchSite)
		req.Header.Set("Sec-Fetch-Mode", "navigate")
		req.Header.Set("Sec-Fetch-Dest", "document")
		req.Header.Set("Accept", "text/html")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if w := arrive("/", "cross-site"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/en" || w.Header().Get("Refresh") != "" {
		t.Fatalf("plain redirect = %d Location %q Refresh %q, want 303 /en", w.Code, w.Header().Get("Location"), w.Header().Get("Refresh"))
	}
	if w := arrive("/dash?tab=2", "cross-site"); w.Code != http.StatusOK || w.Header().Get("Refresh") != "0;url=/dash?tab=2" {
		t.Fatalf("SessionPolicy redirect = %d Location %q Refresh %q, want hop", w.Code, w.Header().Get("Location"), w.Header().Get("Refresh"))
	}
	if w := arrive("/dash?tab=2", "same-origin"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login?next=%2Fdash%3Ftab%3D2" {
		t.Fatalf("signed-out reload = %d Location %q, want login redirect", w.Code, w.Header().Get("Location"))
	}
}

type gateSender struct{}

func (gateSender) Send(_ context.Context, _, _ string) error           { return nil }
func (gateSender) SendMagicLink(_ context.Context, _, _ string) error  { return nil }
func (gateSender) SendSignInCode(_ context.Context, _, _ string) error { return nil }

func TestLinkPluginsRefuseMemoryStore(t *testing.T) {
	plugins := map[string]func() auth.AuthPlugin{
		"password-reset": func() auth.AuthPlugin {
			return auth.NewPasswordResetPlugin(auth.PasswordResetConfig{EmailSender: gateSender{}})
		},
		"magic-link": func() auth.AuthPlugin {
			return auth.NewMagicLinkPlugin(auth.MagicLinkConfig{EmailSender: gateSender{}})
		},
		"email-code": func() auth.AuthPlugin {
			return auth.NewEmailCodePlugin(auth.EmailCodeConfig{EmailSender: gateSender{}})
		},
		"email-verification": func() auth.AuthPlugin {
			return auth.NewEmailVerificationPlugin(auth.EmailVerificationConfig{EmailSender: gateSender{}})
		},
	}
	for name, plugin := range plugins {
		t.Run(name, func(t *testing.T) {
			boot := func(cfg auth.AuthConfig) error {
				cfg.JWTSecret = "k"
				cfg.SessionStore = stubDurableSessions{}
				mgr := auth.New(cfg)
				mgr.Use(auth.NewCorePlugin())
				mgr.Use(plugin())
				return mgr.Init(nil)
			}
			if err := boot(auth.AuthConfig{}); err == nil || !strings.Contains(err.Error(), "AllowInMemoryStores") {
				t.Fatalf("production boot = %v, want refusal naming AllowInMemoryStores", err)
			}
			if err := boot(auth.AuthConfig{AllowInMemoryStores: true}); err != nil {
				t.Errorf("acknowledged single node refused: %v", err)
			}
			if err := boot(auth.AuthConfig{DevMode: true}); err != nil {
				t.Errorf("dev mode refused: %v", err)
			}
		})
	}
}

func TestMemSession_GetVsMarkersNoRace(t *testing.T) {
	store := auth.NewMemorySessionStore()
	ctx := context.Background()
	sess, err := store.Create(ctx, "user-1", time.Hour)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	tok := sess.Token
	const iterations = 400
	workers := []struct {
		name string
		step func() error
	}{
		{"Get", func() error {
			got, err := store.Get(ctx, tok)
			if err == nil {
				_, _ = got.TwoFactorVerified, got.PendingTwoFactor
			}
			return err
		}},
		{"MarkTwoFactorVerified", func() error { return store.MarkTwoFactorVerified(ctx, tok) }},
		{"MarkPendingTwoFactor", func() error { return store.MarkPendingTwoFactor(ctx, tok) }},
	}
	var wg sync.WaitGroup
	wg.Add(len(workers))
	for _, w := range workers {
		go func(name string, step func() error) {
			defer wg.Done()
			for range iterations {
				if err := step(); err != nil {
					t.Errorf("%s: %v", name, err)
					return
				}
			}
		}(w.name, w.step)
	}
	wg.Wait()
}

type minimumNonLinkerStore struct{}

func (minimumNonLinkerStore) UpdateRoles(context.Context, string, []string) error { return nil }
func (minimumNonLinkerStore) FindByEmail(context.Context, string) (auth.User, string, error) {
	return nil, "", auth.ErrUserNotFound
}
func (minimumNonLinkerStore) FindByID(context.Context, string) (auth.User, error) {
	return nil, auth.ErrUserNotFound
}
func (minimumNonLinkerStore) CreateUser(context.Context, string, string, []string) (auth.User, error) {
	return nil, auth.ErrEmailTaken
}

type linkerUserStore struct{ minimumNonLinkerStore }

func (linkerUserStore) FindByOAuth(context.Context, string, string) (auth.User, error) {
	return nil, auth.ErrUserNotFound
}
func (linkerUserStore) LinkOAuth(context.Context, string, string, string) error { return nil }

type stubDurableSessions struct{}

func (stubDurableSessions) Create(_ context.Context, userID string, _ time.Duration) (*auth.Session, error) {
	return &auth.Session{UserID: userID}, nil
}
func (stubDurableSessions) Get(_ context.Context, _ string) (*auth.Session, error) {
	return nil, auth.ErrSessionNotFound
}
func (stubDurableSessions) Delete(_ context.Context, _ string) error { return nil }
func (stubDurableSessions) Cleanup(_ context.Context) (int, error)   { return 0, nil }

type stubOAuthStates struct{}

func (stubOAuthStates) Consume(context.Context, string, time.Time) (bool, error) { return true, nil }
func (stubOAuthStates) Used(context.Context, string) (bool, error)               { return false, nil }

func prodOAuth2Manager(store auth.UserStore) *auth.AuthManager {
	mgr := auth.New(auth.AuthConfig{JWTSecret: "test-secret", SessionStore: stubDurableSessions{}, UserStore: store})
	mgr.Use(auth.NewOAuth2Plugin(auth.OAuth2Config{StateSecret: "test-state-secret-1", StateStore: stubOAuthStates{}}))
	return mgr
}

func TestOAuth2Plugin_Init_FailsClosedWithoutLinker(t *testing.T) {
	err := prodOAuth2Manager(minimumNonLinkerStore{}).Init(nil)
	if err == nil {
		t.Fatal("production Init must fail closed when UserStore is not an OAuthLinker")
	}
	for _, want := range []string{"OAuthLinker", "NewEntityUserStore", "AllowInMemoryStores"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error message must mention %q; got: %v", want, err)
		}
	}
}

func TestOAuth2Plugin_Init_AllowedInDevMode(t *testing.T) {
	mgr := auth.New(auth.AuthConfig{DevMode: true, UserStore: minimumNonLinkerStore{}})
	mgr.Use(auth.NewOAuth2Plugin(auth.OAuth2Config{StateSecret: "test-state-secret-1"}))
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("DevMode must allow a non-linker store; got %v", err)
	}
}

func TestOAuth2Plugin_Init_AllowedWithInMemoryAck(t *testing.T) {
	mgr := auth.New(auth.AuthConfig{JWTSecret: "test-secret", AllowInMemoryStores: true, UserStore: minimumNonLinkerStore{}})
	mgr.Use(auth.NewOAuth2Plugin(auth.OAuth2Config{StateSecret: "test-state-secret-1"}))
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("AllowInMemoryStores must allow a non-linker store; got %v", err)
	}
}

func TestOAuth2Plugin_Init_PassesWithLinker(t *testing.T) {
	if err := prodOAuth2Manager(&linkerUserStore{}).Init(nil); err != nil {
		t.Fatalf("Init with a linker store must succeed; got %v", err)
	}
}

func TestOAuth2Plugin_InitRequiresDurableReplayStore(t *testing.T) {
	mgr := auth.New(auth.AuthConfig{JWTSecret: "test-secret", SessionStore: stubDurableSessions{}, UserStore: &linkerUserStore{}})
	mgr.Use(auth.NewOAuth2Plugin(auth.OAuth2Config{StateSecret: "test-state-secret-1"}))
	if err := mgr.Init(nil); err == nil || !strings.Contains(err.Error(), "StateStore") {
		t.Fatalf("custom production store without replay storage: %v", err)
	}
}

func captureSlog(t *testing.T, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	fn()
	return buf.String()
}

func initWithCoreAndPlugins(cfg auth.AuthConfig, extra ...auth.AuthPlugin) error {
	mgr := auth.New(cfg)
	mgr.Use(auth.NewCorePlugin().WithTwoFactorURL("/login/2fa"))
	for _, p := range extra {
		mgr.Use(p)
	}
	return mgr.Init(nil)
}

func TestProdMemorySessionStoreFailsClosed(t *testing.T) {
	err := initWithCoreAndPlugins(auth.AuthConfig{JWTSecret: "k"})
	if err == nil {
		t.Fatal("production Init with in-memory session store must fail closed")
	}
	for _, want := range []string{"in-memory session store", "AllowInMemoryStores"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal must name %q; got: %v", want, err)
		}
	}
}

func TestNoMemoryStoreWarnWhenOptedIn(t *testing.T) {
	out := captureSlog(t, func() {
		if err := initWithCoreAndPlugins(auth.AuthConfig{JWTSecret: "k", AllowInMemoryStores: true}); err != nil {
			t.Fatalf("Init: %v", err)
		}
	})
	if strings.Contains(out, "in-memory session store") {
		t.Fatalf("explicit AllowInMemoryStores should silence warning; got: %q", out)
	}
}

func TestNoMemoryStoreWarnInDevMode(t *testing.T) {
	out := captureSlog(t, func() {
		if err := initWithCoreAndPlugins(auth.AuthConfig{DevMode: true}); err != nil {
			t.Fatalf("Init: %v", err)
		}
	})
	if strings.Contains(out, "in-memory session store") {
		t.Fatalf("DevMode should not warn; got: %q", out)
	}
}

func TestProdRefusesMemoryTwoFAStore(t *testing.T) {
	err := initWithCoreAndPlugins(auth.AuthConfig{JWTSecret: "k", SessionStore: stubDurableSessions{}}, auth.NewTwoFAPlugin(auth.TwoFAConfig{}))
	if err == nil {
		t.Fatal("production Init with in-memory 2FA state must fail closed")
	}
	for _, want := range []string{"in-memory 2FA store", `NewEntityTwoFAStore(db, "auth_twofa", auth.EntityTwoFAStoreConfig{EncryptionKey:`} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal missing %q; got: %v", want, err)
		}
	}
}

func TestProdMemoryTwoFAStoreOptIn(t *testing.T) {
	out := captureSlog(t, func() {
		if err := initWithCoreAndPlugins(auth.AuthConfig{JWTSecret: "k", AllowInMemoryStores: true}, auth.NewTwoFAPlugin(auth.TwoFAConfig{})); err != nil {
			t.Fatalf("Init: %v", err)
		}
	})
	if !strings.Contains(out, "in-memory 2FA store") {
		t.Fatalf("acknowledged in-memory 2FA should warn; got: %q", out)
	}
}

func TestDevModeAllowsMemoryTwoFAStore(t *testing.T) {
	out := captureSlog(t, func() {
		if err := initWithCoreAndPlugins(auth.AuthConfig{DevMode: true}, auth.NewTwoFAPlugin(auth.TwoFAConfig{})); err != nil {
			t.Fatalf("Init: %v", err)
		}
	})
	if strings.Contains(out, "in-memory 2FA store") {
		t.Fatalf("DevMode should not warn about in-memory 2FA; got: %q", out)
	}
}

type storeSwappingPlugin struct{}

func (storeSwappingPlugin) Name() string                  { return "store-swapper" }
func (storeSwappingPlugin) RegisterRoutes(*router.Router) {}
func (storeSwappingPlugin) Init(mgr *auth.AuthManager) error {
	mgr.SetSessionStore(auth.NewMemorySessionStore())
	return nil
}

func TestProdRefusesMemorySessionStoreInstalledByPlugin(t *testing.T) {
	mgr := auth.New(auth.AuthConfig{JWTSecret: "k"})
	mgr.SetSessionStore(stubDurableSessions{})
	mgr.Use(storeSwappingPlugin{})
	mgr.Use(auth.NewCorePlugin().WithTwoFactorURL("/login/2fa"))
	if err := mgr.Init(nil); err == nil || !strings.Contains(err.Error(), "in-memory session store") {
		t.Fatalf("production Init must refuse plugin-installed memory session store; got: %v", err)
	}
}

func relScopeDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "relscope.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func mustExecRel(t *testing.T, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.Exec(q); err != nil {
		t.Fatal(err)
	}
}

func relScopeDo(app *framework.App, method, path, body string, user any, bearer string) (int, string) {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if user != nil {
		req = req.WithContext(handler.SetUser(req.Context(), user))
	}
	rec := httptest.NewRecorder()
	app.Router().ServeHTTP(rec, req)
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

func readerRelApp(t *testing.T, users entity.EntityConfig) (*framework.App, context.Context) {
	t.Helper()
	db := relScopeDB(t)
	app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	app.Entity("users", users)
	app.Entity("notes", entity.EntityConfig{
		Fields:    []schema.Field{{Name: "owner_id", Type: schema.String}, {Name: "title", Type: schema.String}, {Name: "author_id", Type: schema.String}},
		Scope:     &entity.ScopeConfig{OwnerField: "owner_id"},
		Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")},
	}.WithTimestamps(false))
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	mustExecRel(t, db, `INSERT INTO users (id, email, password_hash, roles, password_set, created_at, updated_at) VALUES ('u-alice','alice@example.test','HASH','["admin"]',1,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`)
	bob := &auth.BasicUser{ID: "u-bob", Email: "bob@example.test", Roles: []string{"user"}}
	if code, body := relScopeDo(app, "POST", "/notes", `{"title":"n","authorId":"u-alice"}`, bob, ""); code != http.StatusCreated {
		t.Fatalf("POST /notes = %d %s", code, body)
	}
	return app, handler.SetUser(context.Background(), bob)
}

func userConfigWithReaderOptIn() entity.EntityConfig {
	cfg := auth.UserEntityConfig()
	x := *cfg.Exposure
	x.Reader = true
	cfg.Exposure = &x
	return cfg
}

func TestCRUDOffTargetRefusedOnRelations(t *testing.T) {
	cfg := auth.UserEntityConfig()
	if cfg.Exposure == nil || cfg.Exposure.CRUD == nil || *cfg.Exposure.CRUD {
		t.Fatalf("auth.UserEntityConfig is not CRUD:false: %+v", cfg.Exposure)
	}
	app, _ := readerRelApp(t, cfg)
	bob := &auth.BasicUser{ID: "u-bob", Email: "bob@example.test", Roles: []string{"user"}}
	for _, p := range []string{"/notes?include=author", "/notes?author.email_like=alice", "/notes?author.email_like=zzz"} {
		if code, body := relScopeDo(app, "GET", p, "", bob, ""); code != http.StatusForbidden || strings.Contains(body, "alice@example.test") {
			t.Errorf("SECURITY: GET %s = %d %s, want 403", p, code, body)
		}
	}
}

func TestCRUDOffTargetRefusedOnCascade(t *testing.T) {
	db := relScopeDB(t)
	app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	app.Entity("users", auth.UserEntityConfig())
	off := false
	app.Entity("secrets", entity.EntityConfig{
		Fields:   []schema.Field{{Name: "project_id", Type: schema.String}, {Name: "value", Type: schema.String}},
		Exposure: &entity.ExposureConfig{CRUD: &off},
	}.WithTimestamps(false))
	secrets := entity.HasMany("secrets", "secrets", "project_id")
	secrets.CascadeWrite = true
	members := entity.ManyToMany("members", "users", "project_members", "project_id", "user_id")
	members.CascadeWrite = true
	app.Entity("projects", entity.EntityConfig{
		Fields:    []schema.Field{{Name: "name", Type: schema.String}},
		Relations: []entity.Relation{secrets, members},
	}.WithTimestamps(false))
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	mustExecRel(t, db, `INSERT INTO users (id, email, password_hash, roles, password_set, created_at, updated_at) VALUES ('u-alice','alice@example.test','HASH','["admin"]',1,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`)
	bob := &auth.BasicUser{ID: "u-bob", Email: "bob@example.test", Roles: []string{"user"}}
	for _, tc := range []struct{ body, table string }{
		{`{"name":"p1","secrets":[{"value":"CASCADE-SECRET"}]}`, "secrets"},
		{`{"name":"p2","members":["u-alice"]}`, "project_members"},
	} {
		code, body := relScopeDo(app, "POST", "/projects", tc.body, bob, "")
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + tc.table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if code < 400 || n != 0 {
			t.Errorf("SECURITY: POST /projects %s = %d %s, %d %s rows written", tc.body, code, body, n, tc.table)
		}
	}
}

func readerReachesAuthor(t *testing.T, app *framework.App, ctx context.Context) []string {
	t.Helper()
	r, err := app.Reader(ctx, "notes")
	if err != nil {
		t.Fatal(err)
	}
	notes, err := r.List(crud.ListOptions{})
	if err != nil || len(notes) != 1 {
		t.Fatalf("List notes = %v, %v", notes, err)
	}
	noteID, _ := notes[0]["id"].(string)
	nested := []crud.NestedFilter{{Relation: "author", Field: "email", Op: filter.OpLike, Value: "alice"}}
	var served []string
	for _, p := range []struct {
		name string
		read func() error
	}{
		{"include", func() error { _, err := r.List(crud.ListOptions{Includes: []string{"author"}}); return err }},
		{"get include", func() error { _, err := r.Get(noteID, "author"); return err }},
		{"nested filter", func() error { _, err := r.List(crud.ListOptions{NestedFilters: nested}); return err }},
		{"count", func() error { _, err := r.Count(crud.ListOptions{NestedFilters: nested}); return err }},
		{"count related", func() error { _, err := r.CountRelated("author", []string{noteID}, crud.ListOptions{}); return err }},
	} {
		switch err := p.read(); {
		case err == nil:
			served = append(served, p.name)
		case !errors.Is(err, crud.ErrForbidden):
			t.Errorf("%s refusal = %v; want ErrForbidden", p.name, err)
		}
	}
	return served
}

func TestReaderRefusesCRUDOffTargetOnRelations(t *testing.T) {
	app, bob := readerRelApp(t, auth.UserEntityConfig())
	if served := readerReachesAuthor(t, app, bob); len(served) > 0 {
		t.Errorf("SECURITY: a Reader reached CRUD-off users through %v", served)
	}
}

func TestReaderOptInReachesRelationsReaderOnly(t *testing.T) {
	app, bob := readerRelApp(t, userConfigWithReaderOptIn())
	if served := readerReachesAuthor(t, app, bob); len(served) != 5 {
		t.Errorf("Reader with Exposure.Reader served %v, want every path", served)
	}
	user := &auth.BasicUser{ID: "u-bob", Email: "bob@example.test", Roles: []string{"user"}}
	for _, p := range []string{"/notes?include=author", "/notes?author.email_like=alice"} {
		if code, body := relScopeDo(app, "GET", p, "", user, ""); code != http.StatusForbidden || strings.Contains(body, "alice@example.test") {
			t.Errorf("SECURITY: GET %s = %d %s, want 403", p, code, body)
		}
	}
}

func TestReaderRefusesCRUDOffEntityDirectly(t *testing.T) {
	app, bob := readerRelApp(t, auth.UserEntityConfig())
	r, err := app.Reader(bob, "users")
	if err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"List":   func() error { _, err := r.List(crud.ListOptions{}); return err }(),
		"Get":    func() error { _, err := r.Get("u-alice"); return err }(),
		"Count":  func() error { _, err := r.Count(crud.ListOptions{}); return err }(),
		"Exists": func() error { _, err := r.Exists(crud.ListOptions{}); return err }(),
		"CountRelated": func() error {
			_, err := r.CountRelated("sessions", []string{"u-alice"}, crud.ListOptions{})
			return err
		}(),
	} {
		if !errors.Is(err, crud.ErrForbidden) {
			t.Errorf("SECURITY: %s of CRUD-off users = %v; want ErrForbidden", name, err)
		}
	}
	ev := event.Event{Type: event.EntityUpdated, Data: map[string]any{"entity": "users", "id": "u-alice", "record": map[string]any{"id": "u-alice", "email": "alice@example.test"}}}
	if out, ok := r.ProjectEvent(ev); ok {
		t.Errorf("SECURITY: ProjectEvent of CRUD-off users = %v", out)
	}
}

func TestReaderOptInReadsDirectly(t *testing.T) {
	app, bob := readerRelApp(t, userConfigWithReaderOptIn())
	r, err := app.Reader(bob, "users")
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := r.List(crud.ListOptions{}); err != nil || len(rows) != 1 {
		t.Errorf("List with Exposure.Reader = %v, %v; want alice", rows, err)
	}
	user := &auth.BasicUser{ID: "u-bob", Email: "bob@example.test", Roles: []string{"user"}}
	if code, body := relScopeDo(app, "GET", "/users", "", user, ""); code == http.StatusOK || strings.Contains(body, "alice@example.test") {
		t.Errorf("SECURITY: GET /users = %d %s with Exposure.Reader", code, body)
	}
}

func TestReaderHonorsTokenScopes(t *testing.T) {
	app, bob := readerRelApp(t, userConfigWithReaderOptIn())
	ev := event.Event{Type: event.EntityUpdated, Data: map[string]any{"entity": "users", "id": "u-alice", "record": map[string]any{"id": "u-alice", "email": "alice@example.test"}}}
	for _, tc := range []struct {
		entity string
		scopes []string
		want   bool
	}{
		{"users", []string{"notes:read"}, false},
		{"users", []string{"users:read"}, true},
		{"notes", []string{"users:read"}, false},
		{"notes", []string{"notes:read"}, true},
	} {
		r, err := app.Reader(access.WithHeldScopes(bob, tc.scopes), tc.entity)
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.List(crud.ListOptions{})
		if got := err == nil; got != tc.want || (!got && !errors.Is(err, crud.ErrForbidden)) {
			t.Errorf("SECURITY: List %s with scopes %v = %v; want served %v", tc.entity, tc.scopes, err, tc.want)
		}
		if tc.entity == "users" {
			if _, ok := r.ProjectEvent(ev); ok != tc.want {
				t.Errorf("SECURITY: ProjectEvent users with scopes %v = %v; want %v", tc.scopes, ok, tc.want)
			}
		}
	}
}

type relScopeWorld struct {
	app                        *framework.App
	db                         *sql.DB
	readTok, writeTok, bothTok string
}

func newRelScopeWorld(t *testing.T) relScopeWorld {
	t.Helper()
	db := relScopeDB(t)
	app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware(), framework.WithAPIPrefix("/api"))
	app.Entity("users", auth.UserEntityConfig())
	inv := entity.HasMany("invoices", "invoices", "customer_id")
	inv.CascadeWrite = true
	app.Entity("customers", entity.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}, Relations: []entity.Relation{inv}}.WithTimestamps(false))
	app.Entity("invoices", entity.EntityConfig{Fields: []schema.Field{{Name: "customer_id", Type: schema.String}, {Name: "memo", Type: schema.String}}}.WithTimestamps(false))
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	users := auth.NewEntityUserStore(db, "users")
	tokens, err := auth.NewSQLAPITokenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	app.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if s := r.Header.Get("X-Test-Grant"); s != "" {
				ctx := embed.WithGrant(r.Context(), embed.Grant{Surface: "t", Subject: "u-embed", Scopes: strings.Split(s, ",")})
				r = r.WithContext(handler.SetUser(ctx, &auth.BasicUser{ID: "u-embed"}))
			}
			next.ServeHTTP(w, r)
		})
	})
	app.Use(auth.TokenMiddleware(users, nil, tokens))
	app.Use(auth.RequireAPIScopes("/api"))
	ctx := context.Background()
	u, err := users.CreateUser(ctx, "owner@example.test", "pw-unused-123", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	mustExecRel(t, db, `INSERT INTO customers (id, name) VALUES ('c1','Acme')`)
	mustExecRel(t, db, `INSERT INTO invoices (id, customer_id, memo) VALUES ('i1','c1','SCOPE-INVOICE-MEMO')`)
	issue := func(scopes ...string) string {
		tok, _, err := auth.IssueToken(ctx, tokens, auth.TokenSpec{Name: strings.Join(scopes, ","), OwnerKind: "user", OwnerID: u.GetID(), Scopes: scopes})
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	return relScopeWorld{app: app, db: db, readTok: issue("customers:read"), writeTok: issue("customers:write"), bothTok: issue("customers:*", "invoices:*")}
}

func TestScopedTokenIncludeNeedsTargetScope(t *testing.T) {
	w := newRelScopeWorld(t)
	for _, p := range []string{"/api/customers?include=invoices", "/api/customers/c1?include=invoices"} {
		if code, body := relScopeDo(w.app, "GET", p, "", nil, w.readTok); code != http.StatusForbidden || strings.Contains(body, "SCOPE-INVOICE-MEMO") {
			t.Errorf("SECURITY: customers:read GET %s = %d %s, want 403", p, code, body)
		}
		if code, body := relScopeDo(w.app, "GET", p, "", nil, w.bothTok); code != http.StatusOK || !strings.Contains(body, "SCOPE-INVOICE-MEMO") {
			t.Errorf("customers+invoices token GET %s = %d %s, want 200", p, code, body)
		}
	}
}

func TestScopedTokenNestedFilterNeedsScope(t *testing.T) {
	w := newRelScopeWorld(t)
	for _, p := range []string{"/api/customers?invoices.memo_like=SCOPE-INV", "/api/customers?invoices.memo_like=zzz"} {
		if code, body := relScopeDo(w.app, "GET", p, "", nil, w.readTok); code != http.StatusForbidden {
			t.Errorf("SECURITY: customers:read GET %s = %d %s, want 403", p, code, body)
		}
	}
	if code, body := relScopeDo(w.app, "GET", "/api/customers?invoices.memo_like=SCOPE-INV", "", nil, w.bothTok); code != http.StatusOK || !strings.Contains(body, `"total":1`) {
		t.Errorf("customers+invoices token nested filter = %d %s, want 200 total 1", code, body)
	}
}

func TestScopedTokenCascadeNeedsTargetScope(t *testing.T) {
	w := newRelScopeWorld(t)
	code, body := relScopeDo(w.app, "POST", "/api/customers", `{"name":"Nested","invoices":[{"memo":"SCOPE-CASCADE"}]}`, nil, w.writeTok)
	var n int
	if err := w.db.QueryRow(`SELECT COUNT(*) FROM invoices WHERE memo = 'SCOPE-CASCADE'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if code < 400 || n != 0 {
		t.Errorf("SECURITY: customers:write cascade create = %d %s, %d rows written", code, body, n)
	}
	if code, body := relScopeDo(w.app, "POST", "/api/customers", `{"name":"Nested2","invoices":[{"memo":"SCOPE-CASCADE-OK"}]}`, nil, w.bothTok); code != http.StatusCreated {
		t.Errorf("customers+invoices cascade create = %d %s, want 201", code, body)
	}
}

func TestEmbedGrantIncludeNeedsTargetScope(t *testing.T) {
	w := newRelScopeWorld(t)
	get := func(scopes, path string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Test-Grant", scopes)
		rec := httptest.NewRecorder()
		w.app.Router().ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	for _, p := range []string{"/api/customers?include=invoices", "/api/customers?invoices.memo_like=SCOPE-INV"} {
		if code, body := get("customers:read", p); code != http.StatusForbidden || strings.Contains(body, "SCOPE-INVOICE-MEMO") {
			t.Errorf("SECURITY: grant customers:read GET %s = %d %s, want 403", p, code, body)
		}
		if code, body := get("customers:read,invoices:read", p); code != http.StatusOK {
			t.Errorf("grant customers+invoices GET %s = %d %s, want 200", p, code, body)
		}
	}
}
