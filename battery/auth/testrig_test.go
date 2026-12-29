package auth

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"golang.org/x/crypto/bcrypt"
)

// Package-level fast bcrypt cost for tests; runs before any init().
var _ = func() struct{} {
	bcryptCost = bcrypt.MinCost
	return struct{}{}
}()

func withDefaultBcryptCost(t *testing.T) {
	t.Helper()
	old := bcryptCost
	bcryptCost = bcrypt.DefaultCost
	t.Cleanup(func() { bcryptCost = old })
}

// rendezvous pins a read->write race window open deterministically in a store wrapper.
type rendezvous struct {
	armed     atomic.Bool
	entered   atomic.Int64
	release   chan struct{}
	closeOnce sync.Once
}

func (r *rendezvous) gate(ctx context.Context) error {
	if !r.armed.Load() {
		return nil
	}
	if r.entered.Add(1) == 1 {
		select {
		case <-r.release:
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
		}
		return nil
	}
	r.closeOnce.Do(func() { close(r.release) })
	return nil
}

// ─── in-memory user store ───────────────────────────────────────────────────

type memoryLinkEntry struct {
	userID   string
	profile  OAuthAccountProfile
	linkedAt time.Time
}

type linkKey struct {
	provider   string
	providerID string
}

type storeEntry struct {
	user          User
	hash          string
	passwordSet   bool
	emailVerified bool
}

// memoryUserStore is a goroutine-safe in-memory UserStore + OAuthLinker + AccountLister/Unlinker +
// PasswordChecker/Clearer + EmailVerifier/EmailVerifiedChecker + OAuthUserCreator for tests.
type memoryUserStore struct {
	users  map[string]*storeEntry
	byID   map[string]*storeEntry
	nextID int
	mu     sync.Mutex
	links  map[linkKey]memoryLinkEntry
}

func newMemoryUserStore() *memoryUserStore {
	return &memoryUserStore{
		users: make(map[string]*storeEntry),
		byID:  make(map[string]*storeEntry),
	}
}

func (s *memoryUserStore) linksMap() map[linkKey]memoryLinkEntry {
	if s.links == nil {
		s.links = make(map[linkKey]memoryLinkEntry)
	}
	return s.links
}

func (s *memoryUserStore) FindByEmail(_ context.Context, email string) (User, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.users[email]
	if !ok {
		return nil, "", ErrUserNotFound
	}
	return e.user, e.hash, nil
}

func (s *memoryUserStore) FindByID(_ context.Context, id string) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.byID[id]
	if !ok {
		return nil, ErrUserNotFound
	}
	return e.user, nil
}

func (s *memoryUserStore) CreateUser(_ context.Context, email, hashedPassword string, roles []string) (User, error) {
	return s.insertUser(email, hashedPassword, roles, true)
}

func (s *memoryUserStore) CreateUserNoPassword(_ context.Context, email string, roles []string) (User, error) {
	return s.insertUser(email, passwordPlaceholderHash, roles, false)
}

func (s *memoryUserStore) insertUser(email, hash string, roles []string, pwSet bool) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.users[email]; exists {
		return nil, ErrEmailTaken
	}
	s.nextID++
	id := "user-" + strconv.Itoa(s.nextID)
	user := &BasicUser{ID: id, Email: email, Roles: roles}
	entry := &storeEntry{user: user, hash: hash, passwordSet: pwSet}
	s.users[email] = entry
	s.byID[id] = entry
	return user, nil
}

func replaceUserRoles(u User, roles []string) User {
	if bu, ok := u.(*BasicUser); ok {
		bu.Roles = roles
		return bu
	}
	return &BasicUser{ID: u.GetID(), Email: u.GetEmail(), Roles: roles}
}

func (s *memoryUserStore) UpdateRoles(_ context.Context, userID string, roles []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.byID[userID]
	if !ok {
		return ErrUserNotFound
	}
	e.user = replaceUserRoles(e.user, roles)
	return nil
}

func setBasicUserRoles(byID map[string]User, userID string, roles []string) error {
	u, ok := byID[userID]
	if !ok {
		return ErrUserNotFound
	}
	byID[userID] = replaceUserRoles(u, roles)
	return nil
}

func (s *memoryUserStore) FindByOAuth(_ context.Context, provider, providerID string) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.linksMap()[linkKey{provider, providerID}]; ok {
		if u, ok := s.byID[e.userID]; ok {
			return u.user, nil
		}
	}
	return nil, ErrUserNotFound
}

func (s *memoryUserStore) LinkOAuth(_ context.Context, userID, provider, providerID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.linksMap()
	k := linkKey{provider, providerID}
	if _, exists := m[k]; !exists {
		m[k] = memoryLinkEntry{userID: userID, linkedAt: time.Now()}
	}
	return nil
}

func (s *memoryUserStore) LinkOAuthEnriched(_ context.Context, userID, provider, providerID string, profile OAuthAccountProfile) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.linksMap()
	k := linkKey{provider, providerID}
	prev := m[k]
	prev.userID = userID
	prev.profile = profile
	prev.linkedAt = time.Now()
	m[k] = prev
	return nil
}

func (s *memoryUserStore) ListAccounts(_ context.Context, userID string) ([]Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Account, 0)
	for k, e := range s.linksMap() {
		if e.userID != userID {
			continue
		}
		t := e.linkedAt
		out = append(out, Account{
			Provider: k.provider, ProviderID: k.providerID,
			Email: e.profile.Email, Name: e.profile.Name, AvatarURL: e.profile.AvatarURL,
			LinkedAt: &t,
		})
	}
	slices.SortFunc(out, func(a, b Account) int { return strings.Compare(a.Provider, b.Provider) })
	return out, nil
}

func (s *memoryUserStore) UnlinkOAuth(_ context.Context, userID, provider string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.linksMap()
	for k, e := range m {
		if e.userID == userID && k.provider == provider {
			delete(m, k)
		}
	}
	return nil
}

func (s *memoryUserStore) HasPassword(_ context.Context, userID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.byID[userID]
	if !ok {
		return false, ErrUserNotFound
	}
	return e.passwordSet, nil
}

func (s *memoryUserStore) MarkEmailVerified(_ context.Context, userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.byID[userID]
	if !ok {
		return ErrUserNotFound
	}
	e.emailVerified = true
	return nil
}

func (s *memoryUserStore) IsEmailVerified(_ context.Context, userID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.byID[userID]
	if !ok {
		return false, ErrUserNotFound
	}
	return e.emailVerified, nil
}

func (s *memoryUserStore) ClearPassword(_ context.Context, userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.byID[userID]
	if !ok {
		return ErrUserNotFound
	}
	e.hash, e.passwordSet = passwordPlaceholderHash, false
	return nil
}

// ─── legacy-compatible shared helpers ───────────────────────────────────────

func newTestManager(t *testing.T) (*AuthManager, *memoryUserStore) {
	t.Helper()
	return newCoreManager(t, func(c *AuthConfig) { c.DevMode = true })
}

func newCoreManager(t *testing.T, mode func(*AuthConfig)) (*AuthManager, *memoryUserStore) {
	t.Helper()
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) {
		c.DevMode = false
		mode(c)
	}), rigCore())
	return r.mgr, r.users
}

func mountRoutes(mgr *AuthManager) *router.Router {
	r := router.New()
	mgr.RegisterRoutes(r)
	return r
}

func seedUser(t *testing.T, store UserStore, email, password string) User {
	t.Helper()
	hash, err := HashPassword(password)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	user, err := store.CreateUser(context.Background(), email, hash, []string{"user"})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return user
}

func postAuthJSON(r *router.Router, path string, payload map[string]string, contentType string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// ─── composable authRig harness ─────────────────────────────────────────────

type authRig struct {
	t        *testing.T
	mgr      *AuthManager
	users    *memoryUserStore
	sessions SessionStore
	router   *router.Router
	audit    *recordingAuditSink
	mailer   *recordingMailer
}

type rigOptions struct {
	cfgMods []func(*AuthConfig)
	plugins []AuthPlugin
	noInit  bool
	audit   bool
}

type rigOption func(*rigOptions)

func rigConfig(fn func(*AuthConfig)) rigOption {
	return func(o *rigOptions) { o.cfgMods = append(o.cfgMods, fn) }
}

func rigProd() rigOption {
	return rigConfig(func(c *AuthConfig) {
		c.DevMode = false
		c.AllowInMemoryStores = true
	})
}

func rigUserStore(s UserStore) rigOption {
	return rigConfig(func(c *AuthConfig) { c.UserStore = s })
}

func rigSessionStore(s SessionStore) rigOption {
	return rigConfig(func(c *AuthConfig) { c.SessionStore = s })
}

func rigPlugins(ps ...AuthPlugin) rigOption {
	return func(o *rigOptions) { o.plugins = append(o.plugins, ps...) }
}

func rigCore() rigOption { return rigPlugins(NewCorePlugin()) }

func rigAudit() rigOption { return func(o *rigOptions) { o.audit = true } }

func rigNoInit() rigOption { return func(o *rigOptions) { o.noInit = true } }

func newAuthRig(t *testing.T, opts ...rigOption) *authRig {
	t.Helper()
	var o rigOptions
	for _, fn := range opts {
		fn(&o)
	}
	users := newMemoryUserStore()
	cfg := AuthConfig{
		DevMode:    true,
		JWTSecret:  "test-secret",
		JWTExpiry:  time.Hour,
		SessionTTL: 24 * time.Hour,
		UserStore:  users,
	}
	var sink *recordingAuditSink
	if o.audit {
		sink = &recordingAuditSink{}
		cfg.AuditSink = sink
	}
	for _, mod := range o.cfgMods {
		mod(&cfg)
	}
	mgr := New(cfg)
	for _, p := range o.plugins {
		mgr.Use(p)
	}
	r := &authRig{t: t, mgr: mgr, users: users, sessions: mgr.SessionStore(), audit: sink, mailer: &recordingMailer{}}
	if !o.noInit {
		if err := mgr.Init(nil); err != nil {
			t.Fatalf("mgr.Init: %v", err)
		}
		t.Cleanup(func() { _ = mgr.OnStop(context.Background()) })
		r.router = mountRoutes(mgr)
	}
	return r
}

// ─── request builders & assertions ──────────────────────────────────────────

type reqOption func(*http.Request)

func withCookie(c *http.Cookie) reqOption {
	return func(r *http.Request) {
		if c != nil {
			r.AddCookie(c)
		}
	}
}

func withCookies(cs ...*http.Cookie) reqOption {
	return func(r *http.Request) {
		for _, c := range cs {
			if c != nil {
				r.AddCookie(c)
			}
		}
	}
}

func withOrigin(origin string) reqOption  { return withReqHeader("Origin", origin) }
func withReferer(ref string) reqOption    { return withReqHeader("Referer", ref) }
func withBearer(tok string) reqOption     { return withReqHeader("Authorization", "Bearer "+tok) }
func withContentType(ct string) reqOption { return withReqHeader("Content-Type", ct) }
func withRemoteAddr(addr string) reqOption {
	return func(r *http.Request) { r.RemoteAddr = addr }
}
func withHost(host string) reqOption {
	return func(r *http.Request) { r.Host = host }
}
func withReqHeader(k, v string) reqOption {
	return func(r *http.Request) { r.Header.Set(k, v) }
}
func withCtx(fn func(context.Context) context.Context) reqOption {
	return func(r *http.Request) { *r = *r.WithContext(fn(r.Context())) }
}

func serveReq(h http.Handler, method, path string, body io.Reader, opts ...reqOption) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, body)
	for _, opt := range opts {
		opt(req)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func serveJSON(h http.Handler, method, path string, payload any, opts ...reqOption) *httptest.ResponseRecorder {
	var body []byte
	switch v := payload.(type) {
	case nil:
	case string:
		body = []byte(v)
	case []byte:
		body = v
	default:
		body, _ = json.Marshal(v)
	}
	all := append([]reqOption{withContentType("application/json")}, opts...)
	return serveReq(h, method, path, bytes.NewReader(body), all...)
}

func serveForm(h http.Handler, path string, form url.Values, opts ...reqOption) *httptest.ResponseRecorder {
	all := append([]reqOption{withContentType("application/x-www-form-urlencoded")}, opts...)
	return serveReq(h, http.MethodPost, path, strings.NewReader(form.Encode()), all...)
}

func (r *authRig) do(method, path string, body io.Reader, opts ...reqOption) *httptest.ResponseRecorder {
	return serveReq(r.router, method, path, body, opts...)
}

func (r *authRig) get(path string, opts ...reqOption) *httptest.ResponseRecorder {
	return serveReq(r.router, http.MethodGet, path, nil, opts...)
}

func (r *authRig) delete(path string, opts ...reqOption) *httptest.ResponseRecorder {
	return serveReq(r.router, http.MethodDelete, path, nil, opts...)
}

func (r *authRig) postJSON(path string, payload any, opts ...reqOption) *httptest.ResponseRecorder {
	return serveJSON(r.router, http.MethodPost, path, payload, opts...)
}

func (r *authRig) postForm(path string, form url.Values, opts ...reqOption) *httptest.ResponseRecorder {
	return serveForm(r.router, path, form, opts...)
}

func (r *authRig) seedUser(email, password string) User {
	r.t.Helper()
	return seedUser(r.t, r.mgr.UserStore(), email, password)
}

func (r *authRig) seedVerified(email, password string) User {
	r.t.Helper()
	u := r.seedUser(email, password)
	if v, ok := r.mgr.UserStore().(EmailVerifier); ok {
		if err := v.MarkEmailVerified(context.Background(), u.GetID()); err != nil {
			r.t.Fatalf("MarkEmailVerified: %v", err)
		}
	}
	return u
}

func (r *authRig) loginCookie(email, password string) *http.Cookie {
	r.t.Helper()
	rec := r.postJSON("/auth/login", map[string]string{"email": email, "password": password})
	wantCode(r.t, rec, http.StatusOK)
	return mustCookie(r.t, rec, r.mgr.Config().SessionCookie)
}

func (r *authRig) mintSession(userID string) (*Session, *http.Cookie) {
	r.t.Helper()
	sess, err := r.mgr.SessionStore().Create(context.Background(), userID, time.Hour)
	if err != nil {
		r.t.Fatalf("SessionStore.Create: %v", err)
	}
	return sess, &http.Cookie{Name: r.mgr.Config().SessionCookie, Value: sess.Token}
}

func wantCode(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d (location=%q body=%s)", rec.Code, want, rec.Header().Get("Location"), rec.Body.String())
	}
}

