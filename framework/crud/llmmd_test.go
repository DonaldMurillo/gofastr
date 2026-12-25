package crud

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

var writeRouteHeadings = []string{
	"### POST {p}", "### PUT {p}/{id}", "### PATCH {p}/{id}", "### DELETE {p}/{id}",
	"### POST {p}/_batch", "### PATCH {p}/_batch", "### DELETE {p}/_batch",
}

func llmDefEnt(name string, cfg entity.EntityConfig) *entity.Entity {
	cfg.Name, cfg.Table = name, name
	return entity.Define(name, cfg.WithTimestamps(false))
}

func ordersHandlerWithReadPermission(t *testing.T) *CrudHandler {
	t.Helper()
	ent := entity.Define("orders", entity.EntityConfig{
		Fields:   []schema.Field{intField("total"), strField("internal_note")},
		Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "orders:read"}},
	})
	return &CrudHandler{Entity: ent}
}

func findLLMMDLine(t *testing.T, doc, needle string) string {
	t.Helper()
	for line := range strings.SplitSeq(doc, "\n") {
		if strings.Contains(line, needle) {
			return line
		}
	}
	t.Fatalf("no line containing %q in llm.md:\n%s", needle, doc)
	return ""
}

func llmFilterExamples(t *testing.T, md string) []string {
	t.Helper()
	start, end := strings.Index(md, "**Filter operators**"), strings.Index(md, "Or name the operator by word")
	if start < 0 || end < start {
		t.Fatalf("llm.md has no filter-operator table:\n%s", md)
	}
	var out []string
	for _, m := range regexp.MustCompile("\\| `([^`|]+=[^`|]*)` \\|\n").FindAllStringSubmatch(md[start:end], -1) {
		out = append(out, m[1])
	}
	if len(out) < 8 {
		t.Fatalf("found %d example cells, want >= 8:\n%s", len(out), md[start:end])
	}
	return out
}

func TestLLMMDNamesAmbiguousKeyWithPinnedWireName(t *testing.T) {
	const want = "`?stage_in=` reads two ways and answers 400: send `?stage_in[eq]=`"
	control := EntityLLMMD(mkEntity("stages", "", []schema.Field{strField("stage"), strField("stage_in")}))
	if !strings.Contains(control, want) {
		t.Fatalf("control (no WireName) lost the ambiguity line")
	}
	pinned := EntityLLMMD(mkEntity("stages", "", []schema.Field{strField("stage"), {Name: "stage_in", Type: schema.String, WireName: "stage_in"}}))
	if n := strings.Count(pinned, "`?stage_in=` reads two ways"); n != 1 || !strings.Contains(pinned, want) {
		t.Errorf("pinned WireName ambiguity line count = %d, want 1:\n%s", n, pinned)
	}
	renamed := EntityLLMMD(mkEntity("stages", "", []schema.Field{
		strField("stage"), strField("phase"), {Name: "stage_in", Type: schema.String, WireName: "phase_in"},
	}))
	for _, key := range []string{"stage_in", "phase_in"} {
		if n := strings.Count(renamed, "`?"+key+"=` reads two ways"); n != 1 {
			t.Errorf("%s ambiguity line written %d times, want 1", key, n)
		}
	}
}

func TestLLMMD_LimitDocMustReflectEntityMaxListLimit(t *testing.T) {
	ent := llmDefEnt("posts", entity.EntityConfig{
		Fields:     []schema.Field{strField("title")},
		Pagination: &entity.PaginationConfig{MaxListLimit: 3},
	})
	if doc := EntityLLMMD(ent); !strings.Contains(doc, "Items per page (default 3, max 3)") {
		t.Errorf("llm.md limit row missing cap:\n%s", doc)
	}
}

func TestRegistryIndexPagesLinkFollowsPath(t *testing.T) {
	reg := stubRegistry{byName: map[string]*entity.Entity{"posts": llmDefEnt("posts", entity.EntityConfig{Fields: []schema.Field{strField("title")}})}}
	if md := RegistryLLMMD(reg, "App", nil, ""); strings.Contains(md, "llm-pages.md") || strings.Contains(md, "## Pages") {
		t.Errorf("unexpected page index link:\n%s", md)
	}
	if md := RegistryLLMMD(reg, "App", nil, "/site/llm-pages.md"); !strings.Contains(md, "[/site/llm-pages.md](/site/llm-pages.md)") {
		t.Errorf("index missing served page index link:\n%s", md)
	}
}

