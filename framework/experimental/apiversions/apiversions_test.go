package apiversions_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/experimental/apiversions"
)

var unsafeReplacements = []string{
	"javascript:alert(1)", "data:text/html,<svg/onload=1>", "file:///etc/passwd",
	"mailto:attacker@example.com", "//evil.example/upgrade", "https://example.com/%0d%0aX-Injected:1",
}

func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf(format, args...)
	}
}

func assertPanics(t *testing.T, wantSubstr string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected panic, got none")
		}
		if wantSubstr != "" {
			s, ok := r.(string)
			check(t, ok && strings.Contains(s, wantSubstr), "panic = %v, want %q", r, wantSubstr)
		}
	}()
	fn()
}

func serveDeprecated(sunset time.Time, replace string) *httptest.ResponseRecorder {
	r := router.New()
	v1 := apiversions.Version(r, "v1", apiversions.WithDeprecation(sunset, replace))
	v1.Use(v1.DeprecationMiddleware())
	v1.Router().Get("/test", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/test", nil))
	return rec
}

func checkSunset(t *testing.T, got string, want time.Time) {
	t.Helper()
	parsed, err := http.ParseTime(got)
	if err != nil || !parsed.Equal(want) {
		t.Fatalf("Sunset %q -> (%v, %v), want %s", got, parsed, err, want.UTC().Format(http.TimeFormat))
	}
}

func findField(t *testing.T, e *entity.Entity, name string) schema.Field {
	t.Helper()
	for _, f := range e.Config.Fields {
		if f.Name == name {
			return f
		}
	}
	t.Fatalf("no %s column", name)
	return schema.Field{}
}

func assertSameColumns(t *testing.T, a, b []schema.Field) {
	t.Helper()
	if len(a) != len(b) {
		t.Fatalf("column count = %d, want %d", len(a), len(b))
	}
	for i := range b {
		check(t, a[i].Name == b[i].Name, "column %d = %q, want %q", i, a[i].Name, b[i].Name)
	}
}

func TestVersionNormalize(t *testing.T) {
	for _, tt := range []struct{ in, want string }{{"v1", "v1"}, {"/v1", "v1"}, {"1", "v1"}, {"v2", "v2"}, {"2", "v2"}} {
		check(t, apiversions.Version(router.New(), tt.in).Prefix() == tt.want, "Version(%q)", tt.in)
	}
}

func TestVersionFullPrefix(t *testing.T) {
	check(t, apiversions.Version(router.New(), "v1").FullPrefix() == "/v1", "FullPrefix")
}

func TestVersionRoutesReachable(t *testing.T) {
	r, called := router.New(), false
	apiversions.Version(r, "v1").Router().Get("/ping", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/ping", nil))
	check(t, called, "handler not called")
}

func TestDeprecationMiddleware(t *testing.T) {
	rec := serveDeprecated(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), "/v2")
	check(t, rec.Header().Get("Deprecation") == "true" && rec.Header().Get("Sunset") != "" && rec.Header().Get("Link") == `</v2>; rel="successor-version"`, "headers=%v", rec.Header())
}

func TestVersionIsDeprecated(t *testing.T) {
	r := router.New()
	check(t, !apiversions.Version(r, "v1").IsDeprecated(), "v1 deprecated")
	check(t, apiversions.Version(r, "v2", apiversions.WithDeprecation(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), "/v3")).IsDeprecated(), "v2 not deprecated")
}

func TestDeprecationHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	apiversions.DeprecationHeaders(rec, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), "/v2")
	check(t, rec.Header().Get("Deprecation") == "true" && rec.Header().Get("Sunset") != "", "headers=%v", rec.Header())
}

func TestMultipleVersions(t *testing.T) {
	r := router.New()
	var called [2]bool
	for i, p := range []string{"v1", "v2"} {
		apiversions.Version(r, p).Router().Get("/orders", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			called[i] = true
			_, _ = w.Write([]byte(p + " orders"))
		}))
	}
	for i, path := range []string{"/v1/orders", "/v2/orders"} {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
		check(t, called[i], "%s not called", path)
	}
}