func decodeJSON[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode json: %v (body=%s)", err, rec.Body.String())
	}
	return out
}

func decodeJSONMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	return decodeJSON[map[string]any](t, rec)
}

func wantErrReason(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantReason string) {
	t.Helper()
	wantCode(t, rec, wantStatus)
	body := decodeJSONMap(t, rec)
	if got, _ := body["reason"].(string); got != wantReason {
		t.Fatalf("reason = %q, want %q (body=%s)", got, wantReason, rec.Body.String())
	}
}

func wantNoStore(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
}

func findCookie(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func mustCookie(t *testing.T, rec *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	c := findCookie(rec, name)
	if c == nil {
		t.Fatalf("cookie %q not set in response", name)
	}
	return c
}

// ─── composable hookable test doubles ───────────────────────────────────────

type hookUserStore struct {
	*memoryUserStore
	onFindByEmail func(context.Context, string) (User, string, error)
	onFindByID    func(context.Context, string) (User, error)
	onCreateUser  func(context.Context, string, string, []string) (User, error)
	onUpdateRoles func(context.Context, string, []string) error
	onHasPassword func(context.Context, string) (bool, error)
}

func newHookUserStore() *hookUserStore {
	return &hookUserStore{memoryUserStore: newMemoryUserStore()}
}

func (s *hookUserStore) FindByEmail(ctx context.Context, email string) (User, string, error) {
	if s.onFindByEmail != nil {
		return s.onFindByEmail(ctx, email)
	}
	return s.memoryUserStore.FindByEmail(ctx, email)
}

func (s *hookUserStore) FindByID(ctx context.Context, id string) (User, error) {
	if s.onFindByID != nil {
		return s.onFindByID(ctx, id)
	}
	return s.memoryUserStore.FindByID(ctx, id)
}

func (s *hookUserStore) CreateUser(ctx context.Context, email, hash string, roles []string) (User, error) {
	if s.onCreateUser != nil {
		return s.onCreateUser(ctx, email, hash, roles)
	}
	return s.memoryUserStore.CreateUser(ctx, email, hash, roles)
}

func (s *hookUserStore) UpdateRoles(ctx context.Context, userID string, roles []string) error {
	if s.onUpdateRoles != nil {
		return s.onUpdateRoles(ctx, userID, roles)
	}
	return s.memoryUserStore.UpdateRoles(ctx, userID, roles)
}

func (s *hookUserStore) HasPassword(ctx context.Context, userID string) (bool, error) {
	if s.onHasPassword != nil {
		return s.onHasPassword(ctx, userID)
	}
	return s.memoryUserStore.HasPassword(ctx, userID)
}

type hookPasswordUserStore struct {
	*hookUserStore
}

func newHookPasswordUserStore() *hookPasswordUserStore {
	return &hookPasswordUserStore{hookUserStore: newHookUserStore()}
}

func (s *hookPasswordUserStore) SetPassword(_ context.Context, userID, hashedPassword string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.byID[userID]
	if !ok {
		return ErrUserNotFound
	}
	e.hash, e.passwordSet = hashedPassword, true
	return nil
}

func (s *hookPasswordUserStore) SwapPassword(_ context.Context, userID, oldHash, newHash string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.byID[userID]
	if !ok || e.hash != oldHash {
		return false, nil
	}
	e.hash, e.passwordSet = newHash, true
	return true, nil
}

type hookSessionStore struct {
	*MemorySessionStore
	onCreate       func(context.Context, string, time.Duration) (*Session, error)
	onGet          func(context.Context, string) (*Session, error)
	onDelete       func(context.Context, string) error
	onCleanup      func(context.Context) (int, error)
	onDeleteByUser func(context.Context, string) (int, error)
	onMarkTwoFA    func(context.Context, string) error
	onMarkPending  func(context.Context, string) error
}

func newHookSessionStore() *hookSessionStore {
	return &hookSessionStore{MemorySessionStore: NewMemorySessionStore()}
}

func (s *hookSessionStore) Create(ctx context.Context, userID string, ttl time.Duration) (*Session, error) {
	if s.onCreate != nil {
		return s.onCreate(ctx, userID, ttl)
	}
	return s.MemorySessionStore.Create(ctx, userID, ttl)
}

func (s *hookSessionStore) Get(ctx context.Context, token string) (*Session, error) {
	if s.onGet != nil {
		return s.onGet(ctx, token)
	}
	return s.MemorySessionStore.Get(ctx, token)
}

func (s *hookSessionStore) Delete(ctx context.Context, token string) error {
	if s.onDelete != nil {
		return s.onDelete(ctx, token)
	}
	return s.MemorySessionStore.Delete(ctx, token)
}

func (s *hookSessionStore) Cleanup(ctx context.Context) (int, error) {
	if s.onCleanup != nil {
		return s.onCleanup(ctx)
	}
	return s.MemorySessionStore.Cleanup(ctx)
}

func (s *hookSessionStore) DeleteByUser(ctx context.Context, userID string) (int, error) {
	if s.onDeleteByUser != nil {
		return s.onDeleteByUser(ctx, userID)
	}
	return s.MemorySessionStore.DeleteByUser(ctx, userID)
}

func (s *hookSessionStore) MarkTwoFactorVerified(ctx context.Context, token string) error {
	if s.onMarkTwoFA != nil {
		return s.onMarkTwoFA(ctx, token)
	}
	return s.MemorySessionStore.MarkTwoFactorVerified(ctx, token)
}

func (s *hookSessionStore) MarkPendingTwoFactor(ctx context.Context, token string) error {
	if s.onMarkPending != nil {
		return s.onMarkPending(ctx, token)
	}
	return s.MemorySessionStore.MarkPendingTwoFactor(ctx, token)
}

type hookTokenStore struct {
	*MemoryMagicLinkTokenStore
	onCreate        func(context.Context, string, time.Duration) (string, error)
	onRedeem        func(context.Context, string) (string, error)
	onPeek          func(context.Context, string) (string, error)
	onDeletePayload func(context.Context, string) (int, error)
	onCleanup       func(context.Context) (int, error)
}

func newHookTokenStore() *hookTokenStore {
	return &hookTokenStore{MemoryMagicLinkTokenStore: NewMemoryMagicLinkTokenStore()}
}

func (s *hookTokenStore) CreateToken(ctx context.Context, payload string, ttl time.Duration) (string, error) {
	if s.onCreate != nil {
		return s.onCreate(ctx, payload, ttl)
	}
	return s.MemoryMagicLinkTokenStore.CreateToken(ctx, payload, ttl)
}

func (s *hookTokenStore) RedeemToken(ctx context.Context, token string) (string, error) {
	if s.onRedeem != nil {
		return s.onRedeem(ctx, token)
	}
	return s.MemoryMagicLinkTokenStore.RedeemToken(ctx, token)
}

func (s *hookTokenStore) PeekToken(ctx context.Context, token string) (string, error) {
	if s.onPeek != nil {
		return s.onPeek(ctx, token)
	}
	return s.MemoryMagicLinkTokenStore.PeekToken(ctx, token)
}

func (s *hookTokenStore) DeleteTokensForPayload(ctx context.Context, payload string) (int, error) {
	if s.onDeletePayload != nil {
		return s.onDeletePayload(ctx, payload)
	}
	return s.MemoryMagicLinkTokenStore.DeleteTokensForPayload(ctx, payload)
}

func (s *hookTokenStore) Cleanup(ctx context.Context) (int, error) {
	if s.onCleanup != nil {
		return s.onCleanup(ctx)
	}
	return s.MemoryMagicLinkTokenStore.Cleanup(ctx)
}

type hookTwoFAStore struct {
	*MemoryTwoFAStore
	onGet    func(context.Context, string) (*TwoFAState, error)
	onSet    func(context.Context, string, *TwoFAState) error
	onDelete func(context.Context, string) error
	onCAS    func(context.Context, string, *TwoFAState, *TwoFAState) (bool, error)
}

func newHookTwoFAStore() *hookTwoFAStore {
	return &hookTwoFAStore{MemoryTwoFAStore: NewMemoryTwoFAStore()}
}

func (s *hookTwoFAStore) GetTwoFA(ctx context.Context, userID string) (*TwoFAState, error) {
	if s.onGet != nil {
		return s.onGet(ctx, userID)
	}
	return s.MemoryTwoFAStore.GetTwoFA(ctx, userID)
}

func (s *hookTwoFAStore) SetTwoFA(ctx context.Context, userID string, st *TwoFAState) error {
	if s.onSet != nil {
		return s.onSet(ctx, userID, st)
	}
	return s.MemoryTwoFAStore.SetTwoFA(ctx, userID, st)
}

func (s *hookTwoFAStore) DeleteTwoFA(ctx context.Context, userID string) error {
	if s.onDelete != nil {
		return s.onDelete(ctx, userID)
	}
	return s.MemoryTwoFAStore.DeleteTwoFA(ctx, userID)
}

func (s *hookTwoFAStore) CompareAndSwapTwoFA(ctx context.Context, userID string, expect, next *TwoFAState) (bool, error) {
	if s.onCAS != nil {
		return s.onCAS(ctx, userID, expect, next)
	}
	return s.MemoryTwoFAStore.CompareAndSwapTwoFA(ctx, userID, expect, next)
}

type hookPasskeyStore struct {
	*MemoryPasskeyStore
	onGet       func(context.Context, []byte) (PasskeyCredential, error)
	onList      func(context.Context, string) ([]PasskeyCredential, error)
	onRecordUse func(context.Context, []byte, uint32, uint32, bool, time.Time) (bool, error)
	onDelete    func(context.Context, string, []byte) (bool, error)
	onDeleteAll func(context.Context, string) (int, error)
}

func (s *hookPasskeyStore) GetPasskey(ctx context.Context, id []byte) (PasskeyCredential, error) {
	if s.onGet != nil {
		return s.onGet(ctx, id)
	}
	return s.MemoryPasskeyStore.GetPasskey(ctx, id)
}

func (s *hookPasskeyStore) ListPasskeys(ctx context.Context, userID string) ([]PasskeyCredential, error) {
	if s.onList != nil {
		return s.onList(ctx, userID)
	}
	return s.MemoryPasskeyStore.ListPasskeys(ctx, userID)
}

func (s *hookPasskeyStore) RecordPasskeyUse(ctx context.Context, id []byte, old, next uint32, backedUp bool, at time.Time) (bool, error) {
	if s.onRecordUse != nil {
		return s.onRecordUse(ctx, id, old, next, backedUp, at)
	}
	return s.MemoryPasskeyStore.RecordPasskeyUse(ctx, id, old, next, backedUp, at)
}

func (s *hookPasskeyStore) DeletePasskey(ctx context.Context, userID string, id []byte) (bool, error) {
	if s.onDelete != nil {
		return s.onDelete(ctx, userID, id)
	}
	return s.MemoryPasskeyStore.DeletePasskey(ctx, userID, id)
}

func (s *hookPasskeyStore) DeletePasskeysForUser(ctx context.Context, userID string) (int, error) {
	if s.onDeleteAll != nil {
		return s.onDeleteAll(ctx, userID)
	}
	return s.MemoryPasskeyStore.DeletePasskeysForUser(ctx, userID)
}

type sentMail struct {
	To   string
	Body string
}

type recordingMailer struct {
	mu      sync.Mutex
	sent    []sentMail
	sendErr error
	onSend  func(ctx context.Context, to, body string) error
}

func (m *recordingMailer) record(ctx context.Context, to, body string) error {
	if m.onSend != nil {
		if err := m.onSend(ctx, to, body); err != nil {
			return err
		}
	}
	if m.sendErr != nil {
		return m.sendErr
	}
	m.mu.Lock()
	m.sent = append(m.sent, sentMail{To: to, Body: body})
	m.mu.Unlock()
	return nil
}

func (m *recordingMailer) Send(ctx context.Context, to, body string) error {
	return m.record(ctx, to, body)
}
func (m *recordingMailer) SendMagicLink(ctx context.Context, email, link string) error {
	return m.record(ctx, email, link)
}
func (m *recordingMailer) SendSignInCode(ctx context.Context, email, code string) error {
	return m.record(ctx, email, code)
}

func (m *recordingMailer) all() []sentMail {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.sent)
}