func TestLLMMDRequiresTheSamePermissionAsList(t *testing.T) {
	rec := httptest.NewRecorder()
	LLMMDHandlerFor(ordersHandlerWithReadPermission(t)).ServeHTTP(rec, reqWithRolesOnly(httptest.NewRequest("GET", "/orders/llm.md", nil), "u1"))
	if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "internal_note") {
		t.Fatalf("SECURITY: [disclosure] llm.md = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestLLMMDStillRefusesAnonymous(t *testing.T) {
	rec := doRouter(t, LLMMDHandlerFor(ordersHandlerWithReadPermission(t)), "GET", "/orders/llm.md", nil)
	if rec.Code == http.StatusOK {
		t.Fatal("SECURITY: [disclosure] llm.md served an anonymous caller")
	}
}

func TestLLMMDServesPermittedCaller(t *testing.T) {
	rec := httptest.NewRecorder()
	LLMMDHandlerFor(ordersHandlerWithReadPermission(t)).ServeHTTP(rec, reqWithGrant(httptest.NewRequest("GET", "/orders/llm.md", nil), "u1", "orders:read"))
	wantStatus(t, rec, http.StatusOK)
}

func TestLLMMDIndexHidesUngrantedEntities(t *testing.T) {
	reg := stubRegistry{byName: map[string]*entity.Entity{
		"orders":   entity.Define("orders", entity.EntityConfig{Fields: []schema.Field{intField("total")}, Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "orders:read"}}}),
		"products": entity.Define("products", entity.EntityConfig{Fields: []schema.Field{strField("name")}, Exposure: &entity.ExposureConfig{}}),
	}}
	rec := httptest.NewRecorder()
	RegistryLLMMDHandler(reg, "Test API", nil, "").ServeHTTP(rec, reqWithRolesOnly(httptest.NewRequest("GET", "/api/llm.md", nil), "u1"))
	wantStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); !strings.Contains(body, "products") || strings.Contains(body, "orders") {
		t.Errorf("SECURITY: [disclosure] index body mismatch:\n%s", body)
	}
}

func TestLLMMDIndexShowsGrantedEntity(t *testing.T) {
	reg := stubRegistry{byName: map[string]*entity.Entity{
		"orders": entity.Define("orders", entity.EntityConfig{Fields: []schema.Field{intField("total")}, Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "orders:read"}}}),
	}}
	rec := httptest.NewRecorder()
	RegistryLLMMDHandler(reg, "Test API", nil, "").ServeHTTP(rec, reqWithGrant(httptest.NewRequest("GET", "/api/llm.md", nil), "u1", "orders:read"))
	if !strings.Contains(rec.Body.String(), "orders") {
		t.Error("index hid orders from a caller who holds orders:read")
	}
}

func TestLLMMDIndexFollowsTokenScopes(t *testing.T) {
	reg := stubRegistry{byName: map[string]*entity.Entity{
		"customers": entity.Define("customers", entity.EntityConfig{Fields: []schema.Field{strField("name")}, Exposure: &entity.ExposureConfig{}}),
		"invoices":  entity.Define("invoices", entity.EntityConfig{Fields: []schema.Field{intField("total")}, Exposure: &entity.ExposureConfig{}}),
	}}
	req := reqWithRolesOnly(httptest.NewRequest("GET", "/api/llm.md", nil), "u1")
	req = req.WithContext(access.WithHeldScopes(req.Context(), []string{"llm.md:read", "customers:read"}))
	rec := httptest.NewRecorder()
	RegistryLLMMDHandler(reg, "Test API", nil, "").ServeHTTP(rec, req)
	if body := rec.Body.String(); !strings.Contains(body, "customers") || strings.Contains(body, "invoices") {
		t.Errorf("token-scoped index mismatch:\n%s", body)
	}
}

