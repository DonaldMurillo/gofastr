package sdkdocs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/softdelete"
)

func TestLookupFoldsASCIIOnly(t *testing.T) {
	kiosk := entity.Define("kiosk", entity.EntityConfig{
		Exposure: &entity.ExposureConfig{Public: true},
		Fields:   []schema.Field{{Name: "label", Type: schema.String}},
	})
	s := &site{cfg: Config{Registry: &fakeRegistry{entities: []*entity.Entity{kiosk}}, BasePath: "/docs/api"}}
	if _, ok := s.lookup("KIOSK"); !ok {
		t.Error("upper-case ASCII segment no longer names entity")
	}
	if _, ok := s.lookup("Kiosk"); ok {
		t.Error("KELVIN SIGN spelling resolved kiosk page")
	}
	s.cfg.Entities = []string{" KIOSK "}
	if got := len(s.includedEntities()); got != 1 {
		t.Errorf("upper-case ASCII Entities included %d, want 1", got)
	}
	s.cfg.Entities = []string{"Kiosk"}
	if got := len(s.includedEntities()); got != 0 {
		t.Errorf("KELVIN SIGN Entities included %d, want 0", got)
	}
}

func TestExampleTabsSpellCollidingKey(t *testing.T) {
	sc := &entityScreen{site: &site{cfg: Config{Registry: testRegistry(), BasePath: "/docs/api"}}}
	colliding := entity.Define("ledgers", entity.EntityConfig{
		Table:  "ledgers",
		Fields: []schema.Field{{Name: "amount", Type: schema.Int}, {Name: "amount_gte", Type: schema.Int}},
	})
	html := sc.exampleTabs(colliding).String()
	for _, want := range []string{"amount[gte]", "amount%5Bgte%5D=10"} {
		if !strings.Contains(html, want) {
			t.Errorf("colliding entity examples lack %q", want)
		}
	}
	if strings.Contains(html, "amount_gte=10") {
		t.Error("colliding entity curl example sends ambiguous bare key")
	}
	plain := entity.Define("tallies", entity.EntityConfig{Table: "tallies", Fields: []schema.Field{{Name: "amount", Type: schema.Int}}})
	if !strings.Contains(sc.exampleTabs(plain).String(), "amount_gte=10") {
		t.Error("plain entity curl example changed")
	}
}

func TestFieldsTableMarksNoQueryField(t *testing.T) {
	cfg := entity.EntityConfig{Fields: []schema.Field{{Name: "number", Type: schema.String, NoQuery: true}}}
	if html := (&entityScreen{}).fieldsTable(cfg, "").String(); !strings.Contains(html, "number") || !strings.Contains(html, "not filterable/sortable") {
		t.Fatalf("NoQuery note missing: %s", html)
	}
}

func TestExampleFilterFieldSkipsNoQueryFields(t *testing.T) {
	cfg := entity.EntityConfig{Fields: []schema.Field{{Name: "number", Type: schema.Int, NoQuery: true}, {Name: "label", Type: schema.String}}}
	if sample := exampleFilter(cfg); sample.field != "label" || sample.op != filter.OpGte {
		t.Fatalf("exampleFilter = %+v, want label/_gte", sample)
	}
}

func TestExampleFilterFieldRejectsNoQueryCreatedAtFallback(t *testing.T) {
	cfg := entity.EntityConfig{Fields: []schema.Field{
		{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID},
		{Name: "created_at", Type: schema.Timestamp, NoQuery: true, AutoGenerate: schema.AutoTimestamp},
	}}
	if sample := exampleFilter(cfg); sample.field != "id" || sample.op != filter.OpEq {
		t.Fatalf("exampleFilter = %+v, want id/eq", sample)
	}
}

