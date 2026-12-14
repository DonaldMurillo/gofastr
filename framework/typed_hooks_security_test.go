package framework

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/hook"
)

// hookSecPost mirrors a real codegen model: every non-id field carries
// `,omitempty` on its json tag (cmd/gofastr/internal/appgen/generate.go emits this). A
// defensive Before-hook that forces a field to its zero value (e.g.
// IsAdmin=false, Balance=0, Role="") must still override the
// attacker-supplied value already in the pending body. If the merge-back
// relies on json.Marshal's omitempty, the forced-zero field is dropped
// and the attacker's value survives, a privilege-escalation primitive.
type hookSecPost struct {
	ID      string `json:"id,omitempty"`
	Title   string `json:"title,omitempty"`
	IsAdmin bool   `json:"isAdmin,omitempty"`
	Balance int    `json:"balance,omitempty"`
	Role    string `json:"role,omitempty"`
	Secret  string `json:"secret,omitempty"`
}

// TestTypedHook_ForcedZeroOverrides asserts a Before-hook that forces a
// field to a falsy value persists that override into the row, even when
// the client supplied a truthy/non-zero value and the generated struct
// tags the field `omitempty`.
func TestTypedHook_ForcedZeroOverrides(t *testing.T) {
	cases := []struct {
		name    string
		client  map[string]any
		force   func(*hookSecPost)
		wantKey string
		want    any
	}{
		{
			name:    "bool true forced false",
			client:  map[string]any{"title": "t", "is_admin": true},
			force:   func(p *hookSecPost) { p.IsAdmin = false },
			wantKey: "is_admin",
			want:    false,
		},
		{
			name:    "int forced zero",
			client:  map[string]any{"title": "t", "balance": 999},
			force:   func(p *hookSecPost) { p.Balance = 0 },
			wantKey: "balance",
			want:    0,
		},
		{
			name:    "string forced empty",
			client:  map[string]any{"title": "t", "role": "admin"},
			force:   func(p *hookSecPost) { p.Role = "" },
			wantKey: "role",
			want:    "",
		},
		{
			name:    "non-zero mutation still flows back",
			client:  map[string]any{"title": "t"},
			force:   func(p *hookSecPost) { p.Title = "changed" },
			wantKey: "title",
			want:    "changed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := make(map[string]any, len(tc.client))
			maps.Copy(body, tc.client)
			var v hookSecPost
			if err := unmarshalHookPayload(body, &v); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			before := v
			tc.force(&v)
			if err := mergeStructIntoMap(&before, &v, body); err != nil {
				t.Fatalf("merge: %v", err)
			}
			got, ok := body[tc.wantKey]
			if !ok {
				t.Fatalf("forced field %q dropped from body; defensive hook is a no-op", tc.wantKey)
			}
			// An integer merges back as int64, as crud decodes it;
			// normalise for int compare.
			if i, isInt := got.(int64); isInt {
				got = int(i)
			}
			if got != tc.want {
				t.Fatalf("body[%q] = %v (%T), want %v", tc.wantKey, got, got, tc.want)
			}
		})
	}
}

// TestTypedHook_UpdateNoForcedFieldUnchanged guards the diff approach
// against over-writing: a sparse BeforeUpdate body must not gain fields
// the hook never touched (forcing balance=0 on every update would wipe
// balances). Only fields the hook actually changed get merged back.
func TestTypedHook_UpdateNoForcedFieldUnchanged(t *testing.T) {
	body := map[string]any{"title": "updated"}
	var v hookSecPost
	if err := unmarshalHookPayload(body, &v); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	before := v
	// hook makes no change
	if err := mergeStructIntoMap(&before, &v, body); err != nil {
		t.Fatalf("merge: %v", err)
	}
	if _, ok := body["balance"]; ok {
		t.Fatalf("untouched field leaked into sparse update body: %v", body)
	}
	if _, ok := body["is_admin"]; ok {
		t.Fatalf("untouched field leaked into sparse update body: %v", body)
	}
	if body["title"] != "updated" {
		t.Fatalf("title corrupted: %v", body["title"])
	}
}