func TestCursorIndexOmitsTotal(t *testing.T) {
	got := RegistryLLMMD(stubRegistry{byName: map[string]*entity.Entity{"posts": covRelEntity()}}, "example", nil, "")
	if !strings.Contains(got, "returns `{data, cursor, hasMore}`") || strings.Contains(got, "{data, cursor, hasMore, total}") {
		t.Fatal("registry index advertises a cursor total the route does not return")
	}
}

func TestLLMMDFilterExamplesAreAccepted(t *testing.T) {
	ch, _ := newTestHandler(t, entity.EntityConfig{
		Name: "tickets", Table: "tickets",
		Fields:   []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, strField("title"), intField("priority")},
		Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false), `CREATE TABLE tickets (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT, priority INTEGER)`)
	r := router.New()
	RegisterCrudRoutes(r, ch, "/tickets")
	for _, ex := range llmFilterExamples(t, EntityLLMMD(ch.Entity)) {
		wantStatus(t, doRouter(t, r, http.MethodGet, "/tickets?"+ex, nil), http.StatusOK)
	}
}

func TestLLMMDFilterExamplesMatchTheFieldType(t *testing.T) {
	shops := llmDefEnt("shops", entity.EntityConfig{
		Fields:   []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	for _, c := range []struct {
		name  string
		field schema.Field
		suits int
	}{
		{"int", intField("v"), 7}, {"float", schema.Field{Name: "v", Type: schema.Float}, 7},
		{"decimal", schema.Field{Name: "v", Type: schema.Decimal}, 7}, {"bool", boolField("v"), 3},
		{"timestamp", schema.Field{Name: "v", Type: schema.Timestamp}, 7}, {"date", schema.Field{Name: "v", Type: schema.Date}, 7},
		{"enum", schema.Field{Name: "v", Type: schema.Enum, Values: []string{"open", "closed"}}, 8},
		{"uuid", schema.Field{Name: "v", Type: schema.UUID}, 8}, {"string", strField("v"), 8},
		{"reference to an integer key", schema.Field{Name: "v", Type: schema.Relation, To: "shops"}, 7},
	} {
		t.Run(c.name, func(t *testing.T) {
			ch, _ := newTestHandler(t, entity.EntityConfig{
				Name: "things", Table: "things", Fields: []schema.Field{c.field, strField("id")},
				Exposure: &entity.ExposureConfig{Public: true},
			}.WithTimestamps(false), `CREATE TABLE things (v TEXT, id TEXT PRIMARY KEY)`)
			ch.Registry = stubRegistry{byName: map[string]*entity.Entity{"shops": shops, "things": ch.Entity}}
			r := router.New()
			RegisterCrudRoutes(r, ch, "/things")
			named := 0
			for _, ex := range llmFilterExamples(t, EntityLLMMD(ch.Entity)) {
				if strings.HasPrefix(ex, "v") {
					named++
				}
				wantStatus(t, doRouter(t, r, http.MethodGet, "/things?"+ex, nil), http.StatusOK)
			}
			if named != c.suits {
				t.Errorf("%d example rows name %s field, want %d", named, c.name, c.suits)
			}
		})
	}
}

func TestLLMMDFilterExamplePlaceholderKeepsTextSample(t *testing.T) {
	var b strings.Builder
	writeLLMOpRow(&b, "_in", filter.OpIn, "is one of", "a,b,c", nil, filter.NewKeySpeller())
	if !strings.Contains(b.String(), "`<field>_in=a,b,c`") {
		t.Errorf("placeholder row = %q", b.String())
	}
}

func TestLLMMD_EnumValuesEscapeCellPipe(t *testing.T) {
	ent := llmDefEnt("tickets", entity.EntityConfig{Fields: []schema.Field{
		{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID},
		{Name: "status", Type: schema.Enum, Values: []string{"open", "in review", "closed"}},
	}})
	line := findLLMMDLine(t, EntityLLMMD(ent), "`status`")
	if !strings.Contains(line, `open\|in review\|closed`) || strings.Count(strings.ReplaceAll(line, `\|`, ""), "|") != 6 {
		t.Errorf("bad enum row %q", line)
	}
}

func TestSanitizeDefaultCutsOnRuneBoundary(t *testing.T) {
	got := sanitizeDefault(strings.Repeat("é", 60))
	if !utf8.ValidString(got) || got != strings.Repeat("é", 50)+"…" {
		t.Fatalf("sanitizeDefault(60) = %q", got)
	}
	if s := strings.Repeat("é", 10); sanitizeDefault(s) != s {
		t.Fatalf("short multi-byte default mangled")
	}
}

func TestLLMMD_TenantNoteUsesConfiguredColumn(t *testing.T) {
	ent := llmDefEnt("docs", entity.EntityConfig{
		Fields: []schema.Field{{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID}, strField("title")},
		Scope:  &entity.ScopeConfig{MultiTenant: true, TenantField: "org_id"},
	})
	_, after, ok := strings.Cut(EntityLLMMD(ent), "## Multi-tenancy")
	if !ok || !strings.Contains(after, "`orgId`") || strings.Contains(after, "`tenant_id`") || strings.Contains(after, "`tenantId`") {
		t.Errorf("bad multi-tenancy note (ok=%v):\n%s", ok, after)
	}
}

func TestLLMMD_ListParamsDocumentPerPageOffset(t *testing.T) {
	ent := llmDefEnt("items", entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID}, strField("title")}})
	doc := EntityLLMMD(ent)
	for _, row := range []string{"`per_page`", "`offset`"} {
		if !strings.Contains(doc, "| "+row+" |") {
			t.Errorf("llm.md list parameters omit %s", row)
		}
	}
}

