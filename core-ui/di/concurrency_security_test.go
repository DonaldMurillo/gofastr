package di

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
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

type Logger struct{ Prefix string }
type Database struct{ DSN string }
type Config struct{ Env string }
type UserService struct {
	Log *Logger   `inject:""`
	DB  *Database `inject:""`
}

type Store interface{ Get(key string) string }
type MemoryStore struct{ data map[string]string }

func (m *MemoryStore) Get(key string) string { return m.data[key] }

type Greeter interface{ Greet(name string) string }
type FormalGreeter struct{}

func (FormalGreeter) Greet(name string) string { return "Good day, " + name }

type ServiceWithGreeter struct {
	G Greeter `inject:""`
}
type CartRepository struct {
	Store Store `inject:""`
}
type CartService struct {
	Repo *CartRepository `inject:""`
	Log  *Logger         `inject:""`
}
type stringer string

func (s stringer) String() string { return string(s) }

type baseServices struct {
	Log *Logger `inject:""`
}
type SharedServices struct {
	DB *Database `inject:""`
}
type pageWithEmbeds struct {
	baseServices
	*SharedServices
	Cfg *Config `inject:""`
}
type hiddenServices struct {
	Log *Logger `inject:""`
}
type pageWithHiddenPtr struct{ *hiddenServices }
type selfEmbed struct {
	*selfEmbed
	Log *Logger `inject:""`
}

func mustProvide(t *testing.T, c *Container, v any) {
	t.Helper()
	if err := c.Provide(v); err != nil {
		t.Fatalf("Provide: %v", err)
	}
}

func mustResolve[T any](t *testing.T, c *Container) T {
	t.Helper()
	var out T
	if err := c.Resolve(&out); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return out
}

func TestDI_ConstructorReturnsSingleton(t *testing.T) {
	c := NewContainer()
	calls := 0
	mustProvide(t, c, func() *Logger { calls++; return &Logger{Prefix: "test"} })
	if l1, l2 := mustResolve[*Logger](t, c), mustResolve[*Logger](t, c); l1 != l2 || calls != 1 {
		t.Fatalf("l1=%p l2=%p calls=%d", l1, l2, calls)
	}
}

func TestDI_ConstructorOutputUsedAsValue(t *testing.T) {
	c := NewContainer()
	mustProvide(t, c, func() *Database { return &Database{DSN: "postgres://localhost:5432/testdb"} })
	if db := mustResolve[*Database](t, c); db.DSN != "postgres://localhost:5432/testdb" {
		t.Errorf("got %q", db.DSN)
	}
}

func TestDI_DirectValueResolve(t *testing.T) {
	c, log := NewContainer(), &Logger{Prefix: "direct"}
	mustProvide(t, c, log)
	if got := mustResolve[*Logger](t, c); got != log {
		t.Error("resolved value should be exact pointer")
	}
}

func TestDI_DirectValueIsSingleton(t *testing.T) {
	c := NewContainer()
	mustProvide(t, c, &Config{Env: "production"})
	if mustResolve[*Config](t, c) != mustResolve[*Config](t, c) {
		t.Error("direct value should resolve to same instance")
	}
}

func TestDI_InjectFillsTaggedFields(t *testing.T) {
	c := NewContainer()
	mustProvide(t, c, &Logger{Prefix: "svc"})
	mustProvide(t, c, &Database{DSN: "postgres://localhost/db"})
	svc := &UserService{}
	if err := c.Inject(svc); err != nil {
		t.Fatalf("Inject: %v", err)
	}
	if svc.Log == nil || svc.Log.Prefix != "svc" || svc.DB == nil || svc.DB.DSN != "postgres://localhost/db" {
		t.Fatalf("unexpected injected svc: %+v", svc)
	}
}

func TestDI_InjectSkipsUntaggedFields(t *testing.T) {
	type Mixed struct {
		Log  *Logger `inject:""`
		Name string
	}
	c := NewContainer()
	mustProvide(t, c, &Logger{Prefix: "mixed"})
	m := &Mixed{Name: "original"}
	_ = c.Inject(m)
	if m.Log == nil || m.Log.Prefix != "mixed" || m.Name != "original" {
		t.Fatalf("unexpected mixed: %+v", m)
	}
}

