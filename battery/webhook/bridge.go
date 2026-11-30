package webhook

import (
	"context"
	"encoding/json"

	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// BridgeOption configures Bridge.
type BridgeOption func(*bridgeOpts)

type bridgeOpts struct {
	onMarshalError func(eventType string, err error)
	onPublishError func(eventType string, err error)
	redact         func(eventType string, ev event.Event) event.Event
	project        Projector
	viewer         Viewer
}

// Projector returns an event as the caller in ctx may see it, false when
// that caller may not see it. (*framework.App).ProjectEvent is one.
type Projector func(ctx context.Context, ev event.Event) (event.Event, bool)

// Viewer builds the context an owner or tenant subscriber reads an event
// as: base carries the subscriber's tenant; the viewer adds the user and
// roles the app gives that scope. The default leaves base as it is, an
// anonymous reader.
type Viewer func(base context.Context, s Scope) context.Context

// WithBridgeProjector installs the projector owner and tenant subscribers'
// payloads pass through, read as the WithBridgeViewer context, before the
// redactor. Without one they get no bridged event.
func WithBridgeProjector(p Projector) BridgeOption {
	return func(o *bridgeOpts) { o.project = p }
}

// WithBridgeViewer installs the context each owner or tenant subscriber
// reads a projected event as, typically the subscriber's owner signed in.
func WithBridgeViewer(v Viewer) BridgeOption {
	return func(o *bridgeOpts) { o.viewer = v }
}

// WithBridgeRedactor installs a transform applied to each event before it is
// sent to subscribers.
func WithBridgeRedactor(fn func(eventType string, ev event.Event) event.Event) BridgeOption {
	return func(o *bridgeOpts) { o.redact = fn }
}

// WithBridgeMarshalError installs a callback for an event payload json.Marshal
// refuses; the default drops it silently.
func WithBridgeMarshalError(fn func(eventType string, err error)) BridgeOption {
	return func(o *bridgeOpts) { o.onMarshalError = fn }
}

// WithBridgePublishError installs a callback for a Manager.Publish error; the
// default drops it silently.
func WithBridgePublishError(fn func(eventType string, err error)) BridgeOption {
	return func(o *bridgeOpts) { o.onPublishError = fn }
}

// Bridge publishes every named bus event (default: the entity lifecycle
// events) to the Manager and returns a cancel that detaches them all. Owner
// and tenant subscribers get an event only through WithBridgeProjector.
func Bridge(bus *event.EventBus, mgr *Manager, events ...string) (cancel func()) {
	return BridgeWithOptions(bus, mgr, events)
}

// BridgeWithOptions is Bridge with options; a nil events list takes the
// lifecycle default.
func BridgeWithOptions(bus *event.EventBus, mgr *Manager, events []string, opts ...BridgeOption) (cancel func()) {
	if len(events) == 0 {
		events = []string{
			event.EntityCreated,
			event.EntityUpdated,
			event.EntityDeleted,
		}
	}
	cfg := bridgeOpts{}
	for _, o := range opts {
		o(&cfg)
	}
	if mgr.opts.Scoped && cfg.project == nil {
		mgr.logf("webhook: Bridge has no WithBridgeProjector; owner and tenant subscribers receive no bridged events")
	}
	cancels := make([]func(), 0, len(events))
	for _, et := range events {
		eventType := et
		c := bus.Subscribe(eventType, func(ctx context.Context, e event.Event) error {
			if event.IsRemote(ctx) {
				return nil
			}
			scope := eventScope(e)
			raw := e
			if cfg.redact != nil {
				e = cfg.redact(eventType, e)
			}
			payload, err := json.Marshal(e)
			if err != nil {
				if cfg.onMarshalError != nil {
					cfg.onMarshalError(eventType, err)
				}
				return nil
			}
			if _, err := mgr.PublishScopedFunc(ctx, scope, eventType, payload, cfg.scopedViews(eventType, raw)); err != nil {
				if cfg.onPublishError != nil {
					cfg.onPublishError(eventType, err)
				}
			}
			return nil
		})
		cancels = append(cancels, c)
	}
	return func() {
		for _, c := range cancels {
			c()
		}
	}
}

// scopedViews answers each owner or tenant subscriber's payload: the event
// projected for the subscriber's reader, then redacted. Each distinct
// subscriber scope is projected once, and only when a subscriber needs it;
// with no projector every scoped subscriber is skipped.
func (o bridgeOpts) scopedViews(eventType string, ev event.Event) func(Subscriber) ([]byte, bool) {
	if o.project == nil {
		return nil
	}
	type view struct {
		payload []byte
		ok      bool
	}
	seen := map[Scope]view{}
	return func(s Subscriber) ([]byte, bool) {
		sc := s.Scope()
		if v, done := seen[sc]; done {
			return v.payload, v.ok
		}
		var v view
		v.payload, v.ok = o.viewFor(eventType, sc, ev)
		seen[sc] = v
		return v.payload, v.ok
	}
}

func (o bridgeOpts) viewFor(eventType string, sc Scope, ev event.Event) ([]byte, bool) {
	ctx := context.Background()
	if sc.Tenant != "" {
		ctx = tenant.SetTenantID(ctx, sc.Tenant)
	}
	if o.viewer != nil {
		ctx = o.viewer(ctx, sc)
	}
	viewed, ok := o.project(ctx, ev)
	if !ok {
		return nil, false
	}
	if o.redact != nil {
		viewed = o.redact(eventType, viewed)
	}
	payload, err := json.Marshal(viewed)
	if err != nil {
		if o.onMarshalError != nil {
			o.onMarshalError(eventType, err)
		}
		return nil, false
	}
	return payload, true
}

// eventScope reads the owner and tenant a CRUD event stamps; an event that
// carries neither is about no one and reaches only global subscribers.
func eventScope(e event.Event) Scope {
	data, ok := e.Data.(map[string]any)
	if !ok {
		return Scope{}
	}
	owner, _ := data[event.DataKeyOwnerID].(string)
	tenant, _ := data[event.DataKeyTenantID].(string)
	return Scope{Owner: owner, Tenant: tenant}
}