func TestLLMMDListsEveryFilterSuffix(t *testing.T) {
	md := EntityLLMMD(llmDefEnt("posts", entity.EntityConfig{Fields: []schema.Field{strField("title")}}))
	for _, s := range filter.FilterSuffixes {
		if !strings.Contains(md, "| `"+s.Suffix+"` |") {
			t.Errorf("llm.md operator table missing %s", s.Suffix)
		}
	}
}

func TestLLMMD_ReadOnlyMountMustNotAdvertiseWriteRoutes(t *testing.T) {
	ent, db, r := covSimpleEntity(t)
	RegisterCrudRoutes(r, NewCrudHandler(ent, db), "/widgets", CrudRouteOptions{ReadOnly: true})
	for _, w := range []struct{ method, path string }{
		{http.MethodPost, "/widgets"}, {http.MethodPut, "/widgets/w1"}, {http.MethodPatch, "/widgets/w1"}, {http.MethodDelete, "/widgets/w1"},
		{http.MethodPost, "/widgets/_batch"}, {http.MethodPatch, "/widgets/_batch"}, {http.MethodDelete, "/widgets/_batch"},
	} {
		rec := doRouter(t, r, w.method, w.path, "{}", asUser("u1"))
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s = %d, want 404/405", w.method, w.path, rec.Code)
		}
	}
	rec := doRouter(t, r, http.MethodGet, "/widgets/llm.md", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	for _, h := range writeRouteHeadings {
		if adv := strings.ReplaceAll(h, "{p}", "/widgets"); strings.Contains(rec.Body.String(), adv) {
			t.Errorf("ReadOnly llm.md advertises %q", adv)
		}
	}
}

func TestEntityLLMMD_ReadOnlyOmitsWriteSections(t *testing.T) {
	ent := llmDefEnt("widgets", entity.EntityConfig{Fields: []schema.Field{strField("name", true)}})
	ro, full := EntityLLMMD(ent, LLMMDOptions{ReadOnly: true}), EntityLLMMD(ent)
	for _, h := range writeRouteHeadings {
		h = strings.ReplaceAll(h, "{p}", "/widgets")
		if strings.Contains(ro, h) || !strings.Contains(full, h) {
			t.Errorf("heading %q: ro=%v full=%v", h, strings.Contains(ro, h), strings.Contains(full, h))
		}
	}
	if strings.Contains(ro, "| Create |") || strings.Contains(ro, "| Update |") || !strings.Contains(full, "| Create |") {
		t.Errorf("Create/Update columns mismatch")
	}
	for _, want := range []string{"This resource is served read-only", "### GET /widgets\n", "### GET /widgets/{id}\n", "### GET /widgets/_events\n"} {
		if !strings.Contains(ro, want) {
			t.Errorf("read-only doc missing %q", want)
		}
	}
}

