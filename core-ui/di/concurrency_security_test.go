package di

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type nestedDB struct{ dsn string }
type nestedRepo struct{ db *nestedDB }
type nestedScreen struct {
	Repo *nestedRepo `inject:""`
}

type redNilSvc interface{ N() int }
type redNilImpl struct{ n int }

func (i redNilImpl) N() int { return i.n }

type redNilHolder struct {
	S redNilSvc `inject:""`
}

func within(t *testing.T, name string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s deadlocked", name)
	}
}

func redNilCall(t *testing.T, call string, f func() error) (err error, panicked any) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			panicked = r
			t.Errorf("SECURITY: [di-nil-provider-panic] %s panicked (%v) on nil interface singleton", call, r)
		}
	}()
	return f(), nil
}

func TestInjectConcurrentColdStart(t *testing.T) {
	type svc struct{ n int }
	type screen struct {
		S *svc `inject:""`
	}
	c := NewContainer()
	mustProvide(t, c, func() *svc { return &svc{n: 42} })
	var wg sync.WaitGroup
	for range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var sc screen
			if err := c.Inject(&sc); err != nil || sc.S == nil || sc.S.n != 42 {
				t.Errorf("Inject err=%v sc=%+v", err, sc.S)
			}
		}()
	}
	wg.Wait()
}

func TestInjectUnexportedFieldErrors(t *testing.T) {
	type hidden struct {
		db *Database `inject:""`
	}
	cached := NewContainer()
	mustProvide(t, cached, &Database{DSN: "cached"})
	_ = mustResolve[*Database](t, cached)

	lazy := NewContainer()
	mustProvide(t, lazy, func() *Database { return &Database{DSN: "lazy"} })

	for _, tc := range []struct {
		name string
		c    *Container
	}{{"resolved-cache branch", cached}, {"lazy-provider branch", lazy}} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("SECURITY: [di-unexported] Inject panicked (%v)", r)
				}
			}()
			if err := tc.c.Inject(&hidden{}); err == nil {
				t.Errorf("SECURITY: [di-unexported] Inject accepted unsettable unexported field")
			}
		})
	}
}

func TestFactoryResolvesDependency(t *testing.T) {
	newContainer := func() *Container {
		c := NewContainer()
		mustProvide(t, c, func() *nestedDB { return &nestedDB{dsn: "x"} })
		mustProvide(t, c, func() *nestedRepo {
			var db *nestedDB
			if err := c.Resolve(&db); err != nil {
				t.Errorf("nested Resolve: %v", err)
			}
			return &nestedRepo{db: db}
		})
		return c
	}
	t.Run("resolve", func(t *testing.T) {
		c := newContainer()
		var repo *nestedRepo
		within(t, "Resolve", func() {
			if err := c.Resolve(&repo); err != nil {
				t.Errorf("Resolve: %v", err)
			}
		})
		if repo == nil || repo.db == nil || repo.db.dsn != "x" {
			t.Fatalf("repo = %+v", repo)
		}
	})
	t.Run("inject", func(t *testing.T) {
		c := newContainer()
		var s nestedScreen
		within(t, "Inject", func() {
			if err := c.Inject(&s); err != nil {
				t.Errorf("Inject: %v", err)
			}
		})
		if s.Repo == nil || s.Repo.db == nil {
			t.Fatalf("screen = %+v", s)
		}
	})
}

func TestColdResolveCallsFactoryOnce(t *testing.T) {
	c := NewContainer()
	var calls atomic.Int32
	release := make(chan struct{})
	mustProvide(t, c, func() *nestedDB {
		calls.Add(1)
		<-release
		return &nestedDB{dsn: "once"}
	})
	const n = 8
	got := make([]*nestedDB, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i%2 == 0 {
				if err := c.Resolve(&got[i]); err != nil {
					t.Errorf("Resolve: %v", err)
				}
				return
			}
			var s struct {
				DB *nestedDB `inject:""`
			}
			if err := c.Inject(&s); err != nil {
				t.Errorf("Inject: %v", err)
			}
			got[i] = s.DB
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	within(t, "concurrent resolve", wg.Wait)
	if calls.Load() != 1 {
		t.Fatalf("constructor ran %d times, want 1", calls.Load())
	}
	for i, v := range got {
		if v != got[0] {
			t.Fatalf("caller %d got %p, want %p", i, v, got[0])
		}
	}
}

func TestPanickingFactoryReleasesBuild(t *testing.T) {
	c := NewContainer()
	var calls atomic.Int32
	mustProvide(t, c, func() *nestedDB {
		if calls.Add(1) == 1 {
			panic("first boot fails")
		}
		return &nestedDB{dsn: "second"}
	})
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("first Resolve did not panic")
			}
		}()
		var db *nestedDB
		_ = c.Resolve(&db)
	}()
	var db *nestedDB
	within(t, "Resolve after panic", func() {
		if err := c.Resolve(&db); err != nil {
			t.Errorf("Resolve: %v", err)
		}
	})
	if db == nil || db.dsn != "second" {
		t.Fatalf("db = %+v, want second", db)
	}
}