func TestDI_InjectErrorsOnMissingProvider(t *testing.T) {
	type Partial struct {
		Log *Logger   `inject:""`
		DB  *Database `inject:""`
	}
	c := NewContainer()
	mustProvide(t, c, &Logger{Prefix: "partial"})
	if err := c.Inject(&Partial{}); err == nil || !strings.Contains(err.Error(), "no provider") {
		t.Fatalf("got %v, want 'no provider'", err)
	}
}

func TestDI_ResolveUnregisteredType(t *testing.T) {
	var db *Database
	if err := NewContainer().Resolve(&db); err == nil || !strings.Contains(err.Error(), "no provider") {
		t.Fatalf("got %v, want 'no provider'", err)
	}
}

func TestDI_ProvideNil(t *testing.T) {
	if err := NewContainer().Provide(nil); err == nil {
		t.Error("providing nil should error")
	}
}

func TestDI_ProvideMultiReturnFunc(t *testing.T) {
	err := NewContainer().Provide(func() (*Logger, error) { return &Logger{}, nil })
	if err == nil || !strings.Contains(err.Error(), "exactly one value") {
		t.Fatalf("got %v, want 'exactly one value'", err)
	}
}

func TestDI_ResolveNonPointer(t *testing.T) {
	if err := NewContainer().Resolve("not a pointer"); err == nil {
		t.Error("resolving non-pointer should error")
	}
}

func TestDI_ResolveNilPointer(t *testing.T) {
	var db *Database
	if err := NewContainer().Resolve(db); err == nil {
		t.Error("resolving nil pointer should error")
	}
}

func TestDI_InjectNonStruct(t *testing.T) {
	x := 42
	if err := NewContainer().Inject(&x); err == nil {
		t.Error("injecting non-struct should error")
	}
}

func TestDI_InjectNilPointer(t *testing.T) {
	var svc *UserService
	if err := NewContainer().Inject(svc); err == nil {
		t.Error("injecting nil pointer should error")
	}
}

func TestDI_InterfaceRegistration(t *testing.T) {
	c := NewContainer()
	mustProvide(t, c, func() Store { return &MemoryStore{data: map[string]string{"foo": "bar"}} })
	if s := mustResolve[Store](t, c); s.Get("foo") != "bar" {
		t.Error("resolved interface failed")
	}
}

func TestDI_InterfaceSingleton(t *testing.T) {
	c, calls := NewContainer(), 0
	mustProvide(t, c, func() Store { calls++; return &MemoryStore{data: map[string]string{"k": "v"}} })
	if mustResolve[Store](t, c) != mustResolve[Store](t, c) || calls != 1 {
		t.Fatalf("interface not singleton: calls=%d", calls)
	}
}

func TestDI_InjectInterfaceField(t *testing.T) {
	c := NewContainer()
	mustProvide(t, c, func() Greeter { return FormalGreeter{} })
	svc := &ServiceWithGreeter{}
	if err := c.Inject(svc); err != nil || svc.G.Greet("World") != "Good day, World" {
		t.Fatalf("Inject=%v G=%v", err, svc.G)
	}
}

func TestDI_NestedInjection(t *testing.T) {
	c := NewContainer()
	mustProvide(t, c, func() Store { return &MemoryStore{data: map[string]string{}} })
	mustProvide(t, c, &Logger{Prefix: "cart"})
	repo := &CartRepository{}
	_ = c.Inject(repo)
	if repo.Store == nil {
		t.Error("nested struct field should be injected")
	}
	svc := &CartService{}
	_ = c.Inject(svc)
	mustProvide(t, c, repo)
	_ = c.Inject(svc)
	if svc.Log == nil {
		t.Error("top-level inject field should be filled")
	}
}

func TestDI_NonPointerValue(t *testing.T) {
	c := NewContainer()
	mustProvide(t, c, Config{Env: "staging"})
	if cfg := mustResolve[Config](t, c); cfg.Env != "staging" {
		t.Errorf("got %q", cfg.Env)
	}
}