func TestProjectionSet(t *testing.T) {
	ps := apiversions.NewProjectionSet(
		&apiversions.Projection{Version: "v1", Include: []string{"id", "name"}},
		&apiversions.Projection{Version: "v2", Exclude: []string{"internal_notes"}},
	)
	p1 := ps.For("v1")
	check(t, p1 != nil && len(p1.Include) == 2 && ps.For("v2") != nil && ps.For("v3") == nil, "projection lookup mismatch")
}

func TestVersionRejectsGarbage(t *testing.T) {
	for _, in := range []string{"", "v1/admin", "v", "v1.2.3", "vabc", "v1-beta", "/"} {
		t.Run(in, func(t *testing.T) { assertPanics(t, "", func() { _ = apiversions.Version(router.New(), in) }) })
	}
}

func TestVersionPrefixRejectsSmuggling(t *testing.T) {
	for _, bad := range []string{"v1/admin", "v1/../v2", "../v1", "v1?x=1", "v1#frag", "v1 ", "v1%2fadmin"} {
		assertPanics(t, "", func() { _ = apiversions.Version(router.New(), bad) })
	}
}

func TestProjectionSetDefault(t *testing.T) {
	ps := &apiversions.ProjectionSet{Default: &apiversions.Projection{Version: "default", Include: []string{"id"}}, Versions: map[string]*apiversions.Projection{}}
	p := ps.For("v99")
	check(t, p != nil && p.Version == "default", "For(v99)=%+v", p)
}

func TestDeprecationHeaders_RejectsUnsafeReplacement(t *testing.T) {
	sunset := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, payload := range unsafeReplacements {
		t.Run(payload, func(t *testing.T) {
			rec := httptest.NewRecorder()
			apiversions.DeprecationHeaders(rec, sunset, payload)
			check(t, rec.Header().Get("Link") == "", "kept unsafe %q", payload)
		})
	}
}

func TestDeprecationMiddleware_RejectsUnsafeReplacement(t *testing.T) {
	sunset := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for _, payload := range unsafeReplacements {
		t.Run(payload, func(t *testing.T) {
			check(t, serveDeprecated(sunset, payload).Header().Get("Link") == "", "kept unsafe %q", payload)
		})
	}
}

func TestDeprecation_SafeReplacementSurvives(t *testing.T) {
	for _, ok := range []string{"https://api.example.com/v2", "/v2", "./v2"} {
		t.Run(ok, func(t *testing.T) {
			rec := httptest.NewRecorder()
			apiversions.DeprecationHeaders(rec, time.Time{}, ok)
			check(t, strings.Contains(rec.Header().Get("Link"), ok), "dropped safe %q", ok)
		})
	}
}

func TestSunsetIsAnHTTPDate(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip(err)
	}
	for name, sunset := range map[string]time.Time{"utc": time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), "local": time.Date(2027, 3, 1, 0, 0, 0, 0, ny)} {
		t.Run(name+"/middleware", func(t *testing.T) { checkSunset(t, serveDeprecated(sunset, "/v2").Header().Get("Sunset"), sunset) })
		t.Run(name+"/helper", func(t *testing.T) {
			rec := httptest.NewRecorder()
			apiversions.DeprecationHeaders(rec, sunset, "/v2")
			checkSunset(t, rec.Header().Get("Sunset"), sunset)
		})
	}
}

func TestApplyToEntityConfigRefusesUnknownFieldNames(t *testing.T) {
	base := entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.Int}, {Name: "title", Type: schema.String}, {Name: "internal_notes", Type: schema.String}}}
	for name, p := range map[string]*apiversions.Projection{
		"exclude typo":      {Version: "v1", Exclude: []string{"internal_note"}},
		"exclude wire name": {Version: "v1", Exclude: []string{"internalNotes"}},
		"include typo":      {Version: "v1", Include: []string{"id", "titel"}},
		"rename typo":       {Version: "v1", Rename: map[string]string{"titel": "headline"}},
	} {
		t.Run(name, func(t *testing.T) {
			assertPanics(t, "apiversions:", func() { _ = apiversions.ApplyToEntityConfig(base, apiversions.NewProjectionSet(p), "v1") })
		})
	}
	cfg := apiversions.ApplyToEntityConfig(base, apiversions.NewProjectionSet(&apiversions.Projection{Version: "v1", Exclude: []string{"internal_notes"}}), "v1")
	for _, f := range cfg.Fields {
		check(t, f.Hidden == (f.Name == "internal_notes"), "field %s Hidden=%v", f.Name, f.Hidden)
	}
}