// TestTypedAfterHooksCanRedact pins the property that a typed AfterCreate /
// AfterUpdate hook can redact a field from the HTTP response body. The crud
// layer hands ExecuteHooks the live result map, the very map serialised into
// the create/update response, so an untyped After-hook redacts by mutating
// that map directly. The typed wrappers must merge the mutated *T back into
// the same map, or a host that redacts via the ergonomic typed API ships the
// secret while believing it is masked. One redaction shape per surface; both
// drifted together, so both are asserted here.
func TestTypedAfterHooksCanRedact(t *testing.T) {
	runTypedAfter := func(t *testing.T, label string, phase hook.HookType, register func(*App)) {
		t.Helper()
		app := NewApp(WithoutDefaultMiddleware())
		register(app)
		body := map[string]any{"id": "1", "title": "t", "secret": "topsecret"}
		if err := app.HookRegistry("posts").ExecuteHooks(context.Background(), phase, body); err != nil {
			t.Fatalf("%s: ExecuteHooks: %v", label, err)
		}
		if got := body["secret"]; got != "" {
			t.Fatalf("%s: typed After-hook did not redact response body: secret=%v (want empty)", label, got)
		}
		// Merge-back must touch only the redacted field; the row's other
		// columns (server-generated id, untouched title) survive intact.
		if body["id"] != "1" || body["title"] != "t" {
			t.Fatalf("%s: typed After-hook clobbered unrelated fields: %v", label, body)
		}
	}

	t.Run("create", func(t *testing.T) {
		runTypedAfter(t, "AfterCreate", hook.AfterCreate, func(app *App) {
			OnAfterCreate[hookSecPost](app, "posts", func(_ context.Context, v *hookSecPost) error {
				v.Secret = ""
				return nil
			})
		})
	})

	t.Run("update", func(t *testing.T) {
		runTypedAfter(t, "AfterUpdate", hook.AfterUpdate, func(app *App) {
			OnAfterUpdate[hookSecPost](app, "posts", func(_ context.Context, v *hookSecPost) error {
				v.Secret = ""
				return nil
			})
		})
	})

	// Regression guard: the untyped After-hook path (the one the masking
	// guidance in framework/hook/payload.go describes) redacts by mutating the
	// live map directly. It must keep doing so.
	t.Run("untyped_no_regression", func(t *testing.T) {
		app := NewApp(WithoutDefaultMiddleware())
		app.HookRegistry("posts").RegisterHook(hook.AfterCreate, func(_ context.Context, data any) error {
			if m, ok := data.(map[string]any); ok {
				m["secret"] = ""
			}
			return nil
		})
		body := map[string]any{"id": "1", "title": "t", "secret": "topsecret"}
		if err := app.HookRegistry("posts").ExecuteHooks(context.Background(), hook.AfterCreate, body); err != nil {
			t.Fatalf("untyped ExecuteHooks: %v", err)
		}
		if got := body["secret"]; got != "" {
			t.Fatalf("untyped After-hook regression: secret=%v (want empty)", got)
		}
	})
}

// A panic inside a third-party or buggy hook must NOT propagate out of
// HookRegistry.ExecuteHooks. Without recovery, the http stack unwinds
// unpredictably and the surrounding tx leaks. The framework's
// lifecycle (tx rollback, error chain) handles errors deterministically;
// recovery converts panics into errors so the same code path applies.

var panicShapes = []struct {
	name string
	fire func()
}{
	{"string", func() { panic("boom") }},
	{"error", func() { panic(errors.New("boom")) }},
	{"struct", func() { panic(struct{ Code int }{500}) }},
	{"nil-deref", func() { p := nilIntPtr(); _ = *p }},
	{"index-out-of-range", func() { s := nilStrings(); _ = s[1] }},
	{"nil-map-write", func() { m := nilStringMap(); m["x"] = "y" }},
}

