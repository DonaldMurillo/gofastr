// Package webhookapi serves self-service webhook routes: a signed-in user
// lists, creates, changes, tests and deletes their own webhooks, and reads
// and replays their deliveries. It needs a webhook.Manager with
// Options.Scoped.
package webhookapi

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/webhook"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// Event is one entry of the catalog users may subscribe to.
type Event struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// Action is what a request does, for Config.Authorize.
type Action string

const (
	// ActionRead lists or reads webhooks, deliveries and the catalog.
	ActionRead Action = "read"
	// ActionWrite creates, changes, deletes, tests, rotates or replays.
	ActionWrite Action = "write"
)

// Request is what Config.Authorize is asked about.
type Request struct {
	Action Action
	// Scope is the webhooks the request reaches: the caller's own, or with
	// Tenant set and Owner empty, their tenant's.
	Scope webhook.Scope
}

// Authorizer decides whether r may do req. It runs after the caller is
// known to be signed in, and for tenant routes after TenantPermission.
type Authorizer func(r *http.Request, req Request) bool

// SessionsOnly is the default Authorizer: it refuses a scope-restricted
// caller (an API token or an embed grant) and allows any other.
func SessionsOnly(r *http.Request, _ Request) bool {
	_, scoped := access.HeldScopes(r.Context())
	return !scoped
}

// AllowTokenScopes is an Authorizer that also lets a scope-restricted
// caller through when it holds read for ActionRead or write for
// ActionWrite (resource:verb, wildcards per access.ScopeMatch).
func AllowTokenScopes(read, write access.Permission) Authorizer {
	return func(r *http.Request, req Request) bool {
		need := read
		if req.Action == ActionWrite {
			need = write
		}
		return access.ScopeAllows(r.Context(), need)
	}
}

// DefaultOverlap is how long a rotated-out secret keeps signing when the
// rotate request names no overlap; MaxOverlap is the most it may ask for.
const (
	DefaultOverlap = 24 * time.Hour
	MaxOverlap     = 7 * 24 * time.Hour
)

// Config configures the routes.
type Config struct {
	// Manager must be built with Options.Scoped.
	Manager *webhook.Manager
	// Events is the catalog: users may subscribe only to these names,
	// exactly. Required.
	Events []Event
	// Prefix is where the routes mount; default "/webhooks".
	Prefix string
	// MaxPerOwner caps one user's webhooks in one tenant; default 10.
	MaxPerOwner int
	// TenantRoutes also mounts the same routes at TenantPrefix, for
	// tenant-wide webhooks managed by callers holding TenantPermission.
	TenantRoutes bool
	// TenantPrefix is where the tenant routes mount; default
	// "/tenant-webhooks".
	TenantPrefix string
	// TenantPermission gates the tenant routes; default
	// "webhooks:manage_tenant".
	TenantPermission access.Permission
	// MaxPerTenant caps a tenant's tenant-wide webhooks; default 25.
	MaxPerTenant int
	// Authorize runs on every request; default SessionsOnly.
	Authorize Authorizer
	// Middleware wraps every route, outermost first (a rate limiter, say).
	Middleware []router.Middleware
}

// API is the configured routes; it is a framework.Plugin.
type API struct {
	cfg     Config
	catalog map[string]bool
}

// New validates cfg and fills its defaults.
func New(cfg Config) (*API, error) {
	if cfg.Manager == nil {
		return nil, errors.New("webhookapi: Config.Manager is required")
	}
	if !cfg.Manager.Scoped() {
		return nil, errors.New("webhookapi: Config.Manager needs webhook.Options.Scoped")
	}
	if len(cfg.Events) == 0 {
		return nil, errors.New("webhookapi: Config.Events is required: users may subscribe only to cataloged events")
	}
	catalog := map[string]bool{}
	for _, e := range cfg.Events {
		if e.Name == "" || strings.ContainsAny(e.Name, "*") || !textsafe.Storable(e.Name) || textsafe.ContainsUnsafe(e.Name) {
			return nil, fmt.Errorf("webhookapi: catalog event %q must be a plain event name", e.Name)
		}
		if e.Name == webhook.TestEvent {
			return nil, fmt.Errorf("webhookapi: %q is reserved for test sends", e.Name)
		}
		catalog[e.Name] = true
	}
	if cfg.Prefix == "" {
		cfg.Prefix = "/webhooks"
	}
	cfg.Prefix = "/" + strings.Trim(cfg.Prefix, "/")
	if cfg.TenantPrefix == "" {
		cfg.TenantPrefix = "/tenant-webhooks"
	}
	cfg.TenantPrefix = "/" + strings.Trim(cfg.TenantPrefix, "/")
	if cfg.TenantRoutes && cfg.TenantPrefix == cfg.Prefix {
		return nil, errors.New("webhookapi: TenantPrefix must differ from Prefix")
	}
	if cfg.MaxPerOwner <= 0 {
		cfg.MaxPerOwner = 10
	}
	if cfg.MaxPerTenant <= 0 {
		cfg.MaxPerTenant = 25
	}
	if cfg.TenantPermission == "" {
		cfg.TenantPermission = "webhooks:manage_tenant"
	}
	if cfg.Authorize == nil {
		cfg.Authorize = SessionsOnly
	}
	return &API{cfg: cfg, catalog: catalog}, nil
}

