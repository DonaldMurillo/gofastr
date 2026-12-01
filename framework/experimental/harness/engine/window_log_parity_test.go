package engine

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/session/sqlite"
)

// The bus's replay window and the SQLite log it falls back to answer
// "events after id N" with the same root-bus events in the same order.
func TestWindowAndLogAnswerSinceAlike(t *testing.T) {
	ctx := context.Background()
	sess := ids.NewSessionID()
	bus := NewBus(sess)
	defer bus.Close()
	sub := NewSubBus(bus, "helper")
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for i := range 12 {
		b := bus
		if i%4 == 3 {
			b = sub
		}
		env, err := b.Publish(control.TextDelta{Text: fmt.Sprintf("event %d", i)}, ids.ClientID("cli_x"))
		if err != nil {
			t.Fatal(err)
		}
		if err := store.AppendEvent(ctx, env); err != nil {
			t.Fatal(err)
		}
	}
	for _, since := range []uint64{0, 1, 3, 4, 7, 11, 12, 20} {
		window, _ := bus.windowSince(since)
		all, err := store.EventsSince(ctx, sess, since, 0)
		if err != nil {
			t.Fatal(err)
		}
		var logged []control.EventEnvelope
		for _, env := range all {
			if env.SubAgent == "" {
				logged = append(logged, env)
			}
		}
		if len(window) != len(logged) {
			t.Fatalf("since %d: window holds %d events, the log %d", since, len(window), len(logged))
		}
		for i := range window {
			w, l := window[i], logged[i]
			if w.ID != l.ID || w.Kind != l.Kind || w.Originator != l.Originator || string(w.Payload) != string(l.Payload) || !w.TS.Equal(l.TS) {
				t.Errorf("since %d, event %d: window %+v, log %+v", since, i, w, l)
			}
		}
	}
}
