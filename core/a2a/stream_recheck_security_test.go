package a2a

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// revocableOwner resolves "bob" until revoked, then refuses him, or,
// with moved set, resolves the same credentials to "carol".
func revocableOwner(revoked, moved *atomic.Bool) func(*http.Request) (string, bool) {
	return func(r *http.Request) (string, bool) {
		o := r.Header.Get("X-Owner")
		if o == "" {
			o = "alice"
		}
		if o == "bob" && revoked.Load() {
			if moved.Load() {
				return "carol", true
			}
			return "", false
		}
		return o, true
	}
}

// A task stream resolved its owner once, at connect. A caller revoked after
// that kept receiving the task's events until it disconnected (2026-10-27
// bug bash, unrechecked). The keep-alive re-runs Owner and ends the stream.
func TestStreamEndsWhenOwnerRevoked(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(map[bool]string{false: "refused", true: "resolves elsewhere"}[move], func(t *testing.T) {
			testStreamEndsWhenOwnerRevoked(t, move)
		})
	}
}

func testStreamEndsWhenOwnerRevoked(t *testing.T, move bool) {
	var revoked, moved atomic.Bool
	moved.Store(move)
	h := newHarness(t, func(c *Config) { c.Owner = revocableOwner(&revoked, &moved) })
	release := make(chan struct{})
	defer close(release)
	h.setHandler(func(ctx context.Context, tc TaskContext) error {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	})
	r := h.openStream("bob", MethodSendStreamingMessage, streamSendParams(""))
	if _, sr := r.nextResult(2 * time.Second); sr.Task == nil {
		t.Fatalf("no task snapshot: %+v", sr)
	}
	revoked.Store(true)
	r.eof(2 * time.Second)
}

// The cross-replica fallback polls the store; it re-checks the owner too.
func TestPollStreamEndsWhenOwnerRevoked(t *testing.T) {
	db := openSQLite(t)
	store, err := NewSQLStore(db)
	if err != nil {
		t.Fatalf("NewSQLStore: %v", err)
	}
	var revoked, moved atomic.Bool
	newReplica := func() *harness {
		var h *harness
		h = newHarness(t, func(c *Config) {
			c.Store = store
			c.Owner = revocableOwner(&revoked, &moved)
			c.Skills = []Skill{{
				ID: "echo", Name: "Echo", Description: "echo",
				Handler: func(ctx context.Context, tc TaskContext) error { return h.current()(ctx, tc) },
			}}
		})
		h.srv.pollEvery = 20 * time.Millisecond
		return h
	}
	a, b := newReplica(), newReplica()
	release := make(chan struct{})
	defer close(release)
	a.setHandler(func(_ context.Context, tc TaskContext) error {
		if err := tc.Working(TextPart("working")); err != nil {
			return err
		}
		<-release
		return nil
	})
	task := a.send("bob", map[string]any{"returnImmediately": true})
	a.waitTask("bob", task.ID, TaskStateWorking, 2*time.Second)

	r := b.openStream("bob", MethodSubscribeToTask, map[string]any{"id": task.ID})
	if _, sr := r.nextResult(2 * time.Second); sr.Task == nil {
		t.Fatalf("no snapshot on B: %+v", sr)
	}
	revoked.Store(true)
	r.eof(2 * time.Second)
}

// A task stream checked only Owner and Tenant on re-check, ignoring Config.Scopes.
// A caller whose credential scopes narrowed or changed mid-stream kept reading
// events from a task tier it could no longer access.
func TestStreamEndsOnScopeChange(t *testing.T) {
	t.Run("local stream ends when scopes narrow", testLocalStreamScopeChange)
	t.Run("poll stream ends when unscoped caller narrows", testPollStreamScopeChange)
	t.Run("reordered identical scopes stay open", testReorderedScopesStayOpen)
}

func testLocalStreamScopeChange(t *testing.T) {
	var narrowed atomic.Bool
	h := newHarness(t, func(c *Config) {
		c.Scopes = func(*http.Request) ([]string, bool) {
			if narrowed.Load() {
				return []string{"customers:read"}, true
			}
			return []string{"invoices:read", "customers:read"}, true
		}
	})
	emit := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	h.setHandler(func(ctx context.Context, tc TaskContext) error {
		select {
		case <-emit:
		case <-release:
			return nil
		case <-ctx.Done():
			return nil
		}
		_ = tc.Artifact(Artifact{Name: "tick", Parts: []Part{TextPart("before-narrow")}}, false)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	})
	r := h.openStream("alice", MethodSendStreamingMessage, streamSendParams(""))
	if _, sr := r.nextResult(2 * time.Second); sr.Task == nil {
		t.Fatalf("no task snapshot: %+v", sr)
	}
	close(emit)
	if _, sr := r.nextResult(2 * time.Second); sr.ArtifactUpdate == nil {
		t.Fatalf("expected artifact before scope change, got %+v", sr)
	}
	narrowed.Store(true)
	r.eof(2 * time.Second)
}

func testPollStreamScopeChange(t *testing.T) {
	store, err := NewSQLStore(openSQLite(t))
	if err != nil {
		t.Fatalf("NewSQLStore: %v", err)
	}
	var narrowed atomic.Bool
	newReplica := func() *harness {
		var h *harness
		h = newHarness(t, func(c *Config) {
			c.Store = store
			c.Scopes = func(*http.Request) ([]string, bool) {
				if narrowed.Load() {
					return []string{"customers:read"}, true
				}
				return nil, false
			}
			c.Skills = []Skill{{
				ID: "echo", Name: "Echo", Description: "echo",
				Handler: func(ctx context.Context, tc TaskContext) error { return h.current()(ctx, tc) },
			}}
		})
		h.srv.pollEvery = 20 * time.Millisecond
		return h
	}
	a, b := newReplica(), newReplica()
	release := make(chan struct{})
	defer close(release)
	a.setHandler(func(_ context.Context, tc TaskContext) error {
		if err := tc.Working(TextPart("working")); err != nil {
			return err
		}
		<-release
		return nil
	})
	task := a.send("alice", map[string]any{"returnImmediately": true})
	a.waitTask("alice", task.ID, TaskStateWorking, 2*time.Second)

	r := b.openStream("alice", MethodSubscribeToTask, map[string]any{"id": task.ID})
	if _, sr := r.nextResult(2 * time.Second); sr.Task == nil {
		t.Fatalf("no snapshot on replica B: %+v", sr)
	}
	narrowed.Store(true)
	r.eof(2 * time.Second)
}

func testReorderedScopesStayOpen(t *testing.T) {
	var flipped atomic.Bool
	h := newHarness(t, func(c *Config) {
		c.Scopes = func(*http.Request) ([]string, bool) {
			if flipped.Load() {
				return []string{"b:read", "a:read"}, true
			}
			return []string{"a:read", "b:read"}, true
		}
	})
	emit := make(chan struct{})
	h.setHandler(func(ctx context.Context, tc TaskContext) error {
		select {
		case <-emit:
		case <-ctx.Done():
			return nil
		}
		return tc.Complete(TextPart("still-allowed"))
	})
	r := h.openStream("alice", MethodSendStreamingMessage, streamSendParams(""))
	if _, sr := r.nextResult(2 * time.Second); sr.Task == nil {
		t.Fatalf("no task snapshot: %+v", sr)
	}
	flipped.Store(true)
	close(emit)
	_, sr := r.nextResult(2 * time.Second)
	if sr.StatusUpdate == nil || sr.StatusUpdate.Status.State != TaskStateCompleted {
		t.Fatalf("equivalent reordered scopes should stay open, got %+v", sr)
	}
}
