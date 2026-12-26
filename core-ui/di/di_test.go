package di

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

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