func (m *recordingMailer) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sent)
}

func (m *recordingMailer) last() sentMail {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.sent) == 0 {
		return sentMail{}
	}
	return m.sent[len(m.sent)-1]
}

type recordingAuditSink struct {
	mu     sync.Mutex
	evs    []SecurityEvent
	onEmit func(context.Context, SecurityEvent)
}

func (s *recordingAuditSink) SecurityEvent(ctx context.Context, ev SecurityEvent) {
	if s.onEmit != nil {
		s.onEmit(ctx, ev)
	}
	s.mu.Lock()
	s.evs = append(s.evs, ev)
	s.mu.Unlock()
}

func (s *recordingAuditSink) events() []SecurityEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.evs)
}

func (s *recordingAuditSink) kinds() []string {
	evs := s.events()
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = e.Kind
	}
	return out
}

func (s *recordingAuditSink) find(kind string) (SecurityEvent, bool) {
	for _, e := range s.events() {
		if e.Kind == kind {
			return e, true
		}
	}
	return SecurityEvent{}, false
}

func (s *recordingAuditSink) count(kind string) int {
	n := 0
	for _, e := range s.events() {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

type hookOAuthProvider struct {
	name        string
	authURL     string
	token       *OAuth2Token
	exchangeErr error
	info        *OAuth2UserInfo
	infoErr     error
}

func (p *hookOAuthProvider) Name() string {
	if p.name != "" {
		return p.name
	}
	return "mock"
}

func (p *hookOAuthProvider) AuthURL(state string) string {
	base := p.authURL
	if base == "" {
		base = "https://idp.example/auth"
	}
	return fmt.Sprintf("%s?state=%s", base, url.QueryEscape(state))
}

func (p *hookOAuthProvider) ExchangeCode(_ context.Context, code string) (*OAuth2Token, error) {
	if p.exchangeErr != nil {
		return nil, p.exchangeErr
	}
	if p.token != nil {
		return p.token, nil
	}
	return &OAuth2Token{AccessToken: "tok-" + code}, nil
}

func (p *hookOAuthProvider) FetchUserInfo(_ context.Context, _ string) (*OAuth2UserInfo, error) {
	if p.infoErr != nil {
		return nil, p.infoErr
	}
	return p.info, nil
}

// ─── shared helpers (referenced across battery/auth tests) ──────────────────

func totpNow(secret string) string {
	return GenerateTOTP(secret, uint64(time.Now().Unix()/30))
}

func steppedUpSessionCookie(t *testing.T, w *httptest.ResponseRecorder, name, old string) string {
	t.Helper()
	c := findCookie(w, name)
	if c == nil || c.Value == "" {
		t.Fatalf("challenge set no %s cookie", name)
	}
	if c.Value == old {
		t.Fatalf("challenge re-set the pre-challenge token")
	}
	return c.Value
}

type errorCheckerPlugin struct{}

func (errorCheckerPlugin) Name() string            { return "errchecker" }
func (errorCheckerPlugin) Init(*AuthManager) error { return nil }
func (errorCheckerPlugin) HasTwoFactorEnabled(context.Context, string) (bool, error) {
	return false, errors.New("2fa state lookup failed")
}

type enrolledCheckerPlugin struct{}

func (enrolledCheckerPlugin) Name() string            { return "enrolled" }
func (enrolledCheckerPlugin) Init(*AuthManager) error { return nil }
func (enrolledCheckerPlugin) HasTwoFactorEnabled(context.Context, string) (bool, error) {
	return true, nil
}

type challengeFixture struct {
	mgr         *AuthManager
	post        func(path, body, cookie, remote string) *httptest.ResponseRecorder
	login       func() string
	secret      string
	backupCodes []string
}

func newChallengeFixture(t *testing.T, cfg TwoFAConfig) *challengeFixture {
	t.Helper()
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) {
		c.JWTSecret = "cap-secret-0123456789abcdef-0123456789abcdef"
		c.SessionCookie, c.SessionTTL = "session_id", 7*24*time.Hour
	}), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(cfg)))
	rig.seedUser("guess@example.com", "guess-target-pw-1")

	f := &challengeFixture{mgr: rig.mgr}
	f.post = func(path, body, cookie, remote string) *httptest.ResponseRecorder {
		var opts []reqOption
		if cookie != "" {
			opts = append(opts, sessionCookieOpt(cookie))
		}
		if remote != "" {
			opts = append(opts, withRemoteAddr(remote))
		}
		return serveJSON(rig.router, http.MethodPost, path, body, opts...)
	}
	f.login = func() string { return rig.loginCookie("guess@example.com", "guess-target-pw-1").Value }
	secret, rawCodes, _ := enrollAndVerifyTwoFA(t, rig.router, f.login())
	f.secret = secret
	for _, c := range rawCodes {
		f.backupCodes = append(f.backupCodes, c.(string))
	}
	return f
}

type twofaSplitRig struct {
	t       *testing.T
	mgr     *AuthManager
	twofa   *TwoFAPlugin
	r       *router.Router
	ran     string
	victim  User
	attackr User
}

func newTwoFASplitRig(t *testing.T) *twofaSplitRig {
	t.Helper()
	twofa := NewTwoFAPlugin(TwoFAConfig{RateLimit: &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute}})
	base := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) {
		c.JWTSecret = "split-secret-0123456789abcdef-0123456789abcdef"
		c.SessionCookie = "session_id"
	}), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), twofa, NewAccountsPlugin()))

	g := &twofaSplitRig{
		t: t, mgr: base.mgr, twofa: twofa, r: base.router,
		victim:  base.seedUser("victim@example.com", "victim-password-1"),
		attackr: base.seedUser("attacker@example.com", "attacker-password-1"),
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if u := GetCurrentUser(req.Context()); u != nil {
			g.ran = u.GetID()
		}
		_, _ = w.Write([]byte("ok"))
	})
	g.r.Get("/protected", SessionMiddleware(g.mgr)(g.twofa.RequireTwoFA()(h)))
	g.r.Get("/protected-jwt", RequireAuth(g.mgr.JWT())(g.twofa.RequireTwoFA()(h)))
	return g
}

func (g *twofaSplitRig) do(method, path, body, bearer string, cookies ...string) *httptest.ResponseRecorder {
	var opts []reqOption
	if body != "" {
		opts = append(opts, withContentType("application/json"))
	}
	if bearer != "" {
		opts = append(opts, withBearer(bearer))
	}
	if len(cookies) > 0 {
		parts := make([]string, len(cookies))
		for i, v := range cookies {
			parts[i] = "session_id=" + v
		}
		opts = append(opts, withReqHeader("Cookie", strings.Join(parts, "; ")))
	}
	return serveReq(g.r, method, path, strings.NewReader(body), opts...)
}

