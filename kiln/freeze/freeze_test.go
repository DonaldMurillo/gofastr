package freeze_test

import (
	"encoding/json"
	"fmt"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/DonaldMurillo/gofastr/core/settings"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/kiln/freeze"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func mustAppSpecYAML(t *testing.T, w *world.World) []byte {
	t.Helper()
	buf, err := freeze.AppSpecYAML(w)
	if err != nil {
		t.Fatalf("AppSpecYAML: %v", err)
	}
	return buf
}

func mustParseAppSpec(t *testing.T, w *world.World) (*coreyaml.Node, []byte) {
	t.Helper()
	buf := mustAppSpecYAML(t, w)
	doc, err := coreyaml.Parse(string(buf))
	if err != nil {
		t.Fatalf("core/yaml rejected freeze output: %v\n%s", err, buf)
	}
	return doc, buf
}

func assertTreeLacksSecrets(t *testing.T, dir string, secrets ...string) {
	t.Helper()
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		buf, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		for _, s := range secrets {
			if strings.Contains(string(buf), s) {
				t.Errorf("SECURITY: [disclosure] frozen file %s contains literal secret %q", path, s)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
}

func forgeTasksWorld() *world.World {
	w := world.New()
	w.App = world.AppConfig{Name: "forge", Module: "example.com/forge", DBDriver: "sqlite", DBURL: "forge.db"}
	w.Entities["tasks"] = &world.Entity{
		Name:   "tasks",
		Fields: []world.Field{{Name: "title", Type: "string", Required: true}},
	}
	return w
}

func ordersWorld() *world.World {
	w := world.New()
	w.Entities["orders"] = &world.Entity{Name: "orders", Fields: []world.Field{{Name: "total", Type: "decimal"}}}
	return w
}

func seedWorld(rows ...map[string]any) *world.World {
	w := world.New()
	w.Entities["posts"] = &world.Entity{
		Name: "posts",
		Fields: []world.Field{
			{Name: "title", Type: "string"},
			{Name: "settings", Type: "json"},
			{Name: "tags", Type: "json"},
		},
	}
	w.Seeds = []*world.Seed{{Entity: "posts", Rows: rows}}
	return w
}

func parseSeedRow(t *testing.T, buf []byte) *coreyaml.Node {
	t.Helper()
	doc, err := coreyaml.Parse(string(buf))
	if err != nil {
		t.Fatalf("core/yaml rejected freeze output: %v\n%s", err, buf)
	}
	seed := doc.Map["seed"]
	if seed == nil || seed.Kind != coreyaml.List || len(seed.List) == 0 {
		t.Fatalf("no seed list in app spec:\n%s", buf)
	}
	rows := seed.List[0].Map["rows"]
	if rows == nil || rows.Kind != coreyaml.List || len(rows.List) == 0 {
		t.Fatalf("no seed rows in app spec:\n%s", buf)
	}
	return rows.List[0]
}

func propKeyWorld(key, value string) *world.World {
	w := world.New()
	w.Pages["/"] = &world.Page{Path: "/", Tree: world.Node{
		Kind:  "heading",
		Props: map[string]any{"text": "Heading", "meta": map[string]any{key: value}},
	}}
	return w
}

func mergeWorld(seeds ...*world.Seed) *world.World {
	w := world.New()
	for _, name := range []string{"posts", "tags"} {
		w.Entities[name] = &world.Entity{Name: name, Fields: []world.Field{
			{Name: "title", Type: "string"}, {Name: "status", Type: "enum", Values: []string{"draft", "live"}},
		}}
	}
	w.Seeds = seeds
	return w
}

func TestFreezeWritesAppSpecAndWorldSnapshot(t *testing.T) {
	w := world.New()
	w.App.Name, w.App.Module = "blog", "example.com/blog"
	w.Entities["posts"] = &world.Entity{
		Name: "posts", OwnerField: "user_id", SearchFields: []string{"title", "body"},
		Fields: []world.Field{{Name: "title", Type: "string", Required: true}, {Name: "body", Type: "text"}},
	}
	w.Pages["/posts"] = &world.Page{
		Path: "/posts", Name: "posts", Title: "Posts",
		Tree: world.Node{Kind: "page_header", Props: map[string]any{"title": "Posts"}},
	}
	w.Nav = []world.NavItem{{Label: "Posts", Href: "/posts"}}
	dir := t.TempDir()
	if err := freeze.Freeze(w, dir); err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	buf, err := os.ReadFile(filepath.Join(dir, "gofastr.yml"))
	if err != nil {
		t.Fatalf("read gofastr.yml: %v", err)
	}
	yml := string(buf)
	for _, want := range []string{"name: blog", "module: example.com/blog", "api_prefix: api", "owner_field: user_id", "search_fields:", "route: /posts", "nav:"} {
		if !strings.Contains(yml, want) {
			t.Errorf("gofastr.yml missing %q:\n%s", want, yml)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "entities")); !os.IsNotExist(err) {
		t.Errorf("legacy entities/ output should be gone; stat err=%v", err)
	}
	snapshot, err := os.ReadFile(filepath.Join(dir, "world.json"))
	if err != nil {
		t.Fatalf("read world.json: %v", err)
	}
	var got world.World
	if err := json.Unmarshal(snapshot, &got); err != nil {
		t.Fatalf("unmarshal world snapshot: %v", err)
	}
	if got.App.Name != "blog" || got.Entities["posts"].OwnerField != "user_id" {
		t.Fatalf("snapshot lost current world fields: %+v", got)
	}
}

func TestFreezeIdempotent(t *testing.T) {
	w := world.New()
	w.Entities["posts"] = &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	dir := t.TempDir()
	if err := freeze.Freeze(w, dir); err != nil {
		t.Fatalf("first: %v", err)
	}
	first, err := os.ReadFile(filepath.Join(dir, "gofastr.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := freeze.Freeze(w, dir); err != nil {
		t.Fatalf("second: %v", err)
	}
	second, _ := os.ReadFile(filepath.Join(dir, "gofastr.yml"))
	if string(first) != string(second) {
		t.Fatalf("freeze output changed across identical runs:\n--- first ---\n%s\n--- second ---\n%s", first, second)
	}
}

func TestFreezeRejectsNilWorld(t *testing.T) {
	if err := freeze.Freeze(nil, t.TempDir()); err == nil {
		t.Fatal("nil world should error")
	}
}

func TestFreezeRejectsAppSpecThatCannotGraduate(t *testing.T) {
	w := world.New()
	w.Entities["records"] = &world.Entity{Name: "records", MultiTenant: true}
	if err := freeze.Freeze(w, t.TempDir()); err == nil || !strings.Contains(err.Error(), "tenant resolver") {
		t.Fatalf("expected actionable multi-tenant graduation error, got %v", err)
	}
}

func TestAppSpecKeepsLegacyRelationTarget(t *testing.T) {
	w := world.New()
	w.Entities["posts"] = &world.Entity{
		Name:      "posts",
		Relations: []world.Relation{{Name: "author", To: "users", Type: "belongs_to", ForeignKey: "user_id"}},
	}
	yml := string(mustAppSpecYAML(t, w))
	if !strings.Contains(yml, "entity: users") || strings.Contains(yml, "to: users") {
		t.Fatalf("legacy relation target did not normalize:\n%s", yml)
	}
}

func TestFreezeEmitsSecretEnvRefs(t *testing.T) {
	w := world.New()
	w.App.Name, w.App.Module = "blog", "example.com/blog"
	w.App.Auth.Enabled = true
	w.App.Auth.JWTSecret = "SUPER-SECRET-JWT-VALUE" // nosecret: test fixture
	w.App.Admin.Enabled = true
	w.App.Admin.SeedEmail = "admin@example.com"
	w.App.Admin.SeedPassword = "SUPER-SECRET-ADMIN-PW" // nosecret: test fixture
	w.Entities["posts"] = &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	dir := t.TempDir()
	if err := freeze.Freeze(w, dir); err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	assertTreeLacksSecrets(t, dir, "SUPER-SECRET-JWT-VALUE", "SUPER-SECRET-ADMIN-PW")
	yml, err := os.ReadFile(filepath.Join(dir, "gofastr.yml"))
	if err != nil {
		t.Fatalf("read gofastr.yml: %v", err)
	}
	for _, want := range []string{"${JWT_SECRET}", "${ADMIN_SEED_PASSWORD}"} {
		if !strings.Contains(string(yml), want) {
			t.Errorf("frozen gofastr.yml lacks %s:\n%s", want, yml)
		}
	}
	info, err := os.Stat(filepath.Join(dir, "world.json"))
	if err != nil {
		t.Fatalf("stat world.json: %v", err)
	}
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not portable on Windows")
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Errorf("SECURITY: [disclosure] world.json is mode %#o", perm)
	}
}

func TestFreezeOmitsDSNPassword(t *testing.T) {
	w := world.New()
	w.App.Name, w.App.Module = "blog", "example.com/blog"
	w.App.DBDriver = "postgres"
	w.App.DBURL = "postgres://kiln:S3CRET-DB-PASSWORD@db.internal:5432/prod"
	w.App.Auth.Enabled = true
	w.App.Auth.JWTSecret = "SUPER-SECRET-JWT-VALUE" // nosecret: test fixture
	w.Entities["posts"] = &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	dir := t.TempDir()
	if err := freeze.Freeze(w, dir); err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	assertTreeLacksSecrets(t, dir, "S3CRET-DB-PASSWORD")
}

func TestFreezeKeepsCredentialFreeDSNVerbatim(t *testing.T) {
	w := world.New()
	w.App.Name, w.App.Module, w.App.DBDriver, w.App.DBURL = "blog", "example.com/blog", "sqlite", "file:blog.db"
	w.App.Auth.DevMode = true
	w.Entities["posts"] = &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	if buf := mustAppSpecYAML(t, w); !strings.Contains(string(buf), "file:blog.db") {
		t.Errorf("credential-free DSN was substituted away:\n%s", buf)
	}
}

func TestFreezeKeepsTheEngineOfAReplacedDSN(t *testing.T) {
	w := world.New()
	w.App.Name, w.App.Module = "blog", "example.com/blog"
	w.App.DBURL = "postgres://kiln:S3CRET-DB-PASSWORD@db.internal:5432/prod"
	if buf := mustAppSpecYAML(t, w); !strings.Contains(string(buf), "driver: postgres") {
		t.Errorf("the spec lost its engine:\n%s", buf)
	}
}

func TestFreezeWorldJSONOwnerOnlyOnOverwrite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	w := world.New()
	w.App.Name, w.App.Module, w.App.DBDriver = "blog", "example.com/blog", "postgres"
	w.App.DBURL = "postgres://kiln:S3CRET-DB-PASSWORD@db.internal:5432/prod"
	w.App.Auth.Enabled = true
	w.App.Auth.JWTSecret = "SUPER-SECRET-JWT-VALUE" // nosecret: test fixture
	w.Entities["worldpermcanary"] = &world.Entity{Name: "worldpermcanary", Fields: []world.Field{{Name: "title", Type: "string"}}}
	dir := t.TempDir()
	path := filepath.Join(dir, "world.json")
	if err := os.WriteFile(path, []byte("stale snapshot\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := freeze.Freeze(w, dir); err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	if body, err := os.ReadFile(path); err != nil || !strings.Contains(string(body), "worldpermcanary") {
		t.Fatalf("world.json overwrite check failed: err=%v body=%q", err, body)
	}
	if fi, err := os.Stat(path); err != nil {
		t.Fatalf("stat world.json: %v", err)
	} else if fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("SECURITY: [freeze-worldjson-mode] world.json is %v after overwrite", fi.Mode().Perm())
	}
}

func TestFreezeEndpointsSettingsShape(t *testing.T) {
	w := ordersWorld()
	w.Entities["orders"].Endpoints = []world.EntityEndpoint{{Method: "post", Path: "/orders/{id}/refund", Name: "refund_order", Description: "Refund an order.", MCP: true}}
	w.Endpoints = []*world.EndpointStub{{Method: "GET", Path: "totals", Entity: "orders", Handler: "order_totals"}, {Method: "GET", Path: "summary", Entity: "orders", Handler: "OrderSummary"}}
	doc, buf := mustParseAppSpec(t, w)
	got, err := settings.DecodeEndpoints(doc.Map["endpoints"], "endpoints")
	if err != nil {
		t.Fatalf("DecodeEndpoints: %v\n%s", err, buf)
	}
	want := []settings.Endpoint{
		{Name: "refund_order", Entity: "orders", Method: "POST", Path: "{id}/refund", Handler: "entities/orders_endpoints.go#RefundOrder", Description: "Refund an order.", MCP: true},
		{Name: "get_totals", Entity: "orders", Method: "GET", Path: "totals", Handler: "entities/orders_endpoints.go#OrderTotals"},
		{Name: "get_summary", Entity: "orders", Method: "GET", Path: "summary", Handler: "entities/orders_endpoints.go#OrderSummary"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("endpoints = %+v\nwant %+v\n%s", got, want, buf)
	}
	if doc.Map["entities"].List[0].Map["endpoints"] != nil {
		t.Errorf("the entity still lists endpoints:\n%s", buf)
	}
}

func TestFreezeRefusesEntitylessRoutes(t *testing.T) {
	for name, edit := range map[string]func(*world.World){
		"route": func(w *world.World) {
			w.Routes = []*world.Route{{Method: "GET", Path: "/healthz", Action: world.Action{Kind: "respond"}}}
		},
		"no entity": func(w *world.World) { w.Endpoints = []*world.EndpointStub{{Method: "GET", Path: "/healthz"}} },
		"outside its entity": func(w *world.World) {
			w.Endpoints = []*world.EndpointStub{{Method: "GET", Path: "/reports/daily", Entity: "orders"}}
		},
		"unknown entity": func(w *world.World) {
			w.Endpoints = []*world.EndpointStub{{Method: "GET", Path: "daily", Entity: "reports"}}
		},
	} {
		w := ordersWorld()
		edit(w)
		_, err := freeze.AppSpecYAML(w)
		if err == nil {
			t.Errorf("%s: froze", name)
			continue
		}
		if name != "unknown entity" && !strings.Contains(err.Error(), "owned Go") {
			t.Errorf("%s: %v does not point to a hand-registered route", name, err)
		}
	}
}

func TestFreezeStripsTheEntityTable(t *testing.T) {
	w := ordersWorld()
	w.Entities["orders"].Table = "shop_orders"
	w.Endpoints = []*world.EndpointStub{{Method: "POST", Path: "/shop_orders/{id}/refund", Entity: "orders", Handler: "RefundOrder"}}
	doc, buf := mustParseAppSpec(t, w)
	if got, err := settings.DecodeEndpoints(doc.Map["endpoints"], "endpoints"); err != nil || len(got) != 1 || got[0].Path != "{id}/refund" {
		t.Fatalf("endpoints = %+v, err = %v\n%s", got, err, buf)
	}
	w.Endpoints[0].Path = "/orders/{id}/refund"
	if _, err := freeze.AppSpecYAML(w); err == nil {
		t.Error("froze a path under the entity's name, which is not its route")
	}
}

func TestFreezeRefusesOneRouteTwice(t *testing.T) {
	w := ordersWorld()
	w.Endpoints = []*world.EndpointStub{
		{Method: "POST", Path: "{id}/refund", Entity: "orders", Name: "refund"},
		{Method: "POST", Path: "{order_id}/refund", Entity: "orders", Name: "refund_again"},
	}
	if _, err := freeze.AppSpecYAML(w); err == nil || !strings.Contains(err.Error(), "route already") {
		t.Fatalf("err = %v, want the route refusal", err)
	}
}

func TestFreezeHookNotSilentlyDropped(t *testing.T) {
	w := forgeTasksWorld()
	const hookID = "tasks_before_create_validate"
	w.Hooks = []*world.Hook{{ID: hookID, Entity: "tasks", When: "before_create", Action: world.Action{Kind: world.ActionValidate}}}
	doc, buf := mustParseAppSpec(t, w)
	hooks := doc.Map["hooks"]
	if hooks == nil || hooks.Kind != coreyaml.List || len(hooks.List) == 0 {
		t.Fatalf("freeze dropped live-enforced hooks:\n%s", buf)
	}
	found := slices.ContainsFunc(hooks.List, func(h *coreyaml.Node) bool {
		if h == nil || h.Kind != coreyaml.Map {
			return false
		}
		id, e, when := h.Map["id"], h.Map["entity"], h.Map["when"]
		return (id != nil && id.Value == hookID) || (e != nil && when != nil && e.Value == "tasks" && when.Value == "before_create")
	})
	if !found {
		t.Errorf("app spec lacks hook %q:\n%s", hookID, buf)
	}
	dir := t.TempDir()
	if err := freeze.Freeze(w, dir); err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	if snap, err := os.ReadFile(filepath.Join(dir, "world.json")); err != nil || !strings.Contains(string(snap), hookID) {
		t.Errorf("world.json lost hook %q: err=%v", hookID, err)
	}
}

func checkHandlerIdent(t *testing.T, name, id, surface string, item *coreyaml.Node, buf []byte) {
	t.Helper()
	if item == nil || item.Kind != coreyaml.Map {
		return
	}
	handler := item.Map["handler"]
	if handler == nil || handler.Kind != coreyaml.Scalar {
		t.Errorf("SECURITY: %s: %s entry for id %q carries no handler:\n%s", name, surface, id, buf)
		return
	}
	if surface == "endpoints" {
		file, ident, _ := strings.Cut(handler.Value.(string), "#")
		if file != "entities/tasks_endpoints.go" || !token.IsIdentifier(ident) || !token.IsExported(ident) {
			t.Errorf("%s: endpoint handler %q is not entities/tasks_endpoints.go#<exported Go name>", name, handler.Value)
		}
		return
	}
	if !validGoIdent(handler.Value.(string)) {
		t.Errorf("%s: %s handler %q is not a valid Go identifier", name, surface, handler.Value)
	}
}

func checkSurfaceHandlerIdents(t *testing.T, name, id, surface string, doc *coreyaml.Node, buf []byte) {
	t.Helper()
	list := doc.Map[surface]
	if list == nil || list.Kind != coreyaml.List || len(list.List) == 0 {
		t.Fatalf("%s: no %s surface in app spec:\n%s", name, surface, buf)
	}
	for _, item := range list.List {
		checkHandlerIdent(t, name, id, surface, item, buf)
	}
}

func TestHandlerNamesAreGoIdentifiers(t *testing.T) {
	for name, id := range map[string]string{
		"emoji id": "🔴🔴🔴", "punctuation id": "???", "spaces only": "   ", "slashes and dots": "../rm -rf", "digit led": "9lives",
	} {
		w := forgeTasksWorld()
		w.Hooks = []*world.Hook{{ID: id, Entity: "tasks", When: "before_create", Action: world.Action{Kind: world.ActionValidate}}}
		w.Endpoints = []*world.EndpointStub{{Name: id, Entity: "tasks", Method: "GET", Path: "/tasks/x"}}
		doc, buf := mustParseAppSpec(t, w)
		checkSurfaceHandlerIdents(t, name, id, "hooks", doc, buf)
		checkSurfaceHandlerIdents(t, name, id, "endpoints", doc, buf)
	}
	w := forgeTasksWorld()
	w.Hooks = []*world.Hook{{ID: "tasks_before_create_validate", Entity: "tasks", When: "before_create", Action: world.Action{Kind: world.ActionValidate}}}
	if buf := mustAppSpecYAML(t, w); !strings.Contains(string(buf), "tasks_before_create_validate") {
		t.Errorf("control: ordinary hook handler vanished:\n%s", buf)
	}
}

func validGoIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r == '_':
		case r >= '0' && r <= '9':
			if i == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func TestHookConditionSurvivesAppSpec(t *testing.T) {
	w := forgeTasksWorld()
	const cond = `contains(entity.title, "a: b #c") && len(entity.title) > 0`
	w.Hooks = []*world.Hook{{
		ID: "tasks_after_create", Entity: "tasks", When: "after_create",
		Condition: cond, Action: world.Action{Kind: world.ActionAudit, Params: map[string]any{"channel": "audit"}},
	}}
	doc, buf := mustParseAppSpec(t, w)
	hooks := doc.Map["hooks"]
	if hooks == nil || hooks.Kind != coreyaml.List || len(hooks.List) != 1 {
		t.Fatalf("expected one hook:\n%s", buf)
	}
	desc := hooks.List[0].Map["description"]
	if desc == nil || desc.Kind != coreyaml.Scalar {
		t.Fatalf("hook carries no description:\n%s", buf)
	}
	got, _ := desc.Value.(string)
	if !strings.Contains(got, cond) || !strings.Contains(got, world.ActionAudit) {
		t.Errorf("description lost condition or action kind: got %q", got)
	}
}

func assertSeedTagListRoundTrip(t *testing.T, first, second string) {
	t.Helper()
	buf := mustAppSpecYAML(t, seedWorld(map[string]any{"title": "Ship", "tags": []any{first, second}}))
	tags := parseSeedRow(t, buf).Map["tags"]
	if tags == nil || tags.Kind != coreyaml.List || len(tags.List) != 2 || tags.List[0].Value != first {
		t.Fatalf("tag list [%q, %q] did not round-trip:\n%s", first, second, buf)
	}
}

func TestAppSpecQuotesCommaInList(t *testing.T) {
	assertSeedTagListRoundTrip(t, "Unlimited users, unlimited projects", "SSO")
}

func TestAppSpecQuotesApostropheInList(t *testing.T) {
	assertSeedTagListRoundTrip(t, "it's live", "done")
}

func TestAppSpecStringScalarsRoundTrip(t *testing.T) {
	buf := mustAppSpecYAML(t, seedWorld(map[string]any{"title": "0x10", "tags": []any{"0o10", "1e999"}}))
	row := parseSeedRow(t, buf)
	if got := row.Map["title"].Value; got != "0x10" {
		t.Errorf("title = %#v, want string %q", got, "0x10")
	}
	if tags := row.Map["tags"]; tags == nil || len(tags.List) != 2 || tags.List[0].Value != "0o10" || tags.List[1].Value != "1e999" {
		t.Errorf("tags did not round-trip as strings:\n%s", buf)
	}
}

func TestAppSpecSeedRowScalarListOnly(t *testing.T) {
	buf := mustAppSpecYAML(t, seedWorld(map[string]any{"tags": []any{"a", "b"}}))
	row := parseSeedRow(t, buf)
	if tags := row.Map["tags"]; tags == nil || tags.Kind != coreyaml.List || len(tags.List) != 2 || len(row.Map) != 1 {
		t.Fatalf("scalar-list row did not round-trip:\n%s", buf)
	}
}

func TestAppSpecRejectsMapOnlySeedRow(t *testing.T) {
	if _, err := freeze.AppSpecYAML(seedWorld(map[string]any{"settings": map[string]any{"a": 1}})); err == nil || !strings.Contains(err.Error(), "settings") {
		t.Fatalf("want loud error naming settings, got %v", err)
	}
}

func TestAppSpecRejectsUnsafeSeedKey(t *testing.T) {
	if _, err := freeze.AppSpecYAML(seedWorld(map[string]any{"aria: label": "v"})); err == nil || !strings.Contains(err.Error(), "aria: label") {
		t.Fatalf("want loud error naming key, got %v", err)
	}
}

func TestAppSpecRejectsUnrepresentablePropKeys(t *testing.T) {
	keys := []string{"", "probe\x7fKey", "probe\u202eKey", "probe\u200bKey", "probe\xffKey"}
	for b := range 0x20 {
		keys = append(keys, "probe"+string(rune(b))+"Key")
	}
	for _, key := range keys {
		t.Run(strconv.Quote(key), func(t *testing.T) {
			buf, err := freeze.AppSpecYAML(propKeyWorld(key, "x"))
			if err == nil {
				_, parseErr := coreyaml.Parse(string(buf))
				t.Fatalf("freeze wrote YAML for key %q; parse error: %v", key, parseErr)
			}
			if len(buf) != 0 || !strings.Contains(err.Error(), "screens[0].body[0].props.meta") ||
				(key != "" && !strings.Contains(err.Error(), strconv.Quote(key))) {
				t.Fatalf("want error naming key %q and map and no YAML, got %q, %q", key, buf, err)
			}
			if strings.ContainsFunc(err.Error(), func(r rune) bool { return !unicode.IsPrint(r) }) {
				t.Fatalf("error contains non-printable characters: %q", err)
			}
		})
	}
}

func TestAppSpecPropKeysRoundTrip(t *testing.T) {
	const value = "x"
	for _, key := range []string{"probeKey", "probe: #Key", "`back\\slash'\"key", "- key", "&key", "*key", "!key"} {
		t.Run(key, func(t *testing.T) {
			w := propKeyWorld(key, value)
			w.Pages["/"].Tree.Props["rows"] = []any{map[string]any{key: value}}
			doc, buf := mustParseAppSpec(t, w)
			props := doc.Map["screens"].List[0].Map["body"].List[0].Map["props"].Map
			if got := props["meta"].Map[key]; got == nil || got.Value != value {
				t.Errorf("prop map key %q did not round-trip: %s", key, buf)
			}
			if got := props["rows"].List[0].Map[key]; got == nil || got.Value != value {
				t.Errorf("first key %q of list item did not round-trip: %s", key, buf)
			}
		})
	}
}

func TestAppSpecRejectsInvalidUTF8SeedValue(t *testing.T) {
	buf, err := freeze.AppSpecYAML(seedWorld(map[string]any{"tags": []any{"a\xffb"}}))
	if err == nil {
		t.Fatalf("invalid UTF-8 was emitted as %q", parseSeedRow(t, buf).Map["tags"].List[0].Value)
	}
	if len(buf) != 0 || !strings.Contains(err.Error(), "seed[0].rows[0].tags[0]") || !strings.Contains(err.Error(), "invalid UTF-8") {
		t.Fatalf("want path-specific UTF-8 refusal, got %q, %v", buf, err)
	}
}

func TestAppSpecQuotesBareColonScalar(t *testing.T) {
	buf := mustAppSpecYAML(t, seedWorld(map[string]any{"title": "Ship", "tags": []any{"09:30", []any{"a"}}}))
	tags := parseSeedRow(t, buf).Map["tags"]
	if tags == nil || tags.Kind != coreyaml.List || len(tags.List) != 2 || tags.List[0].Value != "09:30" {
		t.Fatalf("colon scalar corrupted:\n%s", buf)
	}
}

func TestAppSpecKeepsBigIntegers(t *testing.T) {
	const exact int64 = 9007199254740993
	big, huge := json.Number("9007199254740993"), json.Number("100000000000000000000")
	buf := mustAppSpecYAML(t, seedWorld(map[string]any{"title": big, "tags": []any{big}, "settings": huge}))
	row := parseSeedRow(t, buf)
	if row.Map["title"].Value != exact {
		t.Errorf("block scalar = %#v, want int64 %d\n%s", row.Map["title"].Value, exact, buf)
	}
	if row.Map["settings"].Value != 1e20 {
		t.Errorf("past-int64 scalar = %#v, want float64 1e20\n%s", row.Map["settings"].Value, buf)
	}
	if tags := row.Map["tags"]; tags == nil || len(tags.List) != 1 || tags.List[0].Value != exact {
		t.Errorf("flow list item did not round-trip as int64 %d\n%s", exact, buf)
	}
}

func TestAppSpecEmptyMapRoundTrips(t *testing.T) {
	buf := mustAppSpecYAML(t, seedWorld(map[string]any{"title": "Ship", "settings": map[string]any{}, "tags": map[string]any{"inner": map[string]any{}}}))
	row := parseSeedRow(t, buf)
	if s := row.Map["settings"]; s == nil || s.Kind != coreyaml.Map || len(s.Map) != 0 {
		t.Fatalf("settings did not round-trip as empty map: %#v\n%s", s, buf)
	}
	tags := row.Map["tags"]
	if tags == nil || tags.Kind != coreyaml.Map {
		t.Fatalf("tags did not round-trip as map:\n%s", buf)
	}
	if in := tags.Map["inner"]; in == nil || in.Kind != coreyaml.Map || len(in.Map) != 0 {
		t.Fatalf("nested empty map did not round-trip: %#v\n%s", in, buf)
	}
}

func TestFreezePWACrossOriginRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		startURL, scope string
		bad             bool
	}{
		"scheme-relative start_url": {"//evil.example/pwa", "/", true},
		"absolute start_url":        {"https://evil.example/", "/", true},
		"backslash start_url":       {"/\\evil.example/", "/", true},
		"scheme-relative scope":     {"/app", "//evil.example/", true},
		"ordinary paths":            {"/app", "/app", false},
	} {
		w := world.New()
		w.App = world.AppConfig{Name: "pwa", Module: "example.com/pwa", DBDriver: "sqlite", DBURL: "pwa.db",
			PWA: world.PWAConfig{Enabled: true, Display: "standalone", StartURL: tc.startURL, Scope: tc.scope}}
		_, err := freeze.AppSpecYAML(w)
		if tc.bad && err == nil {
			t.Errorf("SECURITY: %s: start_url=%q scope=%q graduated", name, tc.startURL, tc.scope)
		}
		if !tc.bad && err != nil {
			t.Errorf("%s: ordinary PWA paths rejected: %v", name, err)
		}
	}
}

func TestProdAuthWithoutSecretRefused(t *testing.T) {
	newWorld := func(devMode bool) *world.World {
		w := world.New()
		w.App = world.AppConfig{Name: "a", Module: "example.com/a", DBDriver: "sqlite", DBURL: "a.db", Auth: world.AuthConfig{Enabled: true, DevMode: devMode}}
		return w
	}
	if _, err := freeze.AppSpecYAML(newWorld(false)); err == nil {
		t.Error("SECURITY: production auth without jwt_secret graduated")
	}
	if _, err := freeze.AppSpecYAML(newWorld(true)); err != nil {
		t.Errorf("dev_mode auth refused: %v", err)
	}
}

func TestFreezeRefusesSeedsLiveRefuses(t *testing.T) {
	newWorld := func(seed *world.Seed) *world.World {
		w := world.New()
		w.App = world.AppConfig{Name: "s", Module: "example.com/s", DBDriver: "sqlite", DBURL: "s.db"}
		w.Entities["posts"] = &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
		w.Seeds = []*world.Seed{seed}
		return w
	}
	for name, seed := range map[string]*world.Seed{
		"orphan entity":         {Entity: "ghost", Rows: []map[string]any{{"title": "x"}}},
		"non-ident entity name": {Entity: `posts" ; DROP TABLE posts; --`, Rows: []map[string]any{{"title": "x"}}},
		"non-ident row key":     {Entity: "posts", Rows: []map[string]any{{`title") VALUES('x'); --`: "x"}}},
	} {
		if _, err := freeze.AppSpecYAML(newWorld(seed)); err == nil {
			t.Errorf("SECURITY: %s graduated", name)
		}
	}
	hostile := newWorld(&world.Seed{Entity: "posts", Rows: []map[string]any{{"title": "x"}}})
	hostile.Entities["posts"].Table = `posts" ; DROP TABLE posts; --`
	if _, err := freeze.AppSpecYAML(hostile); err == nil {
		t.Errorf("SECURITY: hostile entity table graduated")
	}
	if _, err := freeze.AppSpecYAML(newWorld(&world.Seed{Entity: "posts", Rows: []map[string]any{{"title": "ok"}}})); err != nil {
		t.Errorf("ordinary seed refused: %v", err)
	}
}

func TestFreezePWANamesStartURLFirst(t *testing.T) {
	w := world.New()
	w.App = world.AppConfig{Name: "pwa", Module: "example.com/pwa", DBDriver: "sqlite", DBURL: "pwa.db",
		PWA: world.PWAConfig{Enabled: true, Display: "standalone", StartURL: "app", Scope: "app"}}
	for range 32 {
		if _, err := freeze.AppSpecYAML(w); err == nil || !strings.Contains(err.Error(), "start_url") {
			t.Fatalf("got %v, want start_url error", err)
		}
	}
}

func TestFreezeEntityLLMMD(t *testing.T) {
	for _, config := range []string{`{}`, `{"llm_md":false}`, `{"llm_md":true}`} {
		t.Run(config, func(t *testing.T) {
			w := world.New()
			if err := json.Unmarshal([]byte(config), &w.App); err != nil {
				t.Fatal(err)
			}
			node, buf := mustParseAppSpec(t, w)
			if got := node.Map["app"].Map["entity_llm_md"]; got == nil || got.Value != w.App.LLMMD {
				t.Fatalf("entity_llm_md missing or wrong for LLMMD=%v:\n%s", w.App.LLMMD, buf)
			}
			if (node.Map["app"].Map["llm_md"] != nil) != w.App.LLMMD {
				t.Fatal("UI llm_md emission changed")
			}
		})
	}
}

func TestFreezeDebugEndpoints(t *testing.T) {
	var specs [2][]byte
	for i, enabled := range []bool{false, true} {
		w := world.New()
		w.App.DebugEndpoints = enabled
		dir := t.TempDir()
		if err := freeze.Freeze(w, dir); err != nil {
			t.Fatalf("debug_endpoints=%v: %v", enabled, err)
		}
		spec, err := os.ReadFile(filepath.Join(dir, "gofastr.yml"))
		if err != nil {
			t.Fatal(err)
		}
		specs[i] = spec
		warnings := freeze.GraduationWarnings(w)
		if enabled != (len(warnings) == 1 && strings.Contains(warnings[0], "debug routes are not carried")) {
			t.Fatalf("debug_endpoints=%v: warnings %q", enabled, warnings)
		}
	}
	if string(specs[0]) != string(specs[1]) {
		t.Fatalf("debug_endpoints changed app spec:\n%s\n---\n%s", specs[0], specs[1])
	}
}

func TestRefusedFreezeCreatesNoDirectory(t *testing.T) {
	w := world.New()
	w.App.JSONCase = "snake"
	root := t.TempDir()
	if err := freeze.Freeze(w, filepath.Join(root, "a", "b", "out")); err == nil {
		t.Fatal("want refusal")
	}
	if _, err := os.Stat(filepath.Join(root, "a")); !os.IsNotExist(err) {
		t.Fatalf("refused freeze created its output tree: %v", err)
	}
}

func checkJSONCaseRefusal(t *testing.T, casing, dir string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "json_case") {
		t.Fatalf("json_case %q: want refusal, got %v", casing, err)
	}
	if casing != "invalid" && (!strings.Contains(err.Error(), "CaseSnake") || !strings.Contains(err.Error(), "camel")) {
		t.Fatalf("missing migration instructions: %v", err)
	}
	for _, name := range []string{"gofastr.yml", "world.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("refused freeze wrote %s: %v", name, err)
		}
	}
}

