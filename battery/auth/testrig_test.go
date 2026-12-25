package auth

import (
	"bytes"
	"context"
	"encoding/json"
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
