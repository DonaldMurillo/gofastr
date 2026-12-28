// Package gate holds the Host/Origin, bearer-token, stream-seat and SSE helpers shared by the HTTP control transports.
package gate

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

const (
	// MaxCommandBytes caps one command body, a POST on rest or mcpserver and a message on ws.
	MaxCommandBytes = 4 << 20
	// Recheck is how often an open stream re-verifies its token.
	Recheck = 10 * time.Second
	// NoStore is the Cache-Control value every control-plane response carries.
	NoStore = "no-store"
)

var (
	ErrHostRefused   = errors.New("gate: Host header not in allowlist")
	ErrOriginRefused = errors.New("gate: Origin header not in allowlist")
	ErrNoToken       = errors.New("gate: missing token (X-Harness-Token, Authorization Bearer or ?token=)")
	ErrNoEncoder     = errors.New("gate: no token encoder configured")
)

func hasASCIIFold(list []string, target string) bool {
	return slices.ContainsFunc(list, func(item string) bool { return asciicase.EqualFold(item, target) })
}

// CheckHostOrigin refuses a Host not in a non-empty hosts and an Origin not in origins, or multiple/empty Origin headers.
func CheckHostOrigin(r *http.Request, hosts, origins []string) error {
	if len(hosts) > 0 && !hasASCIIFold(hosts, r.Host) {
		return ErrHostRefused
	}
	if vals := r.Header.Values("Origin"); len(vals) > 0 && (len(vals) > 1 || !hasASCIIFold(origins, vals[0])) {
		return ErrOriginRefused
	}
	return nil
}

// Token returns r's capability token from X-Harness-Token, Authorization Bearer, or ?token=.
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

// Seat takes a stream seat for principal in t (DefaultSeatTable when nil); sets Retry-After on refusal.
func Seat(w http.ResponseWriter, t *control.SeatTable, principal string) (*control.Seat, func(), bool) {
	if t == nil {
		t = control.DefaultSeatTable()
	}
	seat, ok := t.AcquireSeat(principal, 0, stream.SeatOverflowRefuse)
	if !ok {
		w.Header().Set("Retry-After", "1")
		return nil, func() {}, false
	}
	return seat, func() { t.ReleaseSeat(seat) }, true
}

// Revoked returns a channel closed once verify fails, checked every interval (Recheck when 0); negative returns closed.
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

func writeSSEEvent(sse *stream.SSEWriter, env control.EventEnvelope) error {
	body, err := json.Marshal(env)
	if err != nil {
		return nil
	}
	if env.ID != 0 {
		sse.SetID(strconv.FormatUint(env.ID, 10))
	}
	return sse.WriteEvent(env.Kind, string(body))
}

// StreamEvents serves an SSE stream held by seat until ctx ends, seat is evicted, a stop closes, ch closes, or check fails.
func StreamEvents(ctx context.Context, w http.ResponseWriter, f http.Flusher, seat *control.Seat, ch <-chan control.EventEnvelope, check func() bool, stops ...<-chan struct{}) {
	if seat == nil {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for _, stop := range append(stops, seat.SeatDone()) {
		go func() {
			select {
			case <-stop:
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", NoStore)
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	f.Flush()
	sse := stream.NewSSEWriter(w)
	for {
		select {
		case <-ctx.Done():
			return
		case env, ok := <-ch:
			if !ok || (check != nil && !check()) || writeSSEEvent(sse, env) != nil {
				return
			}
		}
	}
}