func TestFreezeJSONCaseContract(t *testing.T) {
	for _, casing := range []string{"", "camel", "camelCase", "snake", "snake_case", "invalid"} {
		t.Run(casing, func(t *testing.T) {
			w := world.New()
			w.App.JSONCase = casing
			dir := t.TempDir()
			err := freeze.Freeze(w, dir)
			if casing == "" || casing == "camel" || casing == "camelCase" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			checkJSONCaseRefusal(t, casing, dir, err)
		})
	}
}

func TestFreezeScreenNamesUnique(t *testing.T) {
	w := world.New()
	tree := world.Node{Kind: "div"}
	for _, p := range []*world.Page{
		{Path: "/", Tree: tree}, {Path: "/home", Tree: tree}, {Path: "/home/2", Tree: tree},
		{Path: "/a", Name: "About", Tree: tree}, {Path: "/about", Tree: tree},
	} {
		w.Pages[p.Path] = p
	}
	doc, buf := mustParseAppSpec(t, w)
	got := map[string]string{}
	for _, s := range doc.Map["screens"].List {
		route, name := s.Map["route"].Value.(string), s.Map["name"].Value.(string)
		for r, n := range got {
			if n == name {
				t.Fatalf("%s and %s both froze to screen %q:\n%s", r, route, name, buf)
			}
		}
		got[route] = name
	}
	for route, name := range map[string]string{"/": "home", "/home": "home_2", "/home/2": "home_2_2", "/a": "About", "/about": "about_2"} {
		if got[route] != name {
			t.Errorf("screen for %s = %q, want %q", route, got[route], name)
		}
	}
}