func (g *twofaSplitRig) login(who string) (cookie, jwt string, pending bool) {
	g.t.Helper()
	w := g.do(http.MethodPost, "/auth/login", fmt.Sprintf(`{"email":"%s@example.com","password":"%s-password-1"}`, who, who), "")
	wantCode(g.t, w, http.StatusOK)
	resp := decodeJSON[struct {
		Token             string `json:"token"`
		TwoFactorRequired bool   `json:"two_factor_required"`
	}](g.t, w)
	return mustCookie(g.t, w, "session_id").Value, resp.Token, resp.TwoFactorRequired
}

func (g *twofaSplitRig) enroll(s string) (string, string) {
	g.t.Helper()
	secret, _, stepped := enrollAndVerifyTwoFA(g.t, g.r, s)
	return secret, stepped
}

func setupP17WithMagicLink(t *testing.T) (*AuthManager, *TwoFAPlugin, *MagicLinkPlugin, *router.Router) {
	t.Helper()
	twofa := NewTwoFAPlugin(TwoFAConfig{})
	magic := NewMagicLinkPlugin(MagicLinkConfig{TwoFactorURL: "/login/2fa"})
	verify := NewEmailVerificationPlugin(EmailVerificationConfig{DevMode: true, BaseURL: "http://localhost"})
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) {
		c.SessionTTL, c.SessionCookie = time.Hour, "session_id"
	}), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), twofa, magic, verify))
	hash, err := HashPassword("password123")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	user := &BasicUser{ID: "u-1", Email: "alice@example.com", Roles: []string{"user"}}
	rig.users.users["alice@example.com"] = &storeEntry{user: user, hash: hash, emailVerified: true}
	rig.users.byID[user.ID] = rig.users.users["alice@example.com"]
	if err := twofa.store.SetTwoFA(context.Background(), user.ID, &TwoFAState{Enabled: true, Secret: GenerateSecret(), Verified: true}); err != nil {
		t.Fatalf("SetTwoFA: %v", err)
	}
	return rig.mgr, twofa, magic, rig.router
}

func loginAliceTest(t *testing.T, r http.Handler) string {
	t.Helper()
	w := serveJSON(r, http.MethodPost, "/auth/login", map[string]string{"email": "alice@test.com", "password": "testpass"})
	wantCode(t, w, http.StatusOK)
	return mustCookie(t, w, "session_id").Value
}

// ─── TOTP replay, CSRF safe-method & resurrection races ─────────────────────

func TestTOTPCodeNotReusableWithinWindow(t *testing.T) {
	mgr, _, _, cookie := newTwoFATestEnv(t)
	r := mountRoutes(mgr)
	secret, _, _ := enrollAndVerifyTwoFA(t, r, cookie)

	code := totpNow(secret)
	wantCode(t, serveJSON(r, http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": code}, sessionCookieOpt(loginAliceTest(t, r))), http.StatusOK)
	w := serveJSON(r, http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": code}, sessionCookieOpt(loginAliceTest(t, r)))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("SECURITY: [totp-replay] used code re-verified on second session: got %d (%s), want 401", w.Code, w.Body.String())
	}
}

func TestBackupCodesRejectsGetRequests(t *testing.T) {
	mgr, _, _, cookie := newTwoFATestEnv(t)
	r := mountRoutes(mgr)
	_, _, cookie = enrollAndVerifyTwoFA(t, r, cookie)
	w := serveReq(r, http.MethodGet, "/auth/2fa/backup-codes", nil, sessionCookieOpt(cookie))
	if w.Code == http.StatusOK || strings.Contains(w.Body.String(), "backup_codes") {
		t.Fatalf("SECURITY: [csrf-safe-method] GET /auth/2fa/backup-codes regenerated codes (%d): %s", w.Code, w.Body.String())
	}
}

func newRacingDisableStore() (*hookTwoFAStore, *atomic.Bool) {
	st := newHookTwoFAStore()
	var fire atomic.Bool
	st.onSet = func(ctx context.Context, uid string, state *TwoFAState) error {
		if fire.CompareAndSwap(true, false) {
			if err := st.MemoryTwoFAStore.DeleteTwoFA(ctx, uid); err != nil {
				return err
			}
		}
		return st.MemoryTwoFAStore.SetTwoFA(ctx, uid, state)
	}
	st.onCAS = func(ctx context.Context, uid string, expect, next *TwoFAState) (bool, error) {
		if fire.CompareAndSwap(true, false) {
			if err := st.MemoryTwoFAStore.DeleteTwoFA(ctx, uid); err != nil {
				return false, err
			}
		}
		return st.MemoryTwoFAStore.CompareAndSwapTwoFA(ctx, uid, expect, next)
	}
	return st, &fire
}

func TestTwoFARegenerateDoesNotResurrect(t *testing.T) {
	wrapped, fire := newRacingDisableStore()
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionCookie, c.SessionTTL = "session_id", time.Hour }),
		rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{Store: wrapped})))
	u := rig.seedUser("alice@test.com", "testpass")
	cookie := rig.loginCookie("alice@test.com", "testpass").Value
	_, _, cookie = enrollAndVerifyTwoFA(t, rig.router, cookie)

	fire.Store(true)
	w := rig.do(http.MethodPost, "/auth/2fa/backup-codes", nil, sessionCookieOpt(cookie))
	got, err := wrapped.MemoryTwoFAStore.GetTwoFA(context.Background(), u.GetID())
	if err != nil {
		t.Fatalf("GetTwoFA: %v", err)
	}
	if got != nil && got.Enabled {
		t.Fatalf("SECURITY: [twofa-resurrect] backup-code regenerate resurrected Enabled 2FA row (status %d)", w.Code)
	}
}

type challengeOutcome struct {
	status   int
	verified bool
}

func newRendezvousTwoFAStore(inner *MemoryTwoFAStore) (*hookTwoFAStore, *rendezvous) {
	rv := &rendezvous{release: make(chan struct{})}
	store := &hookTwoFAStore{MemoryTwoFAStore: inner}
	store.onGet = func(ctx context.Context, uid string) (*TwoFAState, error) {
		st, err := store.MemoryTwoFAStore.GetTwoFA(ctx, uid)
		if err != nil {
			return nil, err
		}
		if err := rv.gate(ctx); err != nil {
			return nil, err
		}
		return st, nil
	}
	return store, rv
}