func TestRegistryLLMMD_ReadOnlyMountCountsReadRoutes(t *testing.T) {
	reg := stubRegistry{byName: map[string]*entity.Entity{"widgets": llmDefEnt("widgets", entity.EntityConfig{Fields: []schema.Field{strField("name")}})}}
	md := RegistryLLMMD(reg, "MyApp", func(e *entity.Entity) MountInfo { return MountInfo{Mounted: true, ReadOnly: e.GetTable() == "widgets"} }, "")
	if !strings.Contains(md, "| [widgets](/widgets/llm.md) | `/widgets` | 3 | read-only |") || strings.Contains(md, "`/widgets` | 8 ") {
		t.Errorf("read-only index count wrong:\n%s", md)
	}
}

func TestRegistryLLMMD_RouteReality(t *testing.T) {
	reg := stubRegistry{byName: map[string]*entity.Entity{
		"posts":   covRelEntity(),
		"jobs":    llmDefEnt("jobs", entity.EntityConfig{Fields: []schema.Field{strField("n")}, Endpoints: []entity.Endpoint{{Method: "POST", Path: "/jobs/retry", Description: "retry"}}}),
		"secrets": llmDefEnt("secrets", entity.EntityConfig{Fields: []schema.Field{strField("n")}}),
	}}
	md := RegistryLLMMD(reg, "MyApp", func(e *entity.Entity) MountInfo { return MountInfo{Mounted: e.GetTable() == "posts"} }, "")
	if !strings.Contains(md, "[posts](/posts/llm.md)") || !strings.Contains(md, "| jobs | `/jobs` | 1 |") ||
		strings.Contains(md, "jobs/llm.md") || strings.Contains(md, "secrets") {
		t.Errorf("route reality mismatch:\n%s", md)
	}
	if !strings.Contains(RegistryLLMMD(reg, "MyApp", nil, ""), "secrets") {
		t.Errorf("nil predicate must keep legacy behavior")
	}
}

func TestLLMMDListEnvelopesMatchRoute(t *testing.T) {
	ch, db := newTestHandler(t, entity.EntityConfig{
		Name: "items", Table: "items", Fields: []schema.Field{strField("title")}, Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false), `CREATE TABLE items (id TEXT PRIMARY KEY, title TEXT)`)
	seedRows(t, db, "items", []map[string]any{{"id": "i1", "title": "a"}, {"id": "i2", "title": "b"}})
	doc, keyRE := EntityLLMMD(ch.Entity), regexp.MustCompile(`"(\w+)":`)
	for _, c := range []struct{ heading, query string }{
		{"**Offset response:**", "/items?page=1&limit=1"},
		{"**Cursor response**", "/items?cursor=&limit=1"},
	} {
		_, section, ok := strings.Cut(doc, c.heading)
		if !ok {
			t.Fatalf("missing %s", c.heading)
		}
		if sec, _, cut := strings.Cut(section, "```\n\n"); cut {
			section = sec
		}
		got := decodeJSON[map[string]any](t, doHTTP(t, ch.WithJSONCase(CaseCamel).List(), http.MethodGet, c.query, nil))
		keys := keyRE.FindAllStringSubmatch(section, -1)
		if len(keys) == 0 {
			t.Fatalf("no keys in %s", c.heading)
		}
		for _, m := range keys {
			if _, ok := got[m[1]]; !ok {
				t.Errorf("%s documents %q missing from %v", c.heading, m[1], got)
			}
		}
	}
}

func TestLLMMD_VersionedEndpointsUseMountedPath(t *testing.T) {
	ent := llmDefEnt("posts", entity.EntityConfig{Fields: []schema.Field{intField("id"), strField("title")}})
	ent.Version = "/api/v1"
	md := EntityLLMMD(ent)
	for _, want := range []string{
		"### GET /api/v1/posts", "### GET /api/v1/posts/{id}", "### POST /api/v1/posts",
		"### PUT /api/v1/posts/{id}", "### PATCH /api/v1/posts/{id}", "### DELETE /api/v1/posts/{id}",
		"### POST /api/v1/posts/_batch", "### GET /api/v1/posts/_events",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("llm.md missing %q", want)
		}
	}
	if m := regexp.MustCompile(`(?m)^### (GET|POST|PUT|PATCH|DELETE) /posts`).FindAllString(md, -1); len(m) > 0 {
		t.Errorf("unmounted bare endpoints: %v", m)
	}
}