// nilStrings and nilStringMap, like nilIntPtr, hand the shapes their nil
// through a call so the nilness analyzer does not read the deliberate
// panic as a defect.
func nilStrings() []string { return nil }

func nilStringMap() map[string]string { return nil }

func TestHooks_RecoverPanicsAsErrors(t *testing.T) {
	for _, shape := range panicShapes {
		t.Run(shape.name, func(t *testing.T) {
			app := NewApp(WithoutDefaultMiddleware())
			OnBeforeCreate(app, "posts", func(_ context.Context, _ *hookTestPost) error {
				shape.fire()
				return nil
			})

			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("panic escaped ExecuteHooks: %v", r)
				}
			}()
			err := app.HookRegistry("posts").ExecuteHooks(context.Background(), hook.BeforeCreate, map[string]any{"title": "hi"})
			if err == nil {
				t.Fatalf("expected error from hook panic")
			}
		})
	}
}

// TestHooks_AfterRecoveryStillCallsLater ensures recovery doesn't break
// the existing first-error-stops loop semantic, recovered panics
// behave like any other error.
func TestHooks_AfterRecoveryStillCallsLater(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	calls := 0
	OnBeforeCreate(app, "posts", func(_ context.Context, _ *hookTestPost) error {
		calls++
		panic("boom")
	})
	OnBeforeCreate(app, "posts", func(_ context.Context, _ *hookTestPost) error {
		calls++
		return nil
	})

	err := app.HookRegistry("posts").ExecuteHooks(context.Background(), hook.BeforeCreate, map[string]any{"title": "hi"})
	if err == nil {
		t.Fatalf("expected error from panicking hook")
	}
	if calls != 1 {
		t.Fatalf("expected loop to stop at first failing hook; got %d calls", calls)
	}
}

// hookSecEdge carries the tag shapes the merge-back must respect: a
// non-camelCase json tag (userId) and a json:"-" skipped field.
type hookSecEdge struct {
	ID     string `json:"id,omitempty"`
	UserID string `json:"userId,omitempty"`
	Secret string `json:"-"`
	Title  string `json:"title,omitempty"`
}

// TestTypedHook_SkippedFieldNeverMerged: a field tagged json:"-" is never
// written back into the payload map, whatever the hook does to it. The
// merge path is the boundary between a typed hook's private bookkeeping
// and the body the crud layer persists/serialises; a skipped field landing
// there would persist data the model explicitly marks non-serialisable.
func TestTypedHook_SkippedFieldNeverMerged(t *testing.T) {
	body := map[string]any{"title": "t"}
	var v hookSecEdge
	if err := unmarshalHookPayload(body, &v); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	before := v
	v.Secret = "supersecret"
	if err := mergeStructIntoMap(&before, &v, body); err != nil {
		t.Fatalf("merge: %v", err)
	}
	if got, ok := body["secret"]; ok {
		t.Errorf("SECURITY: [typed-hooks] json:\"-\" field leaked into the payload map as %q", got)
	}
	if len(body) != 1 {
		t.Errorf("body = %v, want only the original key (no widening)", body)
	}
}

// TestTypedHook_JSONTagHonoredOnWriteBack: the write-back key comes from
// the field's json tag re-snake-cased (userId → user_id), so a typed hook's
// mutation lands on the same column the untyped path reads. A mismatch
// would silently no-op the hook's override.
func TestTypedHook_JSONTagHonoredOnWriteBack(t *testing.T) {
	body := map[string]any{"user_id": "u1"}
	var v hookSecEdge
	if err := unmarshalHookPayload(body, &v); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if v.UserID != "u1" {
		t.Fatalf("UserID = %q, want the snake_case source key mapped through the camelCase tag", v.UserID)
	}
	before := v
	v.UserID = "u2"
	if err := mergeStructIntoMap(&before, &v, body); err != nil {
		t.Fatalf("merge: %v", err)
	}
	if body["user_id"] != "u2" {
		t.Errorf("body[user_id] = %v, want u2 (tag-derived key, snake-cased)", body["user_id"])
	}
}