// Name implements framework.Plugin.
func (a *API) Name() string { return "webhook-api" }

// Init implements framework.Plugin: it mounts the routes on app's router.
func (a *API) Init(app *framework.App) error {
	a.RegisterRoutes(app.Router())
	return nil
}

var _ framework.Plugin = (*API)(nil)

// RegisterRoutes mounts the routes on r.
func (a *API) RegisterRoutes(r *router.Router) {
	g := r.Group("", a.cfg.Middleware...)
	a.mount(g, a.cfg.Prefix, a.ownerScope)
	if a.cfg.TenantRoutes {
		a.mount(g, a.cfg.TenantPrefix, a.tenantScope)
	}
}

// scopeFunc resolves the caller's scope, writing the refusal itself.
type scopeFunc func(w http.ResponseWriter, r *http.Request, act Action) (webhook.Scope, bool)

func (a *API) mount(r *router.Router, base string, scope scopeFunc) {
	h := handlers{api: a, scope: scope}
	r.GetFunc(base+"/events", h.events)
	r.GetFunc(base, h.list)
	r.PostFunc(base, h.create)
	r.GetFunc(base+"/{id}", h.get)
	r.PatchFunc(base+"/{id}", h.update)
	r.DeleteFunc(base+"/{id}", h.remove)
	r.PostFunc(base+"/{id}/test", h.test)
	r.PostFunc(base+"/{id}/rotate-secret", h.rotate)
	r.GetFunc(base+"/{id}/deliveries", h.deliveries)
	r.PostFunc(base+"/{id}/deliveries/{delivery}/replay", h.replay)
}

// ownerScope is the signed-in caller's own scope, in their tenant.
func (a *API) ownerScope(w http.ResponseWriter, r *http.Request, act Action) (webhook.Scope, bool) {
	ctx := r.Context()
	id, ok := callerID(ctx)
	if !ok {
		writeFail(w, r, http.StatusUnauthorized, reasonSignIn)
		return webhook.Scope{}, false
	}
	s := webhook.Scope{Owner: id, Tenant: tenant.GetTenantID(ctx)}
	if !a.cfg.Authorize(r, Request{Action: act, Scope: s}) {
		writeFail(w, r, http.StatusForbidden, reasonForbidden)
		return webhook.Scope{}, false
	}
	return s, true
}

// tenantScope is the caller's tenant, for a caller holding TenantPermission.
func (a *API) tenantScope(w http.ResponseWriter, r *http.Request, act Action) (webhook.Scope, bool) {
	ctx := r.Context()
	if _, ok := callerID(ctx); !ok {
		writeFail(w, r, http.StatusUnauthorized, reasonSignIn)
		return webhook.Scope{}, false
	}
	t := tenant.GetTenantID(ctx)
	if t == "" || !access.Can(ctx, a.cfg.TenantPermission) {
		writeFail(w, r, http.StatusForbidden, reasonForbidden)
		return webhook.Scope{}, false
	}
	s := webhook.Scope{Tenant: t}
	if !a.cfg.Authorize(r, Request{Action: act, Scope: s}) {
		writeFail(w, r, http.StatusForbidden, reasonForbidden)
		return webhook.Scope{}, false
	}
	return s, true
}

func callerID(ctx context.Context) (string, bool) {
	v, ok := owner.Get(ctx)
	if !ok || v == nil {
		return "", false
	}
	id := fmt.Sprint(v)
	return id, id != ""
}

func (a *API) limit(s webhook.Scope) int {
	if s.Owner == "" {
		return a.cfg.MaxPerTenant
	}
	return a.cfg.MaxPerOwner
}

// checkEvents refuses an empty list, a name outside the catalog and a
// repeat; it returns the list sorted.
func (a *API) checkEvents(events []string) ([]string, bool) {
	if len(events) == 0 {
		return nil, false
	}
	out := slices.Clone(events)
	slices.Sort(out)
	for i, e := range out {
		if !a.catalog[e] || (i > 0 && out[i-1] == e) {
			return nil, false
		}
	}
	return out, true
}

func newSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "whsec_" + base64.RawURLEncoding.EncodeToString(b), nil
}
