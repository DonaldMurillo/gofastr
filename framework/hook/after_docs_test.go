package hook

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHookErrorDocs(t *testing.T) {
	source, err := os.ReadFile("hook.go")
	if err != nil {
		t.Fatal(err)
	}
	_, comment, _ := strings.Cut(string(source), "// HookFunc ")
	comment, _, _ = strings.Cut(comment, "type HookFunc")
	for _, want := range []string{"roll back", "read", "error"} {
		if !strings.Contains(comment, want) {
			t.Errorf("HookFunc godoc lacks %q: %s", want, comment)
		}
	}
	if strings.Contains(comment, "or log the failure") {
		t.Fatal("HookFunc godoc must not describe After errors as log-only")
	}
}

// ---------------------------------------------------------------------------
// Property: ExecuteHooks runs hooks in REGISTRATION order and stops at the
// first error — a failing hook vetoes the operation, later hooks never run.
// ---------------------------------------------------------------------------

func TestExecuteHooksStopsAtFirstError(t *testing.T) {
	hr := NewHookRegistry()
	var order []string
	hr.RegisterHook(BeforeCreate, func(context.Context, any) error {
		order = append(order, "first")
		return nil
	})
	hr.RegisterHook(BeforeCreate, func(context.Context, any) error {
		order = append(order, "second")
		return errors.New("veto")
	})
	hr.RegisterHook(BeforeCreate, func(context.Context, any) error {
		order = append(order, "third")
		return nil
	})

	err := hr.ExecuteHooks(context.Background(), BeforeCreate, map[string]any{})
	if err == nil || err.Error() != "veto" {
		t.Fatalf("err = %v, want the second hook's error", err)
	}
	if len(order) != 2 || order[0] != "first" || order[1] != "second" {
		t.Errorf("execution order = %v, want [first second] (stop at first error)", order)
	}
}

func TestConverterRunsInBulkToo(t *testing.T) {
	hr := NewHookRegistry()
	var ran []string
	say := func(what string, err error) HookFunc {
		return func(context.Context, any) error { ran = append(ran, what); return err }
	}
	hr.RegisterHook(BeforeUpdate, say("hook", nil))
	hr.RegisterConverter(say("converter", nil))
	for _, hookType := range []HookType{BeforeCreate, BeforeUpdate} {
		if err := hr.ExecuteHooks(t.Context(), hookType, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := hr.Convert(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ran, " "); got != "converter hook converter converter" {
		t.Errorf("ran %q", got)
	}

	hr.RegisterConverter(say("refuses", errors.New("veto")))
	hr.RegisterConverter(func(context.Context, any) error { panic("never reached") })
	if err := hr.Convert(t.Context(), nil); err == nil || err.Error() != "veto" {
		t.Errorf("err = %v, want the second converter's", err)
	}
	panics := NewHookRegistry()
	panics.RegisterConverter(func(context.Context, any) error { panic("boom") })
	var pe *PanicError
	if err := panics.Convert(t.Context(), nil); !errors.As(err, &pe) {
		t.Errorf("err = %v, want a *PanicError", err)
	}
}

// ---------------------------------------------------------------------------
// Property: a panicking hook NEVER escapes ExecuteHooks — every panic shape
// a third-party hook can throw is converted to an error, and the registry
// stays usable afterwards (the next ExecuteHooks runs normally).
// ---------------------------------------------------------------------------

// Package-level nils so the panic shapes below are runtime faults the
// analyzers cannot prove at compile time (that is the point: a hook
// author's real nil bug looks exactly like this).
var (
	nilIntForPanic *int
	nilMapForPanic map[string]string
)

func TestExecuteHooksRecoversPanicShapes(t *testing.T) {
	shapes := []struct {
		name string
		fire func()
	}{
		{"string", func() { panic("boom") }},
		{"error", func() { panic(errors.New("boom")) }},
		{"nil-deref", func() { _ = *nilIntForPanic }},
		{"nil-map-write", func() { nilMapForPanic["x"] = "y" }},
	}
	for _, s := range shapes {
		t.Run(s.name, func(t *testing.T) {
			assertHookPanicShapeRecovered(t, s.fire)
		})
	}
}

func assertHookPanicShapeRecovered(t *testing.T, fire func()) {
	t.Helper()
	hr := NewHookRegistry()
	hr.RegisterHook(AfterUpdate, func(context.Context, any) error {
		fire()
		return nil
	})
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("SECURITY: [hook] panic escaped ExecuteHooks: %v", r)
			}
		}()
		err = hr.ExecuteHooks(context.Background(), AfterUpdate, map[string]any{})
	}()
	if err == nil {
		t.Fatal("expected the recovered panic as an error")
	}
	// Typed, so a caller that answers a Before hook's refusal with
	// its text can tell a fault from a refusal (crud answers 500).
	if _, ok := errors.AsType[*PanicError](err); !ok {
		t.Errorf("recovered panic = %T, want *PanicError", err)
	}
	// Returned error carries only the panic's Go type, never the payload.
	if strings.Contains(err.Error(), "boom") {
		t.Errorf("SECURITY: PanicError.Error() leaked panic payload: %q", err.Error())
	}
	assertRegistryUsableAfterPanic(t, hr)
}

