package webhookapi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/webhook"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// The refusals of the Go operations below; the routes answer them with
// 400, 409, 401 and 403.
var (
	// ErrBadEvents: the events name no catalog event, one outside it, or one twice.
	ErrBadEvents = errors.New("webhookapi: events must name one or more catalog events, each once")
	// ErrLimit: the scope already holds Limit webhooks.
	ErrLimit = errors.New("webhookapi: the webhook limit is reached")
	// ErrNotDead: only a dead delivery can be replayed.
	ErrNotDead = errors.New("webhookapi: only a dead delivery can be replayed")
	// ErrBadOverlap: a rotation overlap below zero or above MaxOverlap.
	ErrBadOverlap = errors.New("webhookapi: the overlap is out of range")
	// ErrSignIn: the request has no signed-in caller.
	ErrSignIn = errors.New("webhookapi: sign in to manage webhooks")
	// ErrForbidden: Config.Authorize refused the request.
	ErrForbidden = errors.New("webhookapi: you may not manage these webhooks")
	// ErrNeedHTTPS: the URL is not https and Config.AllowHTTP is off.
	ErrNeedHTTPS = errors.New("webhookapi: the webhook URL must start with https://")
)

// Events returns the catalog users may subscribe to.
func (a *API) Events() []Event { return slices.Clone(a.cfg.Events) }

// Limit is how many webhooks scope s may hold: MaxPerOwner for a user's
// own, MaxPerTenant for tenant-wide ones.
func (a *API) Limit(s webhook.Scope) int {
	if s.Owner == "" {
		return a.cfg.MaxPerTenant
	}
	return a.cfg.MaxPerOwner
}

// OwnerScope is the scope the owner routes act in for r: the signed-in
// caller's own webhooks in their tenant, once Config.Authorize allows act.
// A page that manages webhooks outside these routes takes its scope here.
func (a *API) OwnerScope(r *http.Request, act Action) (webhook.Scope, error) {
	ctx := r.Context()
	id, ok := callerID(ctx)
	if !ok {
		return webhook.Scope{}, ErrSignIn
	}
	s, err := webhook.OwnerScope(id, tenant.GetTenantID(ctx))
	if err != nil {
		return webhook.Scope{}, ErrSignIn
	}
	if !a.cfg.Authorize(r, Request{Action: act, Scope: s}) {
		return webhook.Scope{}, ErrForbidden
	}
	return s, nil
}

// Create makes a webhook in scope s for url and events, paused if asked,
// with a generated secret it returns this once. It applies the create
// route's rules: catalog names only (ErrBadEvents), at most Limit(s)
// webhooks (ErrLimit), an https URL unless Config.AllowHTTP (ErrNeedHTTPS),
// and Subscribe's URL checks (webhook.ErrRefused). The signed-in caller in
// ctx is recorded as the webhook's CreatedBy.
func (a *API) Create(ctx context.Context, s webhook.Scope, url string, events []string, paused bool) (webhook.Subscriber, string, error) {
	events, ok := a.checkEvents(events)
	if !ok {
		return webhook.Subscriber{}, "", ErrBadEvents
	}
	if !a.checkURL(url) {
		return webhook.Subscriber{}, "", ErrNeedHTTPS
	}
	mgr := a.cfg.Manager
	have, err := mgr.SubscribersIn(ctx, s)
	if err != nil {
		return webhook.Subscriber{}, "", err
	}
	if len(have) >= a.Limit(s) {
		return webhook.Subscriber{}, "", ErrLimit
	}
	secret, err := newSecret()
	if err != nil {
		return webhook.Subscriber{}, "", err
	}
	creator, _ := callerID(ctx)
	sub, err := mgr.SubscribeIn(ctx, s, webhook.Subscriber{URL: url, Secret: secret, Events: events, Paused: paused,
		CreatedBy: creator})
	if err != nil {
		return webhook.Subscriber{}, "", err
	}
	return sub, secret, nil
}

// SetPaused pauses or resumes webhook id of scope s; resuming zeroes its
// run of failed deliveries so auto-pause counts afresh.
func (a *API) SetPaused(ctx context.Context, s webhook.Scope, id string, paused bool) (webhook.Subscriber, error) {
	mgr := a.cfg.Manager
	return webhook.RetryOnConflict(func() (webhook.Subscriber, error) {
		sub, err := mgr.SubscriberIn(ctx, s, id)
		if err != nil {
			return webhook.Subscriber{}, err
		}
		setPaused(&sub, paused)
		return mgr.SubscribeIn(ctx, s, sub)
	})
}

func setPaused(sub *webhook.Subscriber, paused bool) {
	sub.Paused = paused
	sub.Active = !paused
	if !paused {
		sub.ConsecutiveFailures = 0
	}
}

// RotateSecret gives webhook id of scope s a generated secret, returned
// this once; the old one keeps signing for overlap, from 0 to MaxOverlap
// (ErrBadOverlap outside it).
func (a *API) RotateSecret(ctx context.Context, s webhook.Scope, id string, overlap time.Duration) (webhook.Subscriber, string, error) {
	if overlap < 0 || overlap > MaxOverlap {
		return webhook.Subscriber{}, "", ErrBadOverlap
	}
	secret, err := newSecret()
	if err != nil {
		return webhook.Subscriber{}, "", err
	}
	sub, err := a.cfg.Manager.RotateSecretIn(ctx, s, id, secret, overlap)
	if err != nil {
		return webhook.Subscriber{}, "", err
	}
	return sub, secret, nil
}

// Replay re-queues delivery deliveryID of webhook webhookID in scope s:
// webhook.ErrNotFound when the delivery is not that webhook's, ErrNotDead
// unless it is dead.
func (a *API) Replay(ctx context.Context, s webhook.Scope, webhookID, deliveryID string) error {
	mgr := a.cfg.Manager
	d, err := mgr.DeliveryIn(ctx, s, deliveryID)
	if err == nil && d.SubscriberID != webhookID {
		err = webhook.ErrNotFound
	}
	if err != nil {
		return err
	}
	if d.Status != webhook.StatusDead {
		return ErrNotDead
	}
	return mgr.ReplayIn(ctx, s, d.ID)
}
