package uihost

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"

	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/fanout"
)

func (ds *UIHost) handleSSE(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(embedGrantHeader) != "" {
		i18n.HTTPError(w, r, http.StatusUnauthorized, reasonEmbedSSE)
		return
	}
	sessionID := r.URL.Query().Get("session")
	if sessionID == "" {
		i18n.HTTPError(w, r, http.StatusBadRequest, reasonSessionMissing)
		return
	}
	cookieID, ok := ds.verifySessionToken(readSessionCookieWith(r, ds.trustedFor(r)))
	if !ok || cookieID != sessionID {
		i18n.HTTPError(w, r, http.StatusUnauthorized, reasonUnknownSession)
		return
	}

	identity := island.PresenceIdentityFromContext(r.Context())
	q := r.URL.Query()
	if tag := q.Get(tabParam); tag != "" && !hmac.Equal([]byte(tag), []byte(ds.tabTag(r.Context()))) {
		r = r.WithContext(liveseam.ForAnotherViewersTabs(r.Context()))
	}
	ds.Islands.ServeSSEWithPresence(w, r, identity, island.PresenceTopics{
		Declared:  ds.verifiedDeclaredTopics(q, identity.UserID, time.Now()),
		Requested: island.ParsePresenceTopics(q.Get("presence")),
	})
}

const tabParam = "tab" // names the viewer whose tabs may share one stream

// tabTag names the viewer of ctx: user, tenant and sign-in. Empty, nothing is shared: the user's
// sign-in has no name (handler.SetCredential).
func (ds *UIHost) tabTag(ctx context.Context) string {
	user, _ := handler.GetUser(ctx)
	id, cred := island.UserIDFromContext(ctx), handler.Credential(ctx)
	if user != nil && (id == "" || cred == "") {
		return ""
	}
	ds.mu.RLock()
	mac := hmac.New(sha256.New, ds.sessionKey)
	ds.mu.RUnlock()
	for _, part := range []string{"uihost/tab", id, tenant.GetTenantID(ctx), cred} {
		fmt.Fprintf(mac, "%d:%s", len(part), part)
	}
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
}

const maxPresenceParamLen = 4096

func boundedPresenceParam(r *http.Request) string {
	v := r.URL.Query().Get("presence")
	if len(v) > maxPresenceParamLen {
		return ""
	}
	return v
}

// SetFanout wires the island manager to a cross-replica fanout so island
// updates reach SSE connections on other replicas.
func (ds *UIHost) SetFanout(f fanout.Fanout) (stop func(), err error) {
	stopAll, err := ds.SetFanoutContext(f)
	if err != nil {
		return nil, err
	}
	return func() { _ = stopAll(context.Background()) }, nil
}

// SetFanoutContext wires the island manager like [UIHost.SetFanout],
// with the stop of [island.Manager.SetFanoutContext], and carries shared
// page busts between the servers on f.
func (ds *UIHost) SetFanoutContext(f fanout.Fanout) (stop func(context.Context) error, err error) {
	stopIslands, err := ds.Islands.SetFanoutContext(f)
	if err != nil {
		return nil, err
	}
	b := &ds.shared.bus
	b.mu.Lock()
	b.fan = f
	b.mu.Unlock()
	if err := ds.joinPageBusts(); err != nil {
		b.leave()
		_ = stopIslands(context.Background())
		return nil, err
	}
	return func(ctx context.Context) error {
		b.mu.RLock()
		last := b.last
		b.mu.RUnlock()
		if !last {
			b.leave()
		}
		return stopIslands(ctx)
	}, nil
}

// PushUpdate pushes an island update to one session's stream.
func (ds *UIHost) PushUpdate(islandID string, html string, sessionID string) {
	ds.Islands.PushUpdate(island.IslandUpdate{
		IslandID: islandID,
		HTML:     html,
	}, sessionID)
}