func TestProjectionNamingInjectedColumns(t *testing.T) {
	base := entity.EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}, {Name: "internal_notes", Type: schema.String}},
		Scope:  &entity.ScopeConfig{MultiTenant: true, OwnerField: "user_id", SoftDelete: true},
	}
	def := func(p *apiversions.Projection) *entity.Entity {
		return entity.Define("posts", apiversions.ApplyToEntityConfig(base, apiversions.NewProjectionSet(p), "v1"))
	}
	t.Run("include id", func(t *testing.T) {
		e := def(&apiversions.Projection{Version: "v1", Include: []string{"id", "title"}})
		check(t, !findField(t, e, "id").Hidden && !findField(t, e, "title").Hidden && findField(t, e, "internal_notes").Hidden, "include id")
	})
	t.Run("exclude updated_at", func(t *testing.T) {
		e := def(&apiversions.Projection{Version: "v1", Exclude: []string{"updated_at"}})
		f := findField(t, e, "updated_at")
		check(t, f.Hidden && f.AutoGenerate == schema.AutoTimestamp && f.ReadOnly && !findField(t, e, "created_at").Hidden && !findField(t, e, "title").Hidden, "exclude updated_at")
	})
	t.Run("rename created_at", func(t *testing.T) {
		e := def(&apiversions.Projection{Version: "v1", Rename: map[string]string{"created_at": "createdOn"}})
		check(t, findField(t, e, "created_at").WireName == "createdOn", "rename created_at")
	})
	t.Run("scope columns", func(t *testing.T) {
		def(&apiversions.Projection{Version: "v1", Exclude: []string{"tenant_id", "user_id", "deleted_at"}})
	})
	for _, tc := range []struct {
		name string
		cfg  entity.EntityConfig
		p    *apiversions.Projection
	}{
		{"injected-looking typo", entity.EntityConfig{Fields: base.Fields}, &apiversions.Projection{Version: "v1", Exclude: []string{"updated"}}},
		{"timestamps off", entity.EntityConfig{Fields: base.Fields}.WithTimestamps(false), &apiversions.Projection{Version: "v1", Exclude: []string{"created_at"}}},
		{"scope column not enabled", entity.EntityConfig{Fields: base.Fields}, &apiversions.Projection{Version: "v1", Include: []string{"tenant_id"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertPanics(t, "", func() { _ = apiversions.ApplyToEntityConfig(tc.cfg, apiversions.NewProjectionSet(tc.p), "v1") })
		})
	}
}

func TestProjectionKeepsColumnsAndBase(t *testing.T) {
	base := entity.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}, {Name: "internal_notes", Type: schema.String}, {Name: "body", Type: schema.String}}}
	ps := apiversions.NewProjectionSet(&apiversions.Projection{
		Version: "v1", Include: []string{"title", "internal_notes"}, Exclude: []string{"internal_notes"}, Rename: map[string]string{"title": "headline"},
	})
	cfg := apiversions.ApplyToEntityConfig(base, ps, "v1")
	assertSameColumns(t, cfg.Fields, base.Fields)
	wantHidden := map[string]bool{"title": false, "internal_notes": true, "body": true}
	for i, f := range cfg.Fields {
		check(t, !base.Fields[i].Hidden && base.Fields[i].WireName == "" && f.Hidden == wantHidden[f.Name], "field %s mismatch", f.Name)
	}
	check(t, cfg.Fields[0].WireName == "headline", "title WireName=%q", cfg.Fields[0].WireName)
	for _, p := range []*apiversions.Projection{{Version: "v1", Rename: map[string]string{"id": "key"}}, {Version: "v1", Exclude: []string{"created_at"}}} {
		assertSameColumns(t, entity.Define("posts", apiversions.ApplyToEntityConfig(base, apiversions.NewProjectionSet(p), "v1")).Config.Fields, entity.Define("posts", base).Config.Fields)
	}
	got := apiversions.ApplyToEntityConfig(base, ps, "v9")
	check(t, len(got.Fields) == len(base.Fields) && !got.Fields[0].Hidden, "unmatched version changed config")
}