func TestWaiterOnPanickedBuildErrs(t *testing.T) {
	c := NewContainer()
	building, release := make(chan struct{}), make(chan struct{})
	var started sync.Once
	mustProvide(t, c, func() *nestedDB {
		started.Do(func() { close(building) })
		<-release
		panic("boot fails")
	})
	go func() {
		defer func() { _ = recover() }()
		var db *nestedDB
		_ = c.Resolve(&db)
	}()
	<-building
	waited := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				waited <- fmt.Errorf("waiter panicked: %v", r)
			}
		}()
		var db *nestedDB
		if err := c.Resolve(&db); err != nil {
			waited <- nil
			return
		}
		waited <- fmt.Errorf("waiter Resolve = nil with db %v", db)
	}()
	time.Sleep(50 * time.Millisecond)
	close(release)
	select {
	case err := <-waited:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiter never returned")
	}
}

func TestDiRedNilProviderErrors(t *testing.T) {
	t.Run("lazy-provider branch", func(t *testing.T) {
		c := NewContainer()
		mustProvide(t, c, func() redNilSvc { return nil })
		var h redNilHolder
		if err, pan := redNilCall(t, "Inject (lazy-provider branch)", func() error { return c.Inject(&h) }); pan == nil && err == nil {
			t.Errorf("SECURITY: [di-nil-provider-panic] Inject silently accepted nil interface singleton")
		}
	})
	t.Run("resolve does not poison the cache", func(t *testing.T) {
		c := NewContainer()
		mustProvide(t, c, func() redNilSvc { return nil })
		var out redNilSvc
		if err, pan := redNilCall(t, "Resolve", func() error { return c.Resolve(&out) }); pan == nil && err == nil {
			t.Errorf("SECURITY: [di-nil-provider-panic] Resolve silently accepted nil interface singleton")
		}
		mustProvide(t, c, func() redNilSvc { return redNilImpl{n: 7} })
		var h redNilHolder
		herr, hpan := redNilCall(t, "Inject after corrected Provide", func() error { return c.Inject(&h) })
		if hpan == nil && (herr != nil || h.S == nil || h.S.N() != 7) {
			t.Errorf("SECURITY: [di-nil-provider-panic] corrected provider failed: err=%v S=%+v", herr, h.S)
		}
	})
	t.Run("resolved-cache branch", func(t *testing.T) {
		c := NewContainer()
		mustProvide(t, c, func() redNilSvc { return nil })
		var prime, warm redNilHolder
		_, _ = redNilCall(t, "Inject (prime, lazy branch)", func() error { return c.Inject(&prime) })
		if err, pan := redNilCall(t, "Inject (resolved-cache branch)", func() error { return c.Inject(&warm) }); pan == nil && err == nil {
			t.Errorf("SECURITY: [di-nil-provider-panic] Inject served cached nil interface singleton")
		}
	})
}

func TestProvideRefusesBuildingType(t *testing.T) {
	type service struct{ name string }
	for _, direct := range []bool{false, true} {
		t.Run(map[bool]string{false: "factory", true: "value"}[direct], func(t *testing.T) {
			container := NewContainer()
			started, release := make(chan struct{}), make(chan struct{})
			original := &service{name: "original"}
			mustProvide(t, container, func() *service {
				close(started)
				<-release
				return original
			})
			finished := make(chan error, 1)
			var first *service
			go func() { finished <- container.Resolve(&first) }()
			<-started
			var replacement any = func() *service { return &service{name: "replacement"} }
			if direct {
				replacement = &service{name: "replacement"}
			}
			err := container.Provide(replacement)
			close(release)
			if err == nil {
				t.Error("Provide accepted replacement while building")
			}
			if err := <-finished; err != nil {
				t.Fatal(err)
			}
			if second := mustResolve[*service](t, container); first != original || second != original {
				t.Fatalf("singleton identity changed: first=%p second=%p want=%p", first, second, original)
			}
		})
	}
}