func TestExampleFilterOperatorSuitsPickedField(t *testing.T) {
	for _, tpe := range []schema.FieldType{
		schema.String, schema.Text, schema.Int, schema.Float, schema.Decimal,
		schema.Bool, schema.Enum, schema.UUID, schema.Timestamp, schema.Date, schema.JSON,
	} {
		cfg := entity.EntityConfig{Fields: []schema.Field{
			{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID},
			{Name: "f", Type: tpe, Values: []string{"example"}},
		}}
		sample := exampleFilter(cfg)
		if !filter.OpSuitsType(filter.OpEq, tpe) {
			if sample.field != "id" {
				t.Errorf("type %d: picked %q, want id fallback", tpe, sample.field)
			}
			continue
		}
		if sample.field != "f" {
			t.Fatalf("type %d: picked %q, want f", tpe, sample.field)
		}
		if gotGte := sample.op == filter.OpGte; gotGte != filter.OpSuitsType(filter.OpGte, tpe) {
			t.Errorf("type %d: _gte=%v disagrees with OpSuitsType", tpe, gotGte)
		}
	}
}

func TestExampleFilterFallsBackToEquality(t *testing.T) {
	cfg := entity.EntityConfig{Fields: []schema.Field{{Name: "meta", Type: schema.JSON}, {Name: "flag", Type: schema.Bool}}}
	if sample := exampleFilter(cfg); sample.field != "flag" || sample.op != filter.OpEq {
		t.Fatalf("exampleFilter = %+v, want flag/eq", sample)
	}
}

func checkExampleTabField(t *testing.T, sc *entityScreen, fieldType schema.FieldType, key, raw, js string) {
	t.Helper()
	e := entity.Define("posts", entity.EntityConfig{Fields: []schema.Field{{Name: "f", Type: fieldType, Values: []string{"in progress"}}}})
	parsed, err := filter.ParseFiltersValues(url.Values{key: {raw}}, e.Config.Fields)
	if err != nil || len(parsed) != 1 || parsed[0].Field != "f" {
		t.Fatalf("invalid example filter: %v, %v", parsed, err)
	}
	examples := renderedText(t, sc.exampleTabs(e).String())
	for _, want := range []string{`params.Set("` + key + `", "` + raw + `")`, `filters: { "` + key + `": ` + js + " }", key + "=" + url.QueryEscape(raw)} {
		if !strings.Contains(examples, want) {
			t.Errorf("examples lack %q", want)
		}
	}
}

func TestExampleTabsUseValuesTheServerAccepts(t *testing.T) {
	sc := &entityScreen{site: &site{}}
	for _, tc := range []struct {
		name string
		t    schema.FieldType
		key  string
		raw  string
		js   string
	}{
		{"bool", schema.Bool, "f", "true", "true"},
		{"date", schema.Date, "f_gte", "2026-01-01", `"2026-01-01"`},
		{"timestamp", schema.Timestamp, "f_gte", "2026-01-01T00:00:00Z", `"2026-01-01T00:00:00Z"`},
		{"uuid", schema.UUID, "f_gte", "00000000-0000-4000-8000-000000000001", `"00000000-0000-4000-8000-000000000001"`},
		{"enum", schema.Enum, "f_gte", "in progress", `"in progress"`},
	} {
		t.Run(tc.name, func(t *testing.T) { checkExampleTabField(t, sc, tc.t, tc.key, tc.raw, tc.js) })
	}
	t.Run("no queryable field", func(t *testing.T) {
		e := &entity.Entity{Config: entity.EntityConfig{Name: "Posts", Table: "posts", PrimaryKey: []string{"code"}, Fields: []schema.Field{{Name: "code", Type: schema.String, NoQuery: true}}}}
		examples := renderedText(t, sc.exampleTabs(e).String())
		for _, unwanted := range []string{`params.Set(`, "filters:", "/posts?"} {
			if strings.Contains(examples, unwanted) {
				t.Errorf("examples contain %q without queryable field", unwanted)
			}
		}
	})
	t.Run("list control name", func(t *testing.T) {
		e := entity.Define("posts", entity.EntityConfig{Fields: []schema.Field{{Name: "sort", Type: schema.Bool}}})
		if examples := renderedText(t, sc.exampleTabs(e).String()); !strings.Contains(examples, "sort%5Beq%5D=true") || strings.Contains(examples, "sort=") {
			t.Error("sort field example must use explicit filter key")
		}
	})
}