func postChallengeOutcome(r http.Handler, code, tok string) challengeOutcome {
	w := serveJSON(r, http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": code}, sessionCookieOpt(tok))
	var resp struct {
		Verified bool `json:"verified"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	return challengeOutcome{status: w.Code, verified: resp.Verified}
}

func countVerifiedSessions(mgr *AuthManager, uid string) int {
	sessions := mgr.SessionStore().(*MemorySessionStore)
	sessions.mu.RLock()
	defer sessions.mu.RUnlock()
	stored := 0
	for _, s := range sessions.sessions {
		if s.UserID == uid && s.TwoFactorVerified {
			stored++
		}
	}
	return stored
}

func TestTwoFAChallengeCodeSingleUseConcurrent(t *testing.T) {
	mgr, twofa, r := setupP17(t)
	store, rv := newRendezvousTwoFAStore(twofa.store.(*MemoryTwoFAStore))
	twofa.store = store

	tok1, tok2 := loginP17(t, r), loginP17(t, r)
	if tok1 == tok2 {
		t.Fatal("expected two distinct pending sessions")
	}
	state, err := store.MemoryTwoFAStore.GetTwoFA(context.Background(), "u-1")
	if err != nil || state == nil || !state.Enabled {
		t.Fatalf("seeded 2FA state missing: %+v %v", state, err)
	}
	code := totpNow(state.Secret)

	rv.armed.Store(true)
	outcomes := make(chan challengeOutcome, 2)
	for _, tok := range []string{tok1, tok2} {
		go func(tok string) { outcomes <- postChallengeOutcome(r, code, tok) }(tok)
	}
	got := []challengeOutcome{<-outcomes, <-outcomes}
	verified := 0
	for _, o := range got {
		if o.status == http.StatusOK && o.verified {
			verified++
		}
	}
	if verified != 1 {
		t.Errorf("concurrent TOTP verified %d sessions, want 1 (%+v)", verified, got)
	}
	if stored := countVerifiedSessions(mgr, "u-1"); stored != 1 {
		t.Errorf("SECURITY: concurrent TOTP left %d verified sessions, want 1 (%+v)", stored, got)
	}
}

func setupResurrectRace(t *testing.T, seed *TwoFAState) (*MemoryTwoFAStore, *atomic.Bool, *router.Router, string) {
	t.Helper()
	wrapped, fire := newRacingDisableStore()
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionCookie, c.SessionTTL = "session_id", time.Hour }),
		rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{Store: wrapped})))
	hash, _ := HashPassword("password123")
	user := &BasicUser{ID: "u-1", Email: "alice@example.com", Roles: []string{"user"}}
	rig.users.users["alice@example.com"] = &storeEntry{user: user, hash: hash}
	rig.users.byID[user.ID] = rig.users.users["alice@example.com"]
	if err := wrapped.MemoryTwoFAStore.SetTwoFA(context.Background(), user.ID, seed); err != nil {
		t.Fatal(err)
	}
	return wrapped.MemoryTwoFAStore, fire, rig.router, loginP17(t, rig.router)
}

func TestTwoFAEnrollNoResurrect(t *testing.T) {
	inner, fire, r, cookie := setupResurrectRace(t, &TwoFAState{Secret: GenerateSecret()})
	fire.Store(true)
	w := serveReq(r, http.MethodPost, "/auth/2fa/enroll", nil, sessionCookieOpt(cookie))
	if got, err := inner.GetTwoFA(context.Background(), "u-1"); err != nil || got != nil {
		t.Errorf("SECURITY: [twofa-resurrect] enroll resurrected deleted row: %+v err=%v status=%d", got, err, w.Code)
	}
}

func TestTwoFAVerifyNoResurrect(t *testing.T) {
	secret := GenerateSecret()
	inner, fire, r, cookie := setupResurrectRace(t, &TwoFAState{Secret: secret})
	fire.Store(true)
	w := serveJSON(r, http.MethodPost, "/auth/2fa/verify", map[string]string{"code": totpNow(secret)}, sessionCookieOpt(cookie))
	if got, err := inner.GetTwoFA(context.Background(), "u-1"); err != nil || (got != nil && got.Enabled) {
		t.Errorf("SECURITY: [twofa-resurrect] verify resurrected Enabled row: %+v err=%v status=%d", got, err, w.Code)
	}
}

func TestTwoFAChallengeNoResurrect(t *testing.T) {
	secret := GenerateSecret()
	inner, fire, r, cookie := setupResurrectRace(t, &TwoFAState{Enabled: true, Secret: secret, Verified: true})
	fire.Store(true)
	w := serveJSON(r, http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": totpNow(secret)}, sessionCookieOpt(cookie))
	if got, err := inner.GetTwoFA(context.Background(), "u-1"); err != nil || (got != nil && got.Enabled) {
		t.Errorf("SECURITY: [twofa-resurrect] challenge resurrected Enabled row: %+v err=%v status=%d", got, err, w.Code)
	}
}

// ─── At-rest sealing & EncryptionKey rotation ───────────────────────────────

func openSealedTwoFAStore(t *testing.T, db *sql.DB, table string, cfg EntityTwoFAStoreConfig) *EntityTwoFAStore {
	t.Helper()
	s, err := NewEntityTwoFAStore(db, table, cfg)
	if err != nil {
		t.Fatalf("NewEntityTwoFAStore: %v", err)
	}
	if err := s.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return s
}

func readRawSecret(t *testing.T, db *sql.DB, table, uid string) string {
	t.Helper()
	var raw sql.NullString
	if err := db.QueryRow("SELECT secret FROM "+table+" WHERE user_id = $1", uid).Scan(&raw); err != nil || !raw.Valid {
		t.Fatalf("raw secret read: valid=%v err=%v", raw.Valid, err)
	}
	return raw.String
}

func TestTwoFAStoreSealsSecretAtRest(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	s := openSealedTwoFAStore(t, db, "auth_twofa", EntityTwoFAStoreConfig{EncryptionKey: []byte("test-sealing-key-not-a-secret")})
	const secret = "JBSWY3DPEHPK3PXPSECRETSEED42"
	if err := s.SetTwoFA(ctx, "u-seal", &TwoFAState{Enabled: true, Verified: true, Secret: secret}); err != nil {
		t.Fatal(err)
	}
	stored := readRawSecret(t, db, s.table, "u-seal")
	if stored == secret || strings.Contains(stored, secret) || strings.Contains(secret, stored) {
		t.Errorf("SECURITY: [twofa-at-rest] secret stored unsealed: %q", stored)
	}
	if got, err := s.GetTwoFA(ctx, "u-seal"); err != nil || got == nil || got.Secret != secret {
		t.Fatalf("sealed round-trip = (%+v, %v)", got, err)
	}
}

func TestTwoFAStoreReadsLegacyPlaintext(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	s := openSealedTwoFAStore(t, db, "auth_twofa", EntityTwoFAStoreConfig{EncryptionKey: []byte("test-sealing-key-not-a-secret")})
	const secret = "JBSWY3DPEHPK3PXPLEGACYSEED7"
	if _, err := db.Exec("INSERT INTO "+s.table+" (user_id, enabled, secret, backup_codes, verified, last_used_step, version) VALUES ($1, 1, $2, '[]', 1, 0, 0)", "u-legacy", secret); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetTwoFA(ctx, "u-legacy")
	if err != nil || got == nil || got.Secret != secret || !got.Enabled {
		t.Fatalf("legacy read = (%+v, %v)", got, err)
	}
	if !ValidateTOTP(got.Secret, totpNow(secret), 30, 1) {
		t.Fatal("legacy secret failed TOTP validation")
	}
	if err := s.SetTwoFA(ctx, "u-legacy", got); err != nil {
		t.Fatal(err)
	}
	if raw := readRawSecret(t, db, s.table, "u-legacy"); raw == secret {
		t.Fatal("SECURITY: [twofa-at-rest] rewrite left plaintext secret in column")
	}
	if again, err := s.GetTwoFA(ctx, "u-legacy"); err != nil || again == nil || again.Secret != secret {
		t.Fatalf("re-sealed round-trip = (%+v, %v)", again, err)
	}
}

func TestTwoFARekeyNotServedAsSeed(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	s1 := openSealedTwoFAStore(t, db, "auth_twofa_rekey", EntityTwoFAStoreConfig{EncryptionKey: []byte("rotation-key-one")})
	const seed = "JBSWY3DPEHPK3PXPSECRETSEED42"
	if err := s1.SetTwoFA(ctx, "u-rekey", &TwoFAState{Enabled: true, Verified: true, Secret: seed}); err != nil {
		t.Fatal(err)
	}
	s2, err := NewEntityTwoFAStore(db, "auth_twofa_rekey", EntityTwoFAStoreConfig{EncryptionKey: []byte("rotation-key-two")})
	if err != nil {
		t.Fatal(err)
	}
	st, err := s2.GetTwoFA(ctx, "u-rekey")
	switch {
	case err != nil:
		if !strings.Contains(err.Error(), "EncryptionKey") {
			t.Errorf("rekey error does not name EncryptionKey: %v", err)
		}
	case st == nil:
		t.Error("SECURITY: [twofa-rekey] GetTwoFA returned (nil, nil) after rotation (silent 2FA downgrade)")
	case st.Secret == seed:
		t.Error("SECURITY: [twofa-rekey] GetTwoFA opened row without previous key")
	default:
		t.Errorf("SECURITY: [twofa-rekey] GetTwoFA served sealed ciphertext as seed: %q", st.Secret)
	}
}

func TestTwoFADrainResealsUnderCurrentKey(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	s1 := openSealedTwoFAStore(t, db, "auth_twofa_drain", EntityTwoFAStoreConfig{EncryptionKey: []byte("rotation-key-one")})
	const seed = "JBSWY3DPEHPK3PXDRAINSEED77"
	if err := s1.SetTwoFA(ctx, "u-drain", &TwoFAState{Enabled: true, Verified: true, Secret: seed}); err != nil {
		t.Fatal(err)
	}
	underK1 := readRawSecret(t, db, "auth_twofa_drain", "u-drain")

	s2, err := NewEntityTwoFAStore(db, "auth_twofa_drain", EntityTwoFAStoreConfig{
		EncryptionKey:          []byte("rotation-key-two"),
		PreviousEncryptionKeys: [][]byte{[]byte("rotation-key-one")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if st, err := s2.GetTwoFA(ctx, "u-drain"); err != nil || st == nil || st.Secret != seed {
		t.Fatalf("drain read = (%+v, %v), want %q", st, err, seed)
	}
	if underK2 := readRawSecret(t, db, "auth_twofa_drain", "u-drain"); underK2 == underK1 {
		t.Fatal("drain read did not re-seal row under current key")
	}
	s3, err := NewEntityTwoFAStore(db, "auth_twofa_drain", EntityTwoFAStoreConfig{EncryptionKey: []byte("rotation-key-two")})
	if err != nil {
		t.Fatal(err)
	}
	if st3, err := s3.GetTwoFA(ctx, "u-drain"); err != nil || st3 == nil || st3.Secret != seed {
		t.Fatalf("post-drain read without old key = (%+v, %v), want %q", st3, err, seed)
	}
}

// ─── Per-session challenge guess cap ────────────────────────────────────────

func wrongTOTPCode(valid map[string]bool, seed int) string {
	for i := seed; ; i++ {
		if c := fmt.Sprintf("%06d", i%1000000); !valid[c] {
			return c
		}
	}
}

func exhaustChallengeGuesses(t *testing.T, f *challengeFixture, pending string, valid map[string]bool) {
	t.Helper()
	checked := 0
	for h := 1; h <= 20; h++ {
		remote := fmt.Sprintf("[2001:db8:%x::1]:1111", h)
		for j := range 10 {
			w := f.post("/auth/2fa/challenge", fmt.Sprintf(`{"code":%q}`, wrongTOTPCode(valid, h*1000+j)), pending, remote)
			if strings.Contains(w.Body.String(), "invalid code") {
				checked++
			}
			if checked > 10 {
				t.Fatalf("%d wrong codes checked against one pending session, want <= 10", checked)
			}
		}
	}
}

func TestChallengeGuessesCappedPerSession(t *testing.T) {
	f := newChallengeFixture(t, TwoFAConfig{})
	pending := f.login()
	valid := map[string]bool{}
	step := uint64(time.Now().Unix() / 30)
	for _, s := range []uint64{step - 1, step, step + 1} {
		valid[GenerateTOTP(f.secret, s)] = true
	}
	exhaustChallengeGuesses(t, f, pending, valid)
	if _, err := f.mgr.SessionStore().Get(context.Background(), pending); err == nil {
		t.Fatal("pending session survived guessing run")
	}
	if w := f.post("/auth/2fa/challenge", fmt.Sprintf(`{"code":%q}`, f.backupCodes[0]), pending, "[2001:db8:ffff::1]:1111"); w.Code == http.StatusOK {
		t.Fatalf("revoked session stepped up: %d %s", w.Code, w.Body.String())
	}
	wantCode(t, f.post("/auth/2fa/challenge", fmt.Sprintf(`{"code":%q}`, f.backupCodes[1]), f.login(), "198.51.100.77:1"), http.StatusOK)
}

type sessionScopeFailingStore struct{ down atomic.Bool }

func (s *sessionScopeFailingStore) Allow(_ context.Context, key string, _ RateLimiterConfig) (bool, time.Duration, error) {
	if s.down.Load() && strings.HasPrefix(key, "twofa_session|") {
		return false, 0, errors.New("store unavailable")
	}
	return true, 0, nil
}

func TestChallengeStoreErrorKeepsSession(t *testing.T) {
	store := &sessionScopeFailingStore{}
	f := newChallengeFixture(t, TwoFAConfig{RateLimit: &RateLimiterConfig{Store: store}})
	pending := f.login()
	store.down.Store(true)
	wantCode(t, f.post("/auth/2fa/challenge", fmt.Sprintf(`{"code":%q}`, f.backupCodes[0]), pending, ""), http.StatusServiceUnavailable)
	if _, err := f.mgr.SessionStore().Get(context.Background(), pending); err != nil {
		t.Fatalf("store outage ended pending session: %v", err)
	}
	store.down.Store(false)
	wantCode(t, f.post("/auth/2fa/challenge", fmt.Sprintf(`{"code":%q}`, f.backupCodes[0]), pending, ""), http.StatusOK)
}

// ─── Cross-site CSRF posture of 2FA routes ──────────────────────────────────

func postTwoFAOrigin(r http.Handler, path, session, origin, secFetchSite string) *httptest.ResponseRecorder {
	return serveReq(r, http.MethodPost, path, nil,
		sessionCookieOpt(session),
		withReqHeader("Sec-Fetch-Mode", "navigate"),
		withOrigin(origin),
		withReqHeader("Sec-Fetch-Site", secFetchSite),
	)
}

func mustGetTwoFAState(t *testing.T, twofa *TwoFAPlugin, uid string) *TwoFAState {
	t.Helper()
	st, err := twofa.store.GetTwoFA(context.Background(), uid)
	if err != nil {
		t.Fatalf("GetTwoFA: %v", err)
	}
	return st
}

func TestTwoFARoutesRejectCrossSite(t *testing.T) {
	_, twofa, r := setupP17(t)
	session := loginP17(t, r)
	code := totpNow(mustGetTwoFAState(t, twofa, "u-1").Secret)

	forged := serveForm(r, "/auth/2fa/challenge", url.Values{"code": {code}},
		withOrigin("https://evil.example"), withReqHeader("Sec-Fetch-Site", "cross-site"), sessionCookieOpt(session))
	wantCode(t, forged, http.StatusForbidden)

	stepped := serveJSON(r, http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": code}, sessionCookieOpt(session))
	wantCode(t, stepped, http.StatusOK)
	session = steppedUpSessionCookie(t, stepped, "session_id", session)

	before := mustGetTwoFAState(t, twofa, "u-1")
	for _, path := range []string{"/auth/2fa/backup-codes", "/auth/2fa/disable"} {
		wantCode(t, postTwoFAOrigin(r, path, session, "https://evil.example", "cross-site"), http.StatusForbidden)
	}
	if after := mustGetTwoFAState(t, twofa, "u-1"); after == nil || !after.Enabled || !slices.Equal(after.BackupCodes, before.BackupCodes) {
		t.Fatalf("SECURITY: cross-site POST changed factor: %+v", after)
	}
	wantCode(t, postTwoFAOrigin(r, "/auth/2fa/backup-codes", session, "http://example.com", "same-origin"), http.StatusOK)
	wantCode(t, postTwoFAOrigin(r, "/auth/2fa/disable", session, "http://example.com", "same-origin"), http.StatusOK)

	wantCode(t, postTwoFAOrigin(r, "/auth/2fa/enroll", session, "https://evil.example", "cross-site"), http.StatusForbidden)
	if st := mustGetTwoFAState(t, twofa, "u-1"); st != nil {
		t.Fatalf("SECURITY: cross-site enroll stored secret: %+v", st)
	}
	wantCode(t, postTwoFAOrigin(r, "/auth/2fa/enroll", session, "http://example.com", "same-origin"), http.StatusOK)
}

// ─── Fail-closed login & MintSession rollback ───────────────────────────────

// baseOnlySessionStore implements bare SessionStore without SessionPendingMarker.
type baseOnlySessionStore struct {
	inner   *MemorySessionStore
	mu      sync.Mutex
	created []string
}

func (s *baseOnlySessionStore) Create(ctx context.Context, userID string, ttl time.Duration) (*Session, error) {
	sess, err := s.inner.Create(ctx, userID, ttl)
	if err == nil {
		s.mu.Lock()
		s.created = append(s.created, sess.Token)
		s.mu.Unlock()
	}
	return sess, err
}
func (s *baseOnlySessionStore) Get(ctx context.Context, token string) (*Session, error) {
	return s.inner.Get(ctx, token)
}
func (s *baseOnlySessionStore) Delete(ctx context.Context, token string) error {
	return s.inner.Delete(ctx, token)
}
func (s *baseOnlySessionStore) Cleanup(ctx context.Context) (int, error) { return s.inner.Cleanup(ctx) }
func (s *baseOnlySessionStore) lastCreated() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.created) == 0 {
		return ""
	}
	return s.created[len(s.created)-1]
}

func setupFailClosed(t *testing.T, store SessionStore, extra ...AuthPlugin) *router.Router {
	t.Helper()
	plugins := append([]AuthPlugin{NewCorePlugin().WithTwoFactorURL("/login/2fa")}, extra...)
	rig := newAuthRig(t, rigProd(), rigSessionStore(store), rigConfig(func(c *AuthConfig) {
		c.SessionTTL, c.SessionCookie = time.Hour, "session_id"
	}), rigPlugins(plugins...))
	hash, _ := HashPassword("password123")
	user := &BasicUser{ID: "u-1", Email: "alice@example.com", Roles: []string{"user"}}
	rig.users.users["alice@example.com"] = &storeEntry{user: user, hash: hash}
	rig.users.byID[user.ID] = rig.users.users["alice@example.com"]
	return rig.router
}

func assertLoginFailsClosed(t *testing.T, r http.Handler) {
	t.Helper()
	w := serveJSON(r, http.MethodPost, "/auth/login", map[string]string{"email": "alice@example.com", "password": "password123"})
	if w.Code == http.StatusOK {
		t.Fatalf("login must fail closed; got 200 (body=%s)", w.Body.String())
	}
	if c := findCookie(w, "session_id"); c != nil && c.Value != "" {
		if me := serveReq(r, http.MethodGet, "/auth/me", nil, withCookie(c)); me.Code == http.StatusOK {
			t.Fatalf("session minted despite fail-closed condition passed /auth/me: %s", me.Body.String())
		}
	}
}

func TestTwoFAFailClosed_NoPendingMarker(t *testing.T) {
	twofa := NewTwoFAPlugin(TwoFAConfig{})
	r := setupFailClosed(t, &baseOnlySessionStore{inner: NewMemorySessionStore()}, twofa)
	if err := twofa.store.SetTwoFA(context.Background(), "u-1", &TwoFAState{Enabled: true, Secret: GenerateSecret(), Verified: true}); err != nil {
		t.Fatal(err)
	}
	assertLoginFailsClosed(t, r)
}

func TestPendingTwoFA_NoJWTIssued(t *testing.T) {
	_, _, r := setupP17(t)
	w := serveJSON(r, http.MethodPost, "/auth/login", map[string]string{"email": "alice@example.com", "password": "password123"})
	wantCode(t, w, http.StatusOK)
	resp := decodeJSONMap(t, w)
	if _, ok := resp["token"]; ok {
		t.Fatalf("pending-2FA login returned a JWT: %s", w.Body.String())
	}
	if resp["two_factor_required"] != true {
		t.Fatalf("pending-2FA login missing two_factor_required: %s", w.Body.String())
	}
}

func TestTwoFAFailClosed_CheckerError(t *testing.T) {
	assertLoginFailsClosed(t, setupFailClosed(t, NewMemorySessionStore(), errorCheckerPlugin{}))
}

func newTrackedHookSessions(failMark error) (*hookSessionStore, func() string) {
	st := newHookSessionStore()
	var mu sync.Mutex
	var last string
	st.onCreate = func(ctx context.Context, uid string, ttl time.Duration) (*Session, error) {
		sess, err := st.MemorySessionStore.Create(ctx, uid, ttl)
		if err == nil {
			mu.Lock()
			last = sess.Token
			mu.Unlock()
		}
		return sess, err
	}
	if failMark != nil {
		st.onMarkPending = func(context.Context, string) error { return failMark }
	}
	return st, func() string {
		mu.Lock()
		defer mu.Unlock()
		return last
	}
}

func assertMintRollback(t *testing.T, store SessionStore, checker AuthPlugin, lastCreated func() string) {
	t.Helper()
	rig := newAuthRig(t, rigProd(), rigSessionStore(store), rigConfig(func(c *AuthConfig) {
		c.SessionTTL, c.SessionCookie = time.Hour, "session_id"
	}), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), checker))
	sess, _, err := rig.mgr.MintSession(context.Background(), "u-1", time.Hour)
	if err == nil || sess != nil || !errors.Is(err, ErrTwoFactorEnforcement) {
		t.Fatalf("MintSession = (%+v, %v), want (nil, ErrTwoFactorEnforcement)", sess, err)
	}
	tok := lastCreated()
	if tok == "" {
		t.Fatal("probe saw no Create")
	}
	if _, gerr := store.Get(context.Background(), tok); !errors.Is(gerr, ErrSessionNotFound) {
		t.Errorf("SECURITY: [mint-rollback] failed mint left live session in store (Get err=%v)", gerr)
	}
}

func TestMintSessionRollbackOn2FAFailure(t *testing.T) {
	t.Run("checker error", func(t *testing.T) {
		st, last := newTrackedHookSessions(nil)
		assertMintRollback(t, st, errorCheckerPlugin{}, last)
	})
	t.Run("store lacks marker", func(t *testing.T) {
		st := &baseOnlySessionStore{inner: NewMemorySessionStore()}
		assertMintRollback(t, st, enrolledCheckerPlugin{}, st.lastCreated)
	})
	t.Run("mark call fails", func(t *testing.T) {
		st, last := newTrackedHookSessions(errors.New("mark pending failed"))
		assertMintRollback(t, st, enrolledCheckerPlugin{}, last)
	})
	t.Run("mark succeeds", func(t *testing.T) {
		st, _ := newTrackedHookSessions(nil)
		rig := newAuthRig(t, rigProd(), rigSessionStore(st), rigConfig(func(c *AuthConfig) {
			c.SessionTTL, c.SessionCookie = time.Hour, "session_id"
		}), rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), enrolledCheckerPlugin{}))
		sess, pending, err := rig.mgr.MintSession(context.Background(), "u-1", time.Hour)
		if err != nil || sess == nil || !pending {
			t.Fatalf("happy mint = (%+v, pending=%v, err=%v)", sess, pending, err)
		}
		if got, err := st.Get(context.Background(), sess.Token); err != nil || !got.PendingTwoFactor {
			t.Fatalf("happy mint session in store = (%+v, %v), want PendingTwoFactor=true", got, err)
		}
	})
}

// ─── Pending-2FA gates & login-path enforcement ─────────────────────────────

func assertPendingMutationRejected(t *testing.T, path, body string) {
	t.Helper()
	_, twofa, r := setupP17(t)
	tok := loginP17(t, r)
	before := mustGetTwoFAState(t, twofa, "u-1")
	if before == nil || !before.Enabled {
		t.Fatal("precondition: 2FA must be enabled")
	}
	var opts []reqOption
	if body != "" {
		opts = append(opts, withContentType("application/json"))
	}
	opts = append(opts, sessionCookieOpt(tok))
	w := serveReq(r, http.MethodPost, path, strings.NewReader(body), opts...)
	if w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized {
		t.Fatalf("%s with pending session = %d, want 401/403 (body=%s)", path, w.Code, w.Body.String())
	}
	after := mustGetTwoFAState(t, twofa, "u-1")
	if after == nil || !after.Enabled || after.Secret != before.Secret {
		t.Fatalf("%s: pending session mutated live 2FA", path)
	}
	if strings.Contains(w.Body.String(), "backup_codes") {
		t.Fatalf("%s: pending session received backup codes", path)
	}
}

func TestPendingTwoFA_MutationEndpointsRejected(t *testing.T) {
	for _, tc := range []struct{ name, path, body string }{
		{"disable", "/auth/2fa/disable", ""},
		{"enroll", "/auth/2fa/enroll", ""},
		{"verify", "/auth/2fa/verify", `{"code":"000000"}`},
		{"backup-codes", "/auth/2fa/backup-codes", ""},
	} {
		t.Run(tc.name, func(t *testing.T) { assertPendingMutationRejected(t, tc.path, tc.body) })
	}
}

func assertLoginPathMintsPending(t *testing.T, name string, loginFn func(*testing.T, *MagicLinkPlugin, *router.Router) string) {
	t.Helper()
	mgr, twofa, magic, r := setupP17WithMagicLink(t)
	tok := loginFn(t, magic, r)
	sess, err := mgr.SessionStore().Get(context.Background(), tok)
	if err != nil || sess == nil || !sess.PendingTwoFactor {
		t.Fatalf("SECURITY: [authz] %s login did not mint PendingTwoFactor session: %+v err=%v", name, sess, err)
	}
	before := mustGetTwoFAState(t, twofa, "u-1")
	w := serveReq(r, http.MethodPost, "/auth/2fa/disable", nil, sessionCookieOpt(tok))
	if after := mustGetTwoFAState(t, twofa, "u-1"); after == nil || !after.Enabled || after.Secret != before.Secret {
		t.Errorf("SECURITY: [authz] %s-minted session disabled 2FA (status %d)", name, w.Code)
	}
}

func TestTwoFA_EveryLoginPathMintsPending(t *testing.T) {
	t.Run("password", func(t *testing.T) {
		assertLoginPathMintsPending(t, "password", func(t *testing.T, _ *MagicLinkPlugin, r *router.Router) string {
			return loginP17(t, r)
		})
	})
	t.Run("magic-link", func(t *testing.T) {
		assertLoginPathMintsPending(t, "magic-link", func(t *testing.T, magic *MagicLinkPlugin, r *router.Router) string {
			tok := mintMagicToken(t, magic.tokenStore, "alice@example.com", time.Hour)
			return mustCookie(t, confirmMagic(r, tok), "session_id").Value
		})
	})
}

func TestTwoFA_StepUpNeedsVerifiedFlag(t *testing.T) {
	mgr, twofa, _, r := setupP17WithMagicLink(t)
	sess, err := mgr.SessionStore().Create(context.Background(), "u-1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/auth/2fa/disable", "/auth/2fa/enroll"} {
		before := mustGetTwoFAState(t, twofa, "u-1")
		if w := serveReq(r, http.MethodPost, path, nil, sessionCookieOpt(sess.Token)); w.Code == http.StatusOK {
			t.Errorf("SECURITY: [authz] %s accepted session with TwoFactorVerified=false", path)
		}
		if after := mustGetTwoFAState(t, twofa, "u-1"); after == nil || !after.Enabled || after.Secret != before.Secret {
			t.Errorf("SECURITY: [authz] %s mutated live 2FA from unverified session", path)
		}
	}
}

func TestSendVerificationNeedsStepUp(t *testing.T) {
	_, _, _, r := setupP17WithMagicLink(t)
	if w := serveReq(r, http.MethodPost, "/auth/send-verification", nil, sessionCookieOpt(loginP17(t, r))); w.Code == http.StatusOK {
		t.Errorf("SECURITY: [dos] /auth/send-verification accepted pending-2FA session")
	}
}

func TestMagicLinkVerifyNeedsConfirmation(t *testing.T) {
	_, _, magic, r := setupP17WithMagicLink(t)
	tok := mintMagicToken(t, magic.tokenStore, "victim@example.com", time.Hour)
	gw := serveReq(r, http.MethodGet, "/auth/magic-link/verify?token="+tok, nil)
	if mintedSession(gw) != "" {
		t.Error("SECURITY: [csrf] GET on magic link minted a session outright")
	}
	wantCode(t, gw, http.StatusOK)
	body := gw.Body.String()
	if !strings.Contains(body, "victim@example.com") || !strings.Contains(body, tok) {
		t.Errorf("confirmation page missing address or token: %s", body)
	}
	if pw := confirmMagic(r, tok); mintedSession(pw) == "" {
		t.Fatalf("confirming sign-in minted no session: %d %s", pw.Code, pw.Body.String())
	}
}

func TestMagicLinkConfirmRejectsCrossSite(t *testing.T) {
	_, _, magic, r := setupP17WithMagicLink(t)
	tok := mintMagicToken(t, magic.tokenStore, "victim@example.com", time.Hour)
	pw := serveForm(r, "/auth/magic-link/verify", url.Values{"token": {tok}}, withReqHeader("Sec-Fetch-Site", "cross-site"))
	if mintedSession(pw) != "" {
		t.Error("SECURITY: [csrf] cross-site POST redeemed magic link")
	}
}

type toggleErrTwoFAStore struct {
	TwoFAStore
	failing atomic.Bool
	err     error
}

func (e *toggleErrTwoFAStore) GetTwoFA(ctx context.Context, uid string) (*TwoFAState, error) {
	if e.failing.Load() {
		return nil, e.err
	}
	return e.TwoFAStore.GetTwoFA(ctx, uid)
}

func TestEmailVerification_RequiresSteppedUpSessionOn2FAAccount(t *testing.T) {
	mgr, twofa, _, r := setupP17WithMagicLink(t)
	ctx := context.Background()

	preEnroll, err := mgr.SessionStore().Create(ctx, "u-1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	stepped, err := mgr.SessionStore().Create(ctx, "u-1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SessionStore().(SessionTwoFAMarker).MarkTwoFactorVerified(ctx, stepped.Token); err != nil {
		t.Fatal(err)
	}

	evPlugin, err := PluginAs[*EmailVerificationPlugin](mgr, "email-verification")
	if err != nil {
		t.Fatal(err)
	}
	rawTok, err := createPurposeToken(ctx, evPlugin.store, purposeVerify, "u-1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	signedTok := evPlugin.linkToken(rawTok, "alice@example.com")

	sendReq := func(cookie string) *httptest.ResponseRecorder {
		return serveReq(r, http.MethodPost, "/auth/send-verification", nil, withReqHeader("Sec-Fetch-Site", "same-origin"), sessionCookieOpt(cookie))
	}
	verifyReq := func(cookie string) *httptest.ResponseRecorder {
		return serveReq(r, http.MethodGet, "/auth/verify-email?token="+url.QueryEscape(signedTok), nil, withReqHeader("Sec-Fetch-Site", "same-origin"), sessionCookieOpt(cookie)) // not-a-secret: test fixture
	}

	wantCode(t, sendReq(preEnroll.Token), http.StatusForbidden)
	wantCode(t, verifyReq(preEnroll.Token), http.StatusForbidden)

	errStore := &toggleErrTwoFAStore{TwoFAStore: twofa.store, err: errors.New("2fa store down")}
	errStore.failing.Store(true)
	twofa.store = errStore
	wantCode(t, sendReq(preEnroll.Token), http.StatusInternalServerError)
	wantCode(t, verifyReq(preEnroll.Token), http.StatusInternalServerError)
	errStore.failing.Store(false)

	wantCode(t, sendReq(stepped.Token), http.StatusOK)
	wantCode(t, verifyReq(stepped.Token), http.StatusOK)
}

// ─── Principal binding & pending session cleanup ────────────────────────────

func TestRequireTwoFASplitCookiesRefused(t *testing.T) {
	g := newTwoFASplitRig(t)
	T, _, _ := g.login("victim")
	T2, _, _ := g.login("victim")
	_, T2 = g.enroll(T2)

	A0, _, _ := g.login("attacker")
	secret, _ := g.enroll(A0)
	P, _, p1 := g.login("attacker")
	V, _, p2 := g.login("attacker")
	if !p1 || !p2 {
		t.Fatalf("expected pending sessions: %v %v", p1, p2)
	}
	w := g.do(http.MethodPost, "/auth/2fa/challenge", fmt.Sprintf(`{"code":%q}`, totpNow(secret)), "", V)
	wantCode(t, w, http.StatusOK)
	V = steppedUpSessionCookie(t, w, "session_id", V)
	wantCode(t, g.do(http.MethodPost, "/auth/2fa/disable", "", "", V), http.StatusOK)

	g.ran = ""
	if w := g.do(http.MethodGet, "/protected", "", "", P, T); w.Code == http.StatusOK || g.ran == g.victim.GetID() {
		t.Fatalf("[P, T] ran step-up route as victim: %d ran=%s", w.Code, g.ran)
	}
	wantCode(t, g.do(http.MethodGet, "/protected", "", "", T2), http.StatusOK)
}

func TestRequireTwoFAJWTPlusOtherCookie(t *testing.T) {
	g := newTwoFASplitRig(t)
	_, victimJWT, _ := g.login("victim")
	T2, _, _ := g.login("victim")
	_, T2 = g.enroll(T2)
	A, _, _ := g.login("attacker")

	g.ran = ""
	if w := g.do(http.MethodGet, "/protected-jwt", "", victimJWT, A); w.Code == http.StatusOK || g.ran == g.victim.GetID() {
		t.Fatalf("victim JWT + unenrolled attacker cookie passed: %d ran=%s", w.Code, g.ran)
	}
	_, A = g.enroll(A)
	g.ran = ""
	if w := g.do(http.MethodGet, "/protected-jwt", "", victimJWT, A); w.Code == http.StatusOK || g.ran == g.victim.GetID() {
		t.Fatalf("victim JWT + verified attacker cookie passed: %d ran=%s", w.Code, g.ran)
	}
	if w := g.do(http.MethodGet, "/protected-jwt", "", victimJWT); w.Code == http.StatusOK {
		t.Fatalf("bare JWT passed step-up: %d", w.Code)
	}
	wantCode(t, g.do(http.MethodGet, "/protected-jwt", "", victimJWT, T2), http.StatusOK)
}

func TestTwoFADisableBoundToPrincipal(t *testing.T) {
	g := newTwoFASplitRig(t)
	_, attackerJWT, _ := g.login("attacker")
	T2, _, _ := g.login("victim")
	_, T2 = g.enroll(T2)

	w := serveReq(RequireAuth(g.mgr.JWT())(g.r), http.MethodPost, "/auth/2fa/disable", nil, withBearer(attackerJWT), sessionCookieOpt(T2))
	if w.Code == http.StatusOK {
		t.Fatalf("disable acted on victim cookie under attacker principal: %d", w.Code)
	}
	if on, err := g.twofa.HasTwoFactorEnabled(context.Background(), g.victim.GetID()); err != nil || !on {
		t.Fatalf("victim 2FA turned off: on=%v err=%v", on, err)
	}
}

func TestAccountsBoundToPrincipal(t *testing.T) {
	g := newTwoFASplitRig(t)
	_, attackerJWT, _ := g.login("attacker")
	V, _, _ := g.login("victim")
	wantCode(t, serveReq(RequireAuth(g.mgr.JWT())(g.r), http.MethodGet, "/auth/accounts", nil, withBearer(attackerJWT), sessionCookieOpt(V)), http.StatusUnauthorized)
}

func TestTwoFADisableDropsPendingSessions(t *testing.T) {
	g := newTwoFASplitRig(t)
	A0, _, _ := g.login("attacker")
	_, A0 = g.enroll(A0)
	P, _, pending := g.login("attacker")
	if !pending {
		t.Fatal("expected pending session")
	}
	wantCode(t, g.do(http.MethodPost, "/auth/2fa/disable", "", "", A0), http.StatusOK)
	if _, err := g.mgr.SessionStore().Get(context.Background(), P); err == nil {
		t.Fatal("pending session survived disable")
	}
	if _, err := g.mgr.SessionStore().Get(context.Background(), A0); err != nil {
		t.Fatalf("disabling session was dropped: %v", err)
	}
}

func TestEntityStoreDeletesOnlyPending(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	store := NewEntitySessionStore(db, "sessions")
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	full, err := store.Create(ctx, "u1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := store.Create(ctx, "u1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.Create(ctx, "u2", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{pending.Token, other.Token} {
		if err := store.MarkPendingTwoFactor(ctx, tok); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := store.DeletePendingByUser(ctx, "u1"); err != nil || n != 1 {
		t.Fatalf("DeletePendingByUser = (%d, %v), want 1", n, err)
	}
	if _, err := store.Get(ctx, pending.Token); err == nil {
		t.Fatal("u1 pending session survived")
	}
	if _, err := store.Get(ctx, full.Token); err != nil {
		t.Fatalf("u1 full session dropped: %v", err)
	}
	if _, err := store.Get(ctx, other.Token); err != nil {
		t.Fatalf("u2 pending session dropped: %v", err)
	}
}

// ─── Backup-code regeneration concurrency races ─────────────────────────────

type regenRaceStore struct {
	TwoFAStore
	mu            sync.Mutex
	onGet, onSwap func()
	getAt, gets   int
}

const handlerRead = 2

func (s *regenRaceStore) take(h *func()) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	run := *h
	*h = nil
	return run
}

func (s *regenRaceStore) GetTwoFA(ctx context.Context, userID string) (*TwoFAState, error) {
	st, err := s.TwoFAStore.GetTwoFA(ctx, userID)
	s.mu.Lock()
	s.gets++
	fire := s.gets == s.getAt
	s.mu.Unlock()
	if fire {
		if run := s.take(&s.onGet); run != nil {
			run()
		}
	}
	return st, err
}

func (s *regenRaceStore) CompareAndSwapTwoFA(ctx context.Context, userID string, expect, next *TwoFAState) (bool, error) {
	if run := s.take(&s.onSwap); run != nil {
		run()
	}
	return s.TwoFAStore.(TwoFAStateSwapper).CompareAndSwapTwoFA(ctx, userID, expect, next)
}

func (s *regenRaceStore) EnsureSchema(ctx context.Context) error {
	if se, ok := s.TwoFAStore.(interface{ EnsureSchema(context.Context) error }); ok {
		return se.EnsureSchema(ctx)
	}
	return nil
}

func (s *regenRaceStore) afterHandlerRead(hook func()) {
	s.onGet, s.gets, s.getAt = hook, 0, handlerRead
}
func (s *regenRaceStore) beforeSwap(hook func()) { s.onSwap = hook }

func (s *regenRaceStore) mustHaveFired(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.onGet != nil || s.onSwap != nil {
		t.Fatal("staged interleaving never ran")
	}
}

type regenRig struct {
	t      *testing.T
	r      *router.Router
	inner  TwoFAStore
	store  *regenRaceStore
	uid    string
	secret string
	main   string
}

func newRegenRig(t *testing.T, inner TwoFAStore) *regenRig {
	t.Helper()
	store := &regenRaceStore{TwoFAStore: inner}
	rig := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) { c.SessionCookie, c.SessionTTL = "session_id", time.Hour }),
		rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{Store: store})))
	u := rig.seedUser("alice@test.com", "testpass")
	main := rig.loginCookie("alice@test.com", "testpass").Value
	secret, _, main := enrollAndVerifyTwoFA(t, rig.router, main)
	return &regenRig{t: t, r: rig.router, inner: inner, store: store, uid: u.GetID(), secret: secret, main: main}
}

func (g *regenRig) post(path, body, cookie string) *httptest.ResponseRecorder {
	var opts []reqOption
	if body != "" {
		opts = append(opts, withContentType("application/json"))
	}
	return serveReq(g.r, http.MethodPost, path, strings.NewReader(body), append(opts, sessionCookieOpt(cookie))...)
}

func (g *regenRig) challenge(cookie, code string) int {
	return g.post("/auth/2fa/challenge", fmt.Sprintf(`{"code":%q}`, code), cookie).Code
}

func (g *regenRig) state() *TwoFAState {
	g.t.Helper()
	st, err := g.inner.GetTwoFA(context.Background(), g.uid)
	if err != nil {
		g.t.Fatal(err)
	}
	return st
}

func regenStores() map[string]func(t *testing.T) TwoFAStore {
	return map[string]func(t *testing.T) TwoFAStore{
		"memory": func(*testing.T) TwoFAStore { return NewMemoryTwoFAStore() },
		"sql": func(t *testing.T) TwoFAStore {
			s, err := NewEntityTwoFAStore(sqltest.OpenMemory(t), "auth_twofa", testTwoFAStoreConfig())
			if err != nil {
				t.Fatal(err)
			}
			return s
		},
		"postgres": func(t *testing.T) TwoFAStore {
			s, err := NewEntityTwoFAStore(openPGForBattery(t), "auth_twofa", testTwoFAStoreConfig())
			if err != nil {
				t.Fatal(err)
			}
			return s
		},
	}
}

func regenAcrossChallenge(t *testing.T, inner TwoFAStore, stage func(*regenRaceStore, func())) {
	g := newRegenRig(t, inner)
	first, second := loginAliceTest(t, g.r), loginAliceTest(t, g.r)
	code := totpNow(g.secret)
	stage(g.store, func() {
		if got := g.challenge(first, code); got != http.StatusOK {
			t.Errorf("first challenge = %d, want 200", got)
		}
	})
	w := g.post("/auth/2fa/backup-codes", "", g.main)
	g.store.mustHaveFired(t)
	wantCode(t, w, http.StatusOK)
	if st := g.state(); st == nil || st.LastUsedStep == 0 {
		t.Fatal("regeneration rolled back consumed TOTP step")
	}
	if got := g.challenge(second, code); got == http.StatusOK {
		t.Fatal("one TOTP code stepped up a second session after regeneration")
	}
	resp := decodeJSON[struct {
		Codes []string `json:"backup_codes"`
	}](t, w)
	if len(resp.Codes) == 0 || g.challenge(second, resp.Codes[0]) != http.StatusOK {
		t.Fatalf("regenerated backup code failed: %s", w.Body.String())
	}
}

func regenAcrossDisable(t *testing.T, inner TwoFAStore) {
	g := newRegenRig(t, inner)
	g.store.afterHandlerRead(func() { wantCode(t, g.post("/auth/2fa/disable", "", g.main), http.StatusOK) })
	w := g.post("/auth/2fa/backup-codes", "", g.main)
	g.store.mustHaveFired(t)
	if st := g.state(); st != nil || w.Code == http.StatusOK {
		t.Fatalf("regeneration resurrected disabled factor: status=%d state=%+v", w.Code, st)
	}
}

func regenAcrossReenroll(t *testing.T, inner TwoFAStore) {
	g := newRegenRig(t, inner)
	g.store.afterHandlerRead(func() {
		wantCode(t, g.post("/auth/2fa/disable", "", g.main), http.StatusOK)
		wantCode(t, g.post("/auth/2fa/enroll", "", g.main), http.StatusOK)
	})
	w := g.post("/auth/2fa/backup-codes", "", g.main)
	g.store.mustHaveFired(t)
	if st := g.state(); w.Code == http.StatusOK || st == nil || st.Enabled || len(st.BackupCodes) != 0 {
		t.Fatalf("old regen mutated pending re-enrollment: status=%d state=%+v", w.Code, st)
	}
}

func TestBackupRegenKeepsConcurrentState(t *testing.T) {
	stagings := []struct {
		at    string
		stage func(*regenRaceStore, func())
	}{
		{"after the read", (*regenRaceStore).afterHandlerRead},
		{"before the write", (*regenRaceStore).beforeSwap},
	}
	for name, mk := range regenStores() {
		for _, st := range stagings {
			t.Run(name+"/challenge "+st.at, func(t *testing.T) { regenAcrossChallenge(t, mk(t), st.stage) })
		}
		t.Run(name+"/disable after the read", func(t *testing.T) { regenAcrossDisable(t, mk(t)) })
		t.Run(name+"/re-enroll after the read", func(t *testing.T) { regenAcrossReenroll(t, mk(t)) })
	}
}

// ─── Session rotation on 2FA challenge step-up ──────────────────────────────

func assertChallengeRotatesSession(t *testing.T, f *challengeFixture, code string) {
	t.Helper()
	planted := f.login()
	ctx := context.Background()
	w := f.post("/auth/2fa/challenge", fmt.Sprintf(`{"code":%q}`, code), planted, "")
	wantCode(t, w, http.StatusOK)
	fresh := steppedUpSessionCookie(t, w, "session_id", planted)

	if s, err := f.mgr.SessionStore().Get(ctx, planted); err == nil && s != nil {
		t.Errorf("SECURITY: pre-challenge token survived step-up (verified=%v)", s.TwoFactorVerified)
	}
	if s, err := f.mgr.SessionStore().Get(ctx, fresh); err != nil || s == nil || !s.TwoFactorVerified || s.PendingTwoFactor {
		t.Fatalf("fresh session not stepped up: %+v err=%v", s, err)
	}
	if w.Header().Get("Cache-Control") == "" {
		t.Error("challenge response setting session cookie lacks Cache-Control")
	}
}

func TestTwoFAChallengeRotatesTheSession(t *testing.T) {
	t.Run("backup=false", func(t *testing.T) {
		f := newChallengeFixture(t, TwoFAConfig{})
		assertChallengeRotatesSession(t, f, totpNow(f.secret))
	})
	t.Run("backup=true", func(t *testing.T) {
		f := newChallengeFixture(t, TwoFAConfig{})
		assertChallengeRotatesSession(t, f, f.backupCodes[0])
	})
}

func TestTwoFAChallengeRefusesWhenJudgedSessionVanished(t *testing.T) {
	f := newChallengeFixture(t, TwoFAConfig{})
	victim := f.login()
	var fresh string
	store := &hookSessionStore{MemorySessionStore: f.mgr.SessionStore().(*MemorySessionStore)}
	store.onMarkTwoFA = func(ctx context.Context, tok string) error {
		fresh = tok
		_ = store.MemorySessionStore.Delete(ctx, victim)
		return store.MemorySessionStore.MarkTwoFactorVerified(ctx, tok)
	}
	f.mgr.mu.Lock()
	f.mgr.sessionStore = store
	f.mgr.mu.Unlock()

	if w := f.post("/auth/2fa/challenge", fmt.Sprintf(`{"code":%q}`, totpNow(f.secret)), victim, ""); w.Code == http.StatusOK {
		t.Fatal("challenge answered 200 although its session was deleted mid-request")
	}
	if fresh == "" {
		t.Fatal("setup: no fresh session was minted")
	}
	if got, err := store.MemorySessionStore.Get(context.Background(), fresh); err == nil && got != nil {
		t.Error("SECURITY: fresh session outlived deletion of replaced session")
	}
}

func TestTwoFAVerifyRotatesTheSession(t *testing.T) {
	mgr, _, _, preVerify := newTwoFATestEnv(t)
	r := mountRoutes(mgr)

	secret, _ := enrollTwoFA(t, r, preVerify)
	vw := serveJSON(r, http.MethodPost, "/auth/2fa/verify", map[string]string{"code": totpNow(secret)}, sessionCookieOpt(preVerify))
	wantCode(t, vw, http.StatusOK)

	fresh := steppedUpSessionCookie(t, vw, "session_id", preVerify)
	ctx := context.Background()
	if s, err := mgr.SessionStore().Get(ctx, preVerify); err == nil && s != nil {
		t.Errorf("SECURITY: pre-verify session survived /auth/2fa/verify (verified=%v)", s.TwoFactorVerified)
	}
	s, err := mgr.SessionStore().Get(ctx, fresh)
	if err != nil || s == nil || !s.TwoFactorVerified || s.PendingTwoFactor {
		t.Fatalf("rotated verify session not stepped up: %+v err=%v", s, err)
	}
	if cc := vw.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("verify response Cache-Control = %q, want no-store", cc)
	}
}
