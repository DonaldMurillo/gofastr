// Package scrubtest provides the verbatim slog capture sink the
// panic and log scrub tests share.
package scrubtest

import (
	"context"
	"log/slog"
	"sync"
	"testing"
)

// Sink is a slog.Handler storing record attributes unescaped. The zero
// value is ready to use.
type Sink struct {
	mu    sync.Mutex
	attrs map[string]string
}

func (h *Sink) Enabled(context.Context, slog.Level) bool { return true }

func (h *Sink) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.attrs == nil {
		h.attrs = map[string]string{}
	}
	r.Attrs(func(a slog.Attr) bool {
		h.attrs[a.Key] = a.Value.String()
		return true
	})
	return nil
}

func (h *Sink) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *Sink) WithGroup(string) slog.Handler      { return h }

// Get returns the last recorded value of key, "" when it never appeared.
func (h *Sink) Get(key string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.attrs[key]
}

// Attrs returns a copy of every recorded attribute.
func (h *Sink) Attrs() map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]string, len(h.attrs))
	for k, v := range h.attrs {
		out[k] = v
	}
	return out
}

// Reset drops every recorded attribute.
func (h *Sink) Reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.attrs = map[string]string{}
}

// InstallDefault makes sink the default logger until t ends.
func InstallDefault(t testing.TB, sink *Sink) {
	t.Helper()
	prev := slog.Default()
	slog.SetDefault(slog.New(sink))
	t.Cleanup(func() { slog.SetDefault(prev) })
}