func TestQuickstartOmitsUnavailableSort(t *testing.T) {
	for _, fields := range [][]schema.Field{
		{{Name: "title", Type: schema.String}},
		{{Name: "created_at", Type: schema.Timestamp, NoQuery: true}},
		{{Name: "created_at", Type: schema.Timestamp, Hidden: true}},
	} {
		model := entity.Define("notes", entity.EntityConfig{Fields: fields})
		s := &site{cfg: Config{BaseURL: "https://example.test"}}
		for _, out := range []string{s.quickstartTabs(model).String(), (&entityScreen{}).listParamsNotes(model.Config).String()} {
			if strings.Contains(out, "-created_at") {
				t.Error("SDK example sorts by unavailable created_at")
			}
		}
	}
}

func checkReadOnlyReferenceMode(t *testing.T, mode string) {
	t.Helper()
	reg := testRegistry()
	posts := reg.entities[1]
	posts.Config.States = &entity.StatesConfig{Field: "status", Initial: []string{"draft"}, Transitions: []entity.Transition{{Key: "publish", From: []string{"draft"}, To: "live"}}}
	posts.Config.Endpoints = []entity.Endpoint{{Method: "POST", Path: "refresh", Description: "Refresh snapshot", Handler: http.NotFoundHandler()}}
	cfg := Config{Registry: reg, CRUDMounted: func(*entity.Entity) bool { return true }}
	if mode != "legacy" {
		cfg.ReadOnlyMounted = func(*entity.Entity) bool { return mode == "readonly" }
	}
	resp, body := get(t, mountedServer(t, cfg), "/docs/api/entities/posts")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	body = renderedText(t, body)
	for _, snippet := range []string{"Get one record", "List (offset or cursor pagination)", "/posts/_events", "c.ListPosts", "api.posts.list", "Refresh snapshot"} {
		if !strings.Contains(body, snippet) {
			t.Errorf("reference omitted %q", snippet)
		}
	}
	for _, snippet := range []string{"Full update", "Partial update", "Atomic batch", "/posts/_batch", "/transitions/publish", "c.CreatePosts", "api.posts.create"} {
		if got := strings.Contains(body, snippet); got != (mode != "readonly") {
			t.Errorf("contains %q = %v, readonly = %v", snippet, got, mode == "readonly")
		}
	}
}

func TestReadOnlyReferenceOmitsWrites(t *testing.T) {
	for _, mode := range []string{"readonly", "writable", "legacy"} {
		t.Run(mode, func(t *testing.T) { checkReadOnlyReferenceMode(t, mode) })
	}
}

func TestIncludedEntitiesHonorsRouteReality(t *testing.T) {
	reg := &fakeRegistry{entities: []*entity.Entity{
		entity.Define("posts", entity.EntityConfig{Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "title", Type: schema.String}}}),
		entity.Define("drafts", entity.EntityConfig{Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "title", Type: schema.String}}}),
	}}
	s := &site{cfg: Config{Registry: reg, BasePath: "/docs/api", CRUDMounted: func(e *entity.Entity) bool { return e.GetTable() == "posts" }}}
	inc := s.includedEntities()
	if len(inc) != 1 || inc[0].GetTable() != "posts" {
		t.Fatalf("includedEntities = %v, want [posts]", inc)
	}
	if paths := (&entityScreen{site: s}).StaticPaths(context.Background()); len(paths) != 1 || paths[0]["name"] != "posts" {
		t.Fatalf("StaticPaths = %+v, want only posts", paths)
	}
}

func TestListNotesNameATrashedValueTheServerReads(t *testing.T) {
	model := entity.Define("notes", entity.EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
		Scope:  &entity.ScopeConfig{SoftDelete: true},
	})
	out := (&entityScreen{}).listParamsNotes(model.Config).String()
	m := regexp.MustCompile(`\?trashed=([^<\s]+)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("soft-delete notes lack ?trashed=:\n%s", out)
	}
	if !softdelete.WithTrashed(httptest.NewRequest("GET", "/api/notes?trashed="+m[1], nil)) {
		t.Fatalf("server does not read ?trashed=%s", m[1])
	}
}