func assertRegistryUsableAfterPanic(t *testing.T, hr *HookRegistry) {
	t.Helper()
	ran := false
	hr.RegisterHook(AfterCreate, func(context.Context, any) error {
		ran = true
		return nil
	})
	if err := hr.ExecuteHooks(context.Background(), AfterCreate, map[string]any{}); err != nil {
		t.Fatalf("ExecuteHooks on a healthy type after a recovered panic: %v", err)
	}
	if !ran {
		t.Error("hook registered after a panic never ran (registry wedged)")
	}
}

// ---------------------------------------------------------------------------
// Property: HooksFor hands out a COPY — a caller mutating the returned slice
// (or a hook list captured mid-run) cannot inject into or remove from the
// registry's live execution set.
// ---------------------------------------------------------------------------

func TestHooksForReturnsDefensiveCopy(t *testing.T) {
	hr := NewHookRegistry()
	hr.RegisterHook(BeforeDelete, func(context.Context, any) error { return nil })

	if empty := hr.HooksFor(AfterDelete); empty == nil || len(empty) != 0 {
		t.Fatalf("HooksFor on an unregistered type = %#v, want a non-nil empty slice", empty)
	}

	got := hr.HooksFor(BeforeDelete)
	got[0] = func(context.Context, any) error {
		t.Error("SECURITY: [hook] injected hook via mutated HooksFor slice ran")
		return nil
	}

	if err := hr.ExecuteHooks(context.Background(), BeforeDelete, "id"); err != nil {
		t.Fatalf("ExecuteHooks: %v", err)
	}
	if live := hr.HooksFor(BeforeDelete); len(live) != 1 {
		t.Errorf("registry holds %d hooks after caller-side mutation, want 1", len(live))
	}
}

// ---------------------------------------------------------------------------
// Property: a hook may register another hook DURING execution (the doc's
// re-entrancy scenario — kiln's build-mode runtime does this against a live
// server). The run must not deadlock, must not run the newcomer mid-pass,
// and the newcomer must fire on the next ExecuteHooks.
// ---------------------------------------------------------------------------

