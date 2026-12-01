package webhook

import (
	"context"
	"testing"
)

// loopbackScoped lets m deliver to owner and tenant subscribers on a
// loopback httptest server. Outside tests they always keep the SSRF guard.
func loopbackScoped(m *Manager) {
	m.scopedClient, m.scopedCredClient = m.opts.HTTPClient, m.credClient
}

// storeScoped stores an owner or tenant subscriber as SubscribeIn would,
// past only the URL check, so a test can point one at httptest.
func storeScoped(t *testing.T, m *Manager, s Scope, sub Subscriber) Subscriber {
	t.Helper()
	if sub.ID == "" {
		sub.ID = newID()
	}
	if len(sub.Events) == 0 {
		sub.Events = []string{"*"}
	}
	sub.Owner, sub.Tenant, sub.Active = s.Owner, s.Tenant, !sub.Paused
	sub.Created = m.nowFn()
	if err := m.store.AddSubscriber(context.Background(), sub); err != nil {
		t.Fatal(err)
	}
	return sub
}