func TestDI_ConstructorReturningValueType(t *testing.T) {
	c := NewContainer()
	mustProvide(t, c, func() Config { return Config{Env: "from-constructor"} })
	if cfg := mustResolve[Config](t, c); cfg.Env != "from-constructor" {
		t.Errorf("got %q", cfg.Env)
	}
}

func TestDI_ConstructorReturningErrorType(t *testing.T) {
	c := NewContainer()
	mustProvide(t, c, func() error { return errors.New("test error") })
	if err := mustResolve[error](t, c); err.Error() != "test error" {
		t.Errorf("got %q", err)
	}
}

func TestDI_FmtStringer(t *testing.T) {
	c := NewContainer()
	mustProvide(t, c, func() fmt.Stringer { return stringer("hello") })
	if s := mustResolve[fmt.Stringer](t, c); s.String() != "hello" {
		t.Errorf("got %q", s.String())
	}
}

func TestDI_ProvideRefusesParameters(t *testing.T) {
	c := NewContainer()
	if err := c.Provide(func(prefix string) *Logger { return &Logger{Prefix: prefix} }); err == nil || !strings.Contains(err.Error(), "no parameters") {
		t.Fatalf("got %v, want no-parameters refusal", err)
	}
	var l *Logger
	if err := c.Resolve(&l); err == nil {
		t.Fatal("refused constructor was registered")
	}
}

func TestDI_ProvideAfterResolveRefused(t *testing.T) {
	c := NewContainer()
	mustProvide(t, c, func() *Logger { return &Logger{Prefix: "first"} })
	mustProvide(t, c, func() *Logger { return &Logger{Prefix: "second"} })
	l := mustResolve[*Logger](t, c)
	if l.Prefix != "second" {
		t.Fatalf("got %+v, want second", l)
	}
	if err := c.Provide(func() *Logger { return &Logger{Prefix: "third"} }); err == nil || !strings.Contains(err.Error(), "already has a value") {
		t.Fatalf("Provide after resolve = %v", err)
	}
	if err := c.Provide(&Logger{Prefix: "value"}); err == nil {
		t.Fatal("value Provide after resolve was accepted")
	}
	if again := mustResolve[*Logger](t, c); again != l {
		t.Fatalf("got %+v, want first instance", again)
	}
}

func TestInjectFillsEmbeddedFields(t *testing.T) {
	c := NewContainer()
	mustProvide(t, c, &Logger{Prefix: "base"})
	mustProvide(t, c, &Database{DSN: "db"})
	mustProvide(t, c, &Config{Env: "test"})
	p := &pageWithEmbeds{}
	if err := c.Inject(p); err != nil {
		t.Fatalf("Inject: %v", err)
	}
	if p.Log == nil || p.Log.Prefix != "base" || p.SharedServices == nil || p.DB == nil || p.DB.DSN != "db" || p.Cfg == nil {
		t.Fatalf("unexpected embedded inject: %+v", p)
	}
}

func TestInjectRefusesNilHiddenEmbed(t *testing.T) {
	c := NewContainer()
	mustProvide(t, c, &Logger{})
	if err := c.Inject(&pageWithHiddenPtr{}); err == nil {
		t.Fatal("Inject left nil unexported embedded pointer without error")
	}
}

func TestInjectSelfEmbedTerminates(t *testing.T) {
	if n := InjectTagCount(reflect.TypeOf(selfEmbed{})); n != 1 {
		t.Fatalf("InjectTagCount = %d, want 1", n)
	}
	c := NewContainer()
	mustProvide(t, c, &Logger{})
	s := &selfEmbed{}
	if err := c.Inject(s); err != nil || s.Log == nil {
		t.Fatalf("Inject=%v Log=%v", err, s.Log)
	}
}

func TestInjectTagCountSeesEmbeds(t *testing.T) {
	if n := InjectTagCount(reflect.TypeOf(pageWithEmbeds{})); n != 3 {
		t.Fatalf("InjectTagCount = %d, want 3", n)
	}
}