func TestRegisterDuringExecuteIsSafe(t *testing.T) {
	hr := NewHookRegistry()
	newcomerRan := false
	release := make(chan struct{})
	started := make(chan struct{})

	var once sync.Once
	hr.RegisterHook(BeforeCreate, func(context.Context, any) error {
		once.Do(func() { close(started) })
		<-release // hold the snapshot run open while the registration lands
		return nil
	})

	done := make(chan error, 1)
	go func() {
		done <- hr.ExecuteHooks(context.Background(), BeforeCreate, map[string]any{})
	}()

	<-started
	hr.RegisterHook(BeforeCreate, func(context.Context, any) error {
		newcomerRan = true
		return nil
	})
	close(release)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ExecuteHooks during concurrent registration: %v", err)
		}
	case <-waitDeadline():
		t.Fatal("SECURITY: [hook] ExecuteHooks deadlocked on registration mid-run")
	}
	if newcomerRan {
		t.Error("hook registered mid-pass ran in the SAME pass (snapshot semantics violated)")
	}
	if err := hr.ExecuteHooks(context.Background(), BeforeCreate, map[string]any{}); err != nil {
		t.Fatalf("second ExecuteHooks: %v", err)
	}
	if !newcomerRan {
		t.Error("mid-pass-registered hook never ran on the next pass")
	}
}

// ---------------------------------------------------------------------------
// Property: ExecuteHooks on a type with no registrations is a nil-error
// no-op — the common case for every entity without hooks.
// ---------------------------------------------------------------------------

func TestExecuteHooksUnregisteredTypeNoop(t *testing.T) {
	hr := NewHookRegistry()
	for _, typ := range []HookType{BeforeCreate, AfterCreate, BeforeUpdate, AfterUpdate, BeforeDelete, AfterDelete, BeforeList, AfterList, BeforeGet, AfterGet} {
		if err := hr.ExecuteHooks(context.Background(), typ, map[string]any{}); err != nil {
			t.Errorf("ExecuteHooks(%d) on empty registry = %v, want nil", typ, err)
		}
	}
}

// waitDeadline is the watchdog timeout for the re-entrancy test's select.
func waitDeadline() <-chan time.Time {
	return time.After(2 * time.Second)
}

func TestHookTypeStringsAreStableAndDistinct(t *testing.T) {
	// These strings are manifest keys. Changing one silently invalidates
	// every recorded coverage entry for that lifecycle point, so they are
	// pinned here rather than left to a switch nobody re-reads.
	want := map[HookType]string{
		BeforeCreate: "beforecreate", AfterCreate: "aftercreate",
		BeforeUpdate: "beforeupdate", AfterUpdate: "afterupdate",
		BeforeDelete: "beforedelete", AfterDelete: "afterdelete",
		BeforeList: "beforelist", AfterList: "afterlist",
		BeforeGet: "beforeget", AfterGet: "afterget",
	}
	seen := map[string]HookType{}
	for hookType, name := range want {
		if got := hookType.String(); got != name {
			t.Errorf("HookType(%d).String() = %q, want %q", hookType, got, name)
		}
		if prior, dup := seen[name]; dup {
			t.Errorf("%q is shared by HookType(%d) and HookType(%d)", name, prior, hookType)
		}
		seen[name] = hookType
	}
	if got := HookType(99).String(); got != "unknown" {
		t.Errorf("unknown hook type = %q", got)
	}
}

func TestObserverFiresOnlyForRegisteredHooks(t *testing.T) {
	t.Cleanup(func() { SetObserver(nil) })

	var mu sync.Mutex
	var fired []Firing
	SetObserver(func(f Firing) {
		mu.Lock()
		defer mu.Unlock()
		fired = append(fired, f)
	})

	reg := NewHookRegistry()
	reg.SetLabel("posts")
	if got := reg.Label(); got != "posts" {
		t.Fatalf("Label() = %q", got)
	}
	reg.RegisterHook(AfterCreate, func(ctx context.Context, data any) error { return nil })

	// A lifecycle point with nothing registered: ExecuteHooks runs on
	// every CRUD operation, so counting the call would credit an app with
	// no hooks at all with complete hook coverage.
	if err := reg.ExecuteHooks(context.Background(), BeforeDelete, nil); err != nil {
		t.Fatal(err)
	}
	if err := reg.ExecuteHooks(context.Background(), AfterCreate, nil); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(fired) != 1 {
		t.Fatalf("fired = %+v, want exactly the registered hook", fired)
	}
	if fired[0].Entity != "posts" || fired[0].Type != AfterCreate {
		t.Errorf("firing = %+v", fired[0])
	}
}

