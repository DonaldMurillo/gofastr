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
}

// Projector returns an event as the caller in ctx may see it, false when
// that caller may not see it. (*framework.App).ProjectEvent is one.
type Projector func(ctx context.Context, ev event.Event) (event.Event, bool)

// WithBridgeProjector installs the projector owner and tenant subscribers'
// payloads pass through, viewed as an anonymous caller in the event's
// tenant, before the redactor. Without one they get no bridged event.
func WithBridgeProjector(p Projector) BridgeOption {
	return func(o *bridgeOpts) { o.project = p }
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
// events) to the Manager and returns a cancel that detaches them all.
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
			scoped, err := cfg.scopedPayload(eventType, scope, raw)
			if err != nil {
				if cfg.onMarshalError != nil {
					cfg.onMarshalError(eventType, err)
				}
				return nil
			}
			if _, err := mgr.PublishScopedViews(ctx, scope, eventType, payload, scoped); err != nil {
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

// scopedPayload is the payload owner and tenant subscribers get: the
// projected, then redacted event, or nil when there is no projector, the
// event is about no one, or the projector withholds it.
func (o bridgeOpts) scopedPayload(eventType string, scope Scope, ev event.Event) ([]byte, error) {
	if o.project == nil || scope.IsGlobal() {
		return nil, nil
	}
	viewed, ok := o.project(tenant.SetTenantID(context.Background(), scope.Tenant), ev)
	if !ok {
		return nil, nil
	}
	if o.redact != nil {
		viewed = o.redact(eventType, viewed)
	}
	return json.Marshal(viewed)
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