func TestFreezeMergesSeedsPerEntity(t *testing.T) {
	w := mergeWorld(
		&world.Seed{Entity: "posts", Rows: []map[string]any{{"title": "a"}}, Count: 2},
		&world.Seed{Entity: "tags", Rows: []map[string]any{{"title": "t"}}},
		&world.Seed{Entity: "posts", Rows: []map[string]any{{"title": "b"}}, Count: 3, Weights: map[string]map[string]int{"status": {"draft": 1, "live": 3}}},
	)
	doc, buf := mustParseAppSpec(t, w)
	seed := doc.Map["seed"]
	if seed == nil || len(seed.List) != 2 {
		t.Fatalf("want 2 seed blocks:\n%s", buf)
	}
	posts := seed.List[0].Map
	if posts["entity"].Value != "posts" || seed.List[1].Map["entity"].Value != "tags" {
		t.Fatalf("blocks out of order:\n%s", buf)
	}
	var titles []string
	for _, row := range posts["rows"].List {
		titles = append(titles, fmt.Sprint(row.Map["title"].Value))
	}
	if strings.Join(titles, ",") != "a,b" {
		t.Errorf("merged rows = %v, want a,b", titles)
	}
	if posts["count"] == nil || fmt.Sprint(posts["count"].Value) != "5" {
		t.Errorf("merged count missing or not 5:\n%s", buf)
	}
	if wt := posts["weights"]; wt == nil || wt.Map["status"] == nil || fmt.Sprint(wt.Map["status"].Map["live"].Value) != "3" {
		t.Errorf("merged weights lost status weights:\n%s", buf)
	}
}

func TestFreezeRefusesWeightConflict(t *testing.T) {
	w := mergeWorld(
		&world.Seed{Entity: "posts", Count: 2, Weights: map[string]map[string]int{"status": {"draft": 1}}},
		&world.Seed{Entity: "posts", Count: 2, Weights: map[string]map[string]int{"status": {"live": 1}}},
	)
	if _, err := freeze.AppSpecYAML(w); err == nil || !strings.Contains(err.Error(), `"status"`) {
		t.Fatalf("conflicting weights = %v, want refusal naming column", err)
	}
	same := mergeWorld(
		&world.Seed{Entity: "posts", Count: 2, Weights: map[string]map[string]int{"status": {"draft": 1}}},
		&world.Seed{Entity: "posts", Count: 2, Weights: map[string]map[string]int{"status": {"draft": 1}}},
	)
	if _, err := freeze.AppSpecYAML(same); err != nil {
		t.Fatalf("identical weights refused: %v", err)
	}
}