func TestObserverFiresEvenWhenTheHookFails(t *testing.T) {
	// The hook ran, that is what coverage records. Whether it returned
	// an error is the test's business, not the manifest's.
	t.Cleanup(func() { SetObserver(nil) })
	fired := 0
	SetObserver(func(Firing) { fired++ })

	reg := NewHookRegistry()
	reg.RegisterHook(BeforeCreate, func(ctx context.Context, data any) error {
		return errors.New("rejected")
	})
	if err := reg.ExecuteHooks(context.Background(), BeforeCreate, nil); err == nil {
		t.Fatal("expected the hook's error to surface")
	}
	if fired != 1 {
		t.Errorf("fired = %d, want 1", fired)
	}
}

func TestClearedObserverIsNotCalled(t *testing.T) {
	called := false
	SetObserver(func(Firing) { called = true })
	SetObserver(nil)

	reg := NewHookRegistry()
	reg.RegisterHook(AfterGet, func(ctx context.Context, data any) error { return nil })
	if err := reg.ExecuteHooks(context.Background(), AfterGet, nil); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Error("observer fired after being cleared")
	}
}

func TestExecuteHooksIsConcurrencySafeWithAnObserver(t *testing.T) {
	t.Cleanup(func() { SetObserver(nil) })
	var mu sync.Mutex
	count := 0
	SetObserver(func(Firing) {
		mu.Lock()
		count++
		mu.Unlock()
	})

	reg := NewHookRegistry()
	reg.SetLabel("widgets")
	reg.RegisterHook(BeforeList, func(ctx context.Context, data any) error { return nil })

	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			if err := reg.ExecuteHooks(context.Background(), BeforeList, nil); err != nil {
				t.Errorf("execute: %v", err)
			}
		})
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if count != 32 {
		t.Errorf("observed %d firings, want 32", count)
	}
}

// #669 (was #657): ExecuteHooks ran the installed observer inline with
// no recover, so a panicking observer tore down the request goroutine
// that fired the hook. The observer is host-installed code (the
// coverage recorder today, any tooling tomorrow); a fault in it must
// not take the operation with it. The hooks themselves still run.
func TestPanickingObserverDoesNotKillHookExecution(t *testing.T) {
	SetObserver(func(Firing) { panic("observer boom") })
	defer SetObserver(nil)

	hr := NewHookRegistry()
	ran := false
	hr.RegisterHook(BeforeCreate, func(ctx context.Context, data any) error {
		ran = true
		return nil
	})
	// A panic in the observer would cross this call and fail the test.
	if err := hr.ExecuteHooks(context.Background(), BeforeCreate, nil); err != nil {
		t.Fatalf("ExecuteHooks returned the observer's fault: %v", err)
	}
	if !ran {
		t.Fatal("the registered hook did not run after the observer panicked")
	}
}

func TestZeroValueHookRegistryRegisters(t *testing.T) {
	var registry HookRegistry
	var called bool
	registry.RegisterHook(BeforeGet, func(_ context.Context, _ any) error { called = true; return nil })
	if err := registry.ExecuteHooks(t.Context(), BeforeGet, nil); err != nil || !called {
		t.Fatalf("called=%v err=%v", called, err)
	}
}

func TestWhereClausesOwnArguments(t *testing.T) {
	args := []any{"original"}
	var list ListPayload
	var get GetPayload
	list.AddWhere("status = $1", args...)
	get.AddWhere("status = $1", args...)
	args[0] = "changed"
	if list.Where[0].Args[0] != "original" || get.Where[0].Args[0] != "original" {
		t.Fatal("editing the source arguments changed a registered clause")
	}
}
