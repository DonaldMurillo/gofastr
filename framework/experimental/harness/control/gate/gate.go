package gate

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
)

// MaxCommandBytes caps one command body, a POST on rest or mcpserver and a message on ws.
const MaxCommandBytes = 4 << 20

// Recheck is how often an open stream re-verifies its token.
const Recheck = 10 * time.Second

// The gate's refusals.
var (
	ErrHostRefused   = errors.New("gate: Host header not in allowlist")
	ErrOriginRefused = errors.New("gate: Origin header not in allowlist")
	ErrNoToken       = errors.New("gate: missing token (X-Harness-Token, Authorization Bearer or ?token=)")
	ErrNoEncoder     = errors.New("gate: no token encoder configured")
)

// CheckHostOrigin refuses a Host not in a non-empty hosts and an Origin not in
// origins (matching ASCII case-insensitively without Unicode homoglyph folding),
// or multiple/empty Origin headers; a request with no Origin passes.
func CheckHostOrigin(r *http.Request, hosts, origins []string) error {
	if len(hosts) > 0 && !containsASCIIFold(hosts, r.Host) {
		return ErrHostRefused
	}
	if originVals := r.Header.Values("Origin"); len(originVals) > 0 {
		if len(originVals) > 1 || !containsASCIIFold(origins, originVals[0]) {
			return ErrOriginRefused
		}
	}
	return nil
}

func containsASCIIFold(list []string, target string) bool {
	for _, item := range list {
		if asciicase.EqualFold(item, target) {
			return true
		}
	}
	return false
}

// Token returns r's capability token from X-Harness-Token, then Authorization Bearer, then the token query parameter.
func Token(r *http.Request) string {
	if tok := r.Header.Get("X-Harness-Token"); tok != "" {
		return tok
	}
	if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && tok != "" {
		return tok
	}
	return r.URL.Query().Get("token")
}

// Verify reads r's token and verifies it against enc and rl now.
func Verify(r *http.Request, enc *auth.Encoder, rl *auth.RevocationList) (auth.Claims, error) {
	tok := Token(r)
	if tok == "" {
		return auth.Claims{}, ErrNoToken
	}
	if enc == nil {
		return auth.Claims{}, ErrNoEncoder
	}
	return auth.Verify(enc, rl, tok, time.Now())
}

// NoStore is the Cache-Control value every control-plane response carries.
const NoStore = "no-store"

// Seat takes a stream seat for principal in t, control.DefaultSeatTable when nil; at the cap it sets Retry-After and returns ok false for the caller to answer 429.
func Seat(w http.ResponseWriter, t *control.SeatTable, principal string) (seat *control.Seat, release func(), ok bool) {
	if t == nil {
		t = control.DefaultSeatTable()
	}
	seat, ok = t.AcquireSeat(principal, 0, stream.SeatOverflowRefuse)
	if !ok {
		w.Header().Set("Retry-After", "1")
		return nil, func() {}, false
	}
	return seat, func() { t.ReleaseSeat(seat) }, true
}

// Revoked returns a channel closed once verify fails, checked every interval (Recheck when 0) until ctx ends; a negative interval returns it closed.
func Revoked(ctx context.Context, every time.Duration, verify func() error) <-chan struct{} {
	out := make(chan struct{})
	if every < 0 {
		close(out)
		return out
	}
	if every == 0 {
		every = Recheck
	}
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if verify() != nil {
					close(out)
					return
				}
			}
		}
	}()
	return out
}

// StreamEvents answers 200 as an SSE stream held by seat and writes each envelope from ch, its id set unless 0, until ctx ends, the seat is evicted, a stop channel closes, ch closes, or check fails before an event; with no seat it answers 429 and opens nothing.
func StreamEvents(ctx context.Context, w http.ResponseWriter, f http.Flusher, seat *control.Seat, ch <-chan control.EventEnvelope, check func() bool, stops ...<-chan struct{}) {
	if seat == nil {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	stops = append(stops, seat.SeatDone())
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for _, stop := range stops {
		go func() {
			select {
			case <-stop:
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", NoStore)
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	f.Flush()
	sse := stream.NewSSEWriter(w)
	for {
		select {
		case <-ctx.Done():
			return
		case env, ok := <-ch:
			if !ok || (check != nil && !check()) {
				return
			}
			body, err := json.Marshal(env)
			if err != nil {
				continue
			}
			if env.ID != 0 {
				sse.SetID(strconv.FormatUint(env.ID, 10))
			}
			if err := sse.WriteEvent(env.Kind, string(body)); err != nil {
				return
			}
		}
	}
}