func TestLLMMD_UnversionedUnchanged(t *testing.T) {
	if !strings.Contains(EntityLLMMD(llmDefEnt("posts", entity.EntityConfig{Fields: []schema.Field{intField("id")}})), "### GET /posts") {
		t.Error("unversioned llm.md should advertise bare table path")
	}
}

func TestLLMMDUsesMountedWireKeys(t *testing.T) {
	for _, casing := range []JSONCase{CaseCamel, CaseSnake} {
		ent := llmDefEnt("articles", entity.EntityConfig{Fields: []schema.Field{
			strField("author_name"), {Name: "body_text", WireName: "content", Type: schema.Text},
		}})
		crud := NewCrudHandler(ent, nil).WithJSONCase(casing)
		rec := doRouter(t, LLMMDHandlerFor(crud), "GET", "/articles/llm.md", nil, asUser("user"))
		wantStatus(t, rec, http.StatusOK)
		for _, col := range []string{"author_name", "body_text"} {
			key := crud.WireKey(col)
			for _, want := range []string{"| `" + key + "` |", `"` + key + `": "<value>"`} {
				if !strings.Contains(rec.Body.String(), want) {
					t.Errorf("%s llm.md lacks %q", casing, want)
				}
			}
		}
	}
}

func TestLLMMDPostExampleEscapesWireKeys(t *testing.T) {
	for _, wire := range []string{`quoted"key`, `back\slash`, "line\nbreak", "tab\tkey", "control\x01key"} {
		t.Run(wire, func(t *testing.T) {
			ent := entity.Define("articles", entity.EntityConfig{Fields: []schema.Field{{Name: "body_text", WireName: wire, Type: schema.String}}}.WithTimestamps(false))
			_, ex, ok := strings.Cut(EntityLLMMD(ent), "**Request body:** JSON object with writable fields.\n```json\n")
			if !ok {
				t.Fatal("POST request example missing")
			}
			ex, _, ok = strings.Cut(ex, "\n```")
			if !ok {
				t.Fatal("POST request example has no closing fence")
			}
			var body map[string]string
			mustNoErr(t, json.Unmarshal([]byte(ex), &body))
			if len(body) != 1 || body[wire] != "<value>" {
				t.Fatalf("POST body = %#v, want key %q", body, wire)
			}
		})
	}
}

func TestLLMMDEscapesPipeInsideEnumValue(t *testing.T) {
	ent := llmDefEnt("tickets", entity.EntityConfig{Fields: []schema.Field{{Name: "status", Type: schema.Enum, Values: []string{"a|b", "c"}}}})
	if line := findLLMMDLine(t, EntityLLMMD(ent), "`status`"); strings.Count(strings.ReplaceAll(line, `\|`, ""), "|") != 6 {
		t.Fatalf("row %q has wrong pipe count", line)
	}
}

func TestLLMMDExampleBracketsAmbiguousKey(t *testing.T) {
	doc := EntityLLMMD(llmDefEnt("deals", entity.EntityConfig{Fields: []schema.Field{strField("id_in")}}))
	if !strings.Contains(doc, "`id[in]=") || strings.Contains(doc, "`id_in=a,b,c`") {
		t.Fatalf("_in example not bracketed:\n%s", doc)
	}
}

func TestLLMMDIndexHidesEntitiesWithoutScopeContext(t *testing.T) {
	owned := scopedEntity("notes", "user_id", false, false)
	tenanted := scopedEntity("orgs", "", true, false, strField("body"))
	plain := llmDefEnt("pages", entity.EntityConfig{Fields: []schema.Field{strField("body")}})
	ctx := context.Background()
	if !canListEntity(ctx, plain) || canListEntity(ctx, entity.Define("notes", owned)) || canListEntity(ctx, entity.Define("orgs", tenanted)) {
		t.Fatal("canListEntity scope filtering mismatch")
	}
}