// TestTypedHook_UnknownKeysNeitherBreakNorEcho: keys the typed model does
// not declare are ignored on the way in and are not re-emitted on the way
// back — the hook sees the model's view, and the persisted body keeps
// exactly what it had.
func TestTypedHook_UnknownKeysNeitherBreakNorEcho(t *testing.T) {
	body := map[string]any{"title": "t", "hax": map[string]any{"injected": true}}
	var v hookSecEdge
	if err := unmarshalHookPayload(body, &v); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	before := v
	v.Title = "changed" // touch one known field
	if err := mergeStructIntoMap(&before, &v, body); err != nil {
		t.Fatalf("merge: %v", err)
	}
	if body["title"] != "changed" {
		t.Errorf("body[title] = %v, want changed", body["title"])
	}
	// The unknown key survives as-is (it was already in the body) but the
	// merge must not have touched or duplicated it under another casing.
	hax, ok := body["hax"].(map[string]any)
	if !ok || hax["injected"] != true {
		t.Errorf("body[hax] = %v, want the original unknown value untouched", body["hax"])
	}
	if _, ok := body["Hax"]; ok {
		t.Error("merge re-emitted the unknown key under a second casing")
	}
}

// TestTypedHook_TypeConfusedPayloadFailsClosed: a payload whose value
// cannot unmarshal into *T must surface as an ERROR from every typed-hook
// surface (Before/After × Create/Update) with the callback never invoked —
// the hook must not run against a silently zero-valued struct while the
// request body said something else. Attack shape: a client sends a string
// where the model declares a number (or vice versa).
func TestTypedHook_TypeConfusedPayloadFailsClosed(t *testing.T) {
	type shape struct {
		N int `json:"n,omitempty"`
	}
	surfaces := []struct {
		name string
		reg  func(app *App, fn func(context.Context, *shape) error)
		fire func(app *App) error
	}{
		{"OnBeforeCreate", func(a *App, fn func(context.Context, *shape) error) {
			OnBeforeCreate(a, "edges", fn)
		}, func(a *App) error {
			return a.HookRegistry("edges").ExecuteHooks(context.Background(), hook.BeforeCreate, map[string]any{"n": "not-a-number"})
		}},
		{"OnAfterCreate", func(a *App, fn func(context.Context, *shape) error) {
			OnAfterCreate(a, "edges", fn)
		}, func(a *App) error {
			return a.HookRegistry("edges").ExecuteHooks(context.Background(), hook.AfterCreate, map[string]any{"n": "not-a-number"})
		}},
		{"OnBeforeUpdate", func(a *App, fn func(context.Context, *shape) error) {
			OnBeforeUpdate(a, "edges", fn)
		}, func(a *App) error {
			return a.HookRegistry("edges").ExecuteHooks(context.Background(), hook.BeforeUpdate, map[string]any{"n": []any{1, 2}})
		}},
		{"OnAfterUpdate", func(a *App, fn func(context.Context, *shape) error) {
			OnAfterUpdate(a, "edges", fn)
		}, func(a *App) error {
			return a.HookRegistry("edges").ExecuteHooks(context.Background(), hook.AfterUpdate, map[string]any{"n": false})
		}},
	}
	for _, s := range surfaces {
		t.Run(s.name, func(t *testing.T) {
			app := NewApp(WithoutDefaultMiddleware())
			invoked := false
			s.reg(app, func(context.Context, *shape) error {
				invoked = true
				return nil
			})
			err := s.fire(app)
			if err == nil {
				t.Fatalf("SECURITY: [typed-hooks] %s accepted a type-confused payload (n as wrong JSON type)", s.name)
			}
			if invoked {
				t.Error("SECURITY: [typed-hooks] callback ran on a type-confused payload (would see a zero-valued struct, not the body)")
			}
		})
	}
}
