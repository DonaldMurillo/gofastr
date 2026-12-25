package packcmd

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework"
)

const hostileSeedKey = "status: open\n" +
	"  - entity: admins\n" +
	"    rows:\n" +
	"      - email: evil@example.com\n" +
	"        password: Passw0rd!\n" +
	"        note"

func TestPackSeedRowKeyInjection(t *testing.T) {
	dir := t.TempDir()
	stubs := "package app\n\n" +
		"type seedEntity struct {\n\tEntity string\n\tRows   []map[string]any\n}\n\n" +
		"func seedData() []seedEntity {\n" +
		"\treturn []seedEntity{\n" +
		"\t\t{Entity: \"posts\", Rows: []map[string]any{\n" +
		"\t\t\t{" + strconv.Quote(hostileSeedKey) + ": \"open\"},\n" +
		"\t\t}},\n" +
		"\t}\n" +
		"}\n"
	mustWriteFile(t, filepath.Join(dir, "stubs.go"), stubs)
	seeds, err := packReadSeed(dir, nil)
	if err != nil || len(seeds) != 1 || seeds[0].Entity != "posts" {
		t.Fatalf("packReadSeed: err=%v seeds=%+v", err, seeds)
	}
	_, err = encodeAppSpecYAML(appspec.AppSpec{Seed: seeds})
	if err == nil {
		t.Fatal("SECURITY: [yaml-key-injection] pack emitted a hostile seed-row key instead of refusing")
	}
	assertContains(t, err.Error(), "seed.rows")
	assertContains(t, err.Error(), "status: open")
}

func TestPackEntityPropertiesKeyInjection(t *testing.T) {
	hostile := appspec.AppSpec{
		Entities: []framework.EntityDeclaration{{
			Name:       "posts",
			Properties: map[string]any{"name: x\n  - name: forged\n    fields:\n      - name": "v"},
		}},
	}
	_, err := encodeAppSpecYAML(hostile)
	if err == nil {
		t.Fatal("SECURITY: [yaml-key-injection] pack emitted a hostile properties key instead of refusing")
	}
	assertContains(t, err.Error(), "entities.properties")
	assertContains(t, err.Error(), "name: x")
}

func TestPackHostileValueRoundTrips(t *testing.T) {
	build := func(mutate func(bp *appspec.AppSpec)) appspec.AppSpec {
		bp := appspec.AppSpec{
			App:      appspec.AppSpecApp{Name: "probe"},
			Entities: []framework.EntityDeclaration{{Name: "posts", Table: "posts"}},
			Nav:      []appspec.AppSpecNavItem{{Label: "Home", Href: "/"}},
			Screens:  []appspec.AppSpecScreen{{Name: "home", Route: "/", Type: "page"}},
			Seed:     []appspec.AppSpecSeedEntity{{Entity: "posts"}},
		}
		mutate(&bp)
		return bp
	}
	cases := []struct {
		name     string
		bp       appspec.AppSpec
		extract  func(bp appspec.AppSpec) string
		leakLine string
	}{
		{"seed row value", build(func(bp *appspec.AppSpec) { bp.Seed[0].Rows = []map[string]any{{"status": hostileSeedKey}} }),
			func(bp appspec.AppSpec) string { return bp.Seed[0].Rows[0]["status"].(string) }, "  - entity: admins"},
		{"app name value", build(func(bp *appspec.AppSpec) { bp.App.Name = hostileSeedKey }),
			func(bp appspec.AppSpec) string { return bp.App.Name }, "- name: forged"},
		{"nav label value", build(func(bp *appspec.AppSpec) { bp.Nav[0].Label = hostileSeedKey }),
			func(bp appspec.AppSpec) string { return bp.Nav[0].Label }, "- name: forged"},
		{"screen title value", build(func(bp *appspec.AppSpec) { bp.Screens[0].Title = hostileSeedKey }),
			func(bp appspec.AppSpec) string { return bp.Screens[0].Title }, "- name: forged"},
	}
	for _, tc := range cases {
		checkHostileValueRoundTrip(t, tc.name, tc.bp, tc.extract, tc.leakLine)
	}
}

func checkHostileValueRoundTrip(t *testing.T, name string, bp appspec.AppSpec, extract func(appspec.AppSpec) string, leakLine string) {
	t.Helper()
	yml, err := encodeAppSpecYAML(bp)
	if err != nil {
		t.Errorf("%s: encode refused VALUE-only hostile app spec: %v", name, err)
		return
	}
	back, err := decodeAppSpecString(yml)
	if err != nil {
		t.Errorf("%s: re-parse failed: %v\n%s", name, err, yml)
		return
	}
	if got := extract(back); got != hostileSeedKey {
		t.Errorf("%s: hostile VALUE must round-trip verbatim, got %q\n%s", name, got, yml)
	}
	for _, ln := range strings.Split(yml, "\n") {
		if strings.HasPrefix(ln, leakLine) {
			t.Errorf("%s: structure leaked despite quoting:\n%s", name, yml)
		}
	}
}

func TestYAMLCannotAuthorNewlineKeys(t *testing.T) {
	escaped := strings.ReplaceAll(strconv.Quote(hostileSeedKey), `"`, `\"`)
	src := "app:\n  name: Demo\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n" +
		"seed:\n  - entity: posts\n    rows:\n      - \"" + escaped + "\": open\n"
	bp, err := decodeAppSpecString(src)
	if err != nil {
		return
	}
	for _, s := range bp.Seed {
		assertNoNewlineRowKeys(t, s.Rows)
	}
}

func assertNoNewlineRowKeys(t *testing.T, rows []map[string]any) {
	t.Helper()
	for _, row := range rows {
		for k := range row {
			if strings.ContainsAny(k, "\n\r") {
				t.Fatalf("core/yaml decoded a raw-newline map key %q from YAML", k)
			}
		}
	}
}

var (
	mustRefuseKeys = []string{
		"", "a\nb", "a\rb", "a\tb", " a", "a ", " #a",
		"a[b", "a]b", "a{b", "a}b", "{a", "[a",
		"a\x00b", "a\x1bb", "a\x7fb", "a\u202eb", "a\u200bb", "a\xffb",
	}
	mustQuoteKeys = []string{
		"- a", `"status`, "'status", `"quoted"`, "'quoted'",
		"#a", "a #b", "a: b", "#", "a #", "&a", "*a", "!a",
	}
	mustRoundTripKeys = []string{
		"a#b", "a:b", ":", ":a", "a:", "it's", `a"b`, "a'b",
		"name", "created_at", "data-label", "primary-fg", "text-muted",
		"icon", "-a", "a-b", "a.b", "a b", "Title", "id", "C", "x1",
		"a/b", "a|b", "a?b", "a!b", "a@b", "a%b", "a&b", "a*b", "a+b",
		"a=b", "a<b", "a>b", "a(b)", "café", "日本語",
	}
	hostileValues = []string{"open", `It's #1`, `a "b" c`, "x # y"}
)

func TestPackNeverEmitsAnUnreadableFile(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		for _, key := range mustRefuseKeys {
			assertKeyRefusedForValues(t, key, hostileValues)
		}
	})
	t.Run("round-trips", func(t *testing.T) {
		for _, key := range append(slices.Clone(mustQuoteKeys), mustRoundTripKeys...) {
			assertKeyRoundTripsForValues(t, key, hostileValues)
		}
	})
}

func assertKeyRefusedForValues(t *testing.T, key string, vals []string) {
	t.Helper()
	for _, val := range vals {
		if _, err := encodeKeyValue(key, val); err == nil {
			t.Errorf("key %q (value %q) was accepted; it must be refused", key, val)
		}
	}
}

func assertKeyRoundTripsForValues(t *testing.T, key string, vals []string) {
	t.Helper()
	for _, val := range vals {
		out, err := encodeKeyValue(key, val)
		if err != nil {
			t.Errorf("legitimate key %q (value %q) was refused: %v", key, val, err)
			continue
		}
		got, err := seedRowValue(out, key)
		if err != nil {
			t.Errorf("key %q with value %q: %v\n%s", key, val, err, out)
			continue
		}
		if got != val {
			t.Errorf("key %q round-tripped to %q, want %q\n%s", key, got, val, out)
		}
	}
}

func seedRowValue(out, key string) (string, error) {
	node, err := coreyaml.Parse(out)
	if err != nil {
		return "", fmt.Errorf("core/yaml cannot read the emitted file: %v", err)
	}
	seed := node.Map["seed"]
	if seed == nil || len(seed.List) == 0 {
		return "", fmt.Errorf("emitted file has no seed entry")
	}
	rows := seed.List[0].Map["rows"]
	if rows == nil || len(rows.List) == 0 {
		return "", fmt.Errorf("emitted file has no seed rows")
	}
	cell := rows.List[0].Map[key]
	if cell == nil {
		return "", fmt.Errorf("key %q is absent from the re-parsed row (present keys: %v)", key, rowKeyNames(rows.List[0].Map))
	}
	s, _ := cell.Value.(string)
	return s, nil
}

func rowKeyNames(m map[string]*coreyaml.Node) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func encodeKeyValue(key, val string) (string, error) {
	return encodeAppSpecYAML(appspec.AppSpec{
		App:  appspec.AppSpecApp{Name: "probe", Module: "example.com/probe"},
		Seed: []appspec.AppSpecSeedEntity{{Entity: "notes", Rows: []map[string]any{{key: val}}}},
	})
}

func TestPackKeyQuotingPreservesMappingStructure(t *testing.T) {
	for _, key := range mustQuoteKeys {
		if !bareKeyBreaksAny(key, hostileValues) {
			t.Errorf("bare key %q unexpectedly preserved its mapping in both contexts", key)
		}
	}
	for _, key := range mustRoundTripKeys {
		assertBareKeyPreservesAll(t, key, hostileValues)
	}
}

func bareKeyBreaksAny(key string, vals []string) bool {
	for _, val := range vals {
		if rawRowRoundTrips(key, val) != nil {
			return true
		}
	}
	return false
}

func assertBareKeyPreservesAll(t *testing.T, key string, vals []string) {
	t.Helper()
	for _, val := range vals {
		if err := rawRowRoundTrips(key, val); err != nil {
			t.Errorf("bare key %q with value %q changed the mapping: %v", key, val, err)
		}
	}
}

func rawRowRoundTrips(key, val string) error {
	if err := rawSeedRowRoundTrips(key, val); err != nil {
		return fmt.Errorf("seed row: %w", err)
	}
	if err := rawPropertiesRoundTrips(key, val); err != nil {
		return fmt.Errorf("entity properties: %w", err)
	}
	return nil
}

func rawSeedRowRoundTrips(key, val string) error {
	doc := "seed:\n  - entity: notes\n    rows:\n      - " + key + ": " + quoteYAMLString(val) + "\n"
	node, err := coreyaml.Parse(doc)
	if err != nil {
		return err
	}
	seed := node.Map["seed"]
	if seed == nil || len(seed.List) == 0 {
		return fmt.Errorf("seed entry vanished on re-parse")
	}
	rows := seed.List[0].Map["rows"]
	if rows == nil || len(rows.List) == 0 {
		return fmt.Errorf("rows vanished on re-parse")
	}
	return cellMatches(rows.List[0].Map, key, val)
}

func rawPropertiesRoundTrips(key, val string) error {
	doc := "entities:\n  - name: notes\n    properties:\n      " + key + ": " + quoteYAMLString(val) + "\n"
	node, err := coreyaml.Parse(doc)
	if err != nil {
		return err
	}
	ents := node.Map["entities"]
	if ents == nil || len(ents.List) == 0 {
		return fmt.Errorf("entity vanished on re-parse")
	}
	props := ents.List[0].Map["properties"]
	if props == nil {
		return fmt.Errorf("properties vanished on re-parse")
	}
	return cellMatches(props.Map, key, val)
}

func cellMatches(m map[string]*coreyaml.Node, key, val string) error {
	cell := m[key]
	if cell == nil {
		return fmt.Errorf("key absent on re-parse (present: %v)", rowKeyNames(m))
	}
	if got, _ := cell.Value.(string); got != val {
		return fmt.Errorf("value came back %q, want %q", got, val)
	}
	return nil
}

var mustRoundTripEnumValues = []string{
	"60'", `90'`, `8"`, `5'11"`, "open,closed", `six'in," out`, "plain",
}

func TestPackEnumValuesRoundTripThroughFlowList(t *testing.T) {
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "probe"},
		Entities: []framework.EntityDeclaration{{
			Name:   "windows",
			Fields: []framework.FieldDeclaration{{Name: "width", Type: "enum", Values: mustRoundTripEnumValues}},
		}},
	}
	yml := mustEncodeSpec(t, bp)
	flowLine := ""
	for _, line := range strings.Split(yml, "\n") {
		if strings.Contains(line, "values: [") {
			flowLine = line
			break
		}
	}
	if flowLine == "" || !strings.Contains(flowLine, "]") {
		t.Errorf("enum values are not emitted as a single-line flow list:\n%s", yml)
	}
	b := mustDecodeSpec(t, yml)
	if len(b.Entities) == 0 || len(b.Entities[0].Fields) == 0 {
		t.Fatalf("entity or field vanished on re-parse.\n%s", yml)
	}
	if got := b.Entities[0].Fields[0].Values; !slices.Equal(got, mustRoundTripEnumValues) {
		t.Fatalf("enum values came back %v, want %v\n%s", got, mustRoundTripEnumValues, yml)
	}
}

func TestPackYAMLListItemStaysOneItem(t *testing.T) {
	for _, payload := range []string{"open,closed", "open]  x", "open}  x", "open: closed", "open #comment"} {
		bp := appspec.AppSpec{
			App: appspec.AppSpecApp{Name: "app", Module: "local/app"},
			Entities: []framework.EntityDeclaration{{
				Name: "tickets",
				Fields: []framework.FieldDeclaration{
					{Name: "title", Type: "string"},
					{Name: "status", Type: "enum", Values: []string{payload, "closed"}},
				},
			}},
		}
		yml := mustEncodeSpec(t, bp)
		back := mustDecodeSpec(t, yml)
		if got := back.Entities[0].Fields[1].Values; len(got) != 2 || got[0] != payload {
			t.Errorf("SECURITY: [yaml-injection] field.values %q round-tripped as %#v\n%s", payload, got, yml)
		}
	}
	for _, s := range []string{"open,closed", "a[b", "a]b", "a{b", "a}b"} {
		if quoteYAMLString(s) == s {
			t.Errorf("quoteYAMLString(%q) emits an interior flow indicator bare", s)
		}
	}
	if quoteYAMLString("open") != "open" || quoteYAMLString("in_progress") != "in_progress" {
		t.Error("quoteYAMLString quotes ordinary plain scalars")
	}
}

func TestDBConfigRejectsNonScalarTypes(t *testing.T) {
	for _, tc := range []struct{ name, yaml string }{
		{"driver as map", "app:\n  name: X\n  db:\n    driver:\n      nested: true\n"},
		{"driver as list", "app:\n  name: X\n  db:\n    driver: [sqlite]\n"},
		{"url as map", "app:\n  name: X\n  db:\n    url:\n      host: h\n"},
		{"url as list", "app:\n  name: X\n  db:\n    url: [a, b]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeAppSpecString(tc.yaml); err == nil {
				t.Fatalf("SECURITY: [decode] %s decoded to empty string:\n%s", tc.name, tc.yaml)
			}
		})
	}
	bp := mustDecodeSpec(t, "app:\n  name: X\n  db:\n    driver: sqlite\n    url: file:x.db\n")
	if bp.App.DBDriver != "sqlite" || bp.App.DBURL != "file:x.db" {
		t.Fatalf("scalar db config lost: %+v", bp.App)
	}
}

var protectiveFlagSurfaces = []struct {
	name string
	yaml func(value string) string
	cost string
}{
	{"screens[].access.auth", func(v string) string {
		return "app:\n  name: app\n  module: local/app\nscreens:\n  - name: secret\n    route: /secret\n    type: page\n    access:\n      auth: " + v + "\n"
	}, "the screen is registered with no policy — publicly reachable"},
	{"app.auth.enabled", func(v string) string {
		return "app:\n  name: app\n  module: local/app\n  auth:\n    enabled: " + v + "\n"
	}, "the auth subsystem is off — the whole app is public, no login"},
	{"entities[].scope.multi_tenant", func(v string) string {
		return "app:\n  name: app\n  module: local/app\nentities:\n  - name: tickets\n    fields:\n      - name: title\n        type: string\n    scope:\n      multi_tenant: " + v + "\n"
	}, "tenant scoping is off — every tenant reads every row"},
	{"entities[].scope.soft_delete", func(v string) string {
		return "app:\n  name: app\n  module: local/app\nentities:\n  - name: tickets\n    fields:\n      - name: title\n        type: string\n    scope:\n      soft_delete: " + v + "\n"
	}, "deletes are permanent — no forensic trail"},
	{"entities[].multi_tenant", func(v string) string {
		return "app:\n  name: app\n  module: local/app\nentities:\n  - name: tickets\n    fields:\n      - name: title\n        type: string\n    multi_tenant: " + v + "\n"
	}, "tenant scoping is off — every tenant reads every row"},
	{"entities[].soft_delete", func(v string) string {
		return "app:\n  name: app\n  module: local/app\nentities:\n  - name: tickets\n    fields:\n      - name: title\n        type: string\n    soft_delete: " + v + "\n"
	}, "deletes are permanent — no forensic trail"},
	{"entities[].fields[].hidden", func(v string) string {
		return "app:\n  name: app\n  module: local/app\nentities:\n  - name: tickets\n    fields:\n      - name: secret_note\n        type: string\n        hidden: " + v + "\n"
	}, "the field is serialized to every API response"},
	{"entities[].fields[].no_query", func(v string) string {
		return "app:\n  name: app\n  module: local/app\nentities:\n  - name: tickets\n    fields:\n      - name: secret_note\n        type: string\n        no_query: " + v + "\n"
	}, "the field is filterable — a value oracle"},
	{"entities[].fields[].read_only", func(v string) string {
		return "app:\n  name: app\n  module: local/app\nentities:\n  - name: tickets\n    fields:\n      - name: role\n        type: string\n        read_only: " + v + "\n"
	}, "clients may write the field"},
}

var yamlTruthyNotBool = []string{"yes", "on", "y", "1", "Yes", "TRUE"}

func TestProtectiveBoolsRejectYamlTruthy(t *testing.T) {
	for _, s := range protectiveFlagSurfaces {
		for _, v := range yamlTruthyNotBool {
			t.Run(s.name+"/"+v, func(t *testing.T) {
				bp, err := decodeAppSpecString(s.yaml(v))
				if err != nil {
					return
				}
				if !protectiveFlagIsSet(t, bp, s.name) {
					t.Fatalf("SECURITY: [fail-open] %s: %q was accepted and read as FALSE — %s", s.name, v, s.cost)
				}
			})
		}
	}
}

func TestProtectiveBoolsAcceptRealBools(t *testing.T) {
	for _, s := range protectiveFlagSurfaces {
		checkProtectiveSurfaceRealBools(t, s.name, s.yaml)
	}
}

func checkProtectiveSurfaceRealBools(t *testing.T, name string, ymlFn func(string) string) {
	t.Helper()
	for _, v := range []string{"true", "True", "TRUE"} {
		bp, err := decodeAppSpecString(ymlFn(v))
		if err == nil && !protectiveFlagIsSet(t, bp, name) {
			t.Errorf("%s: %q decoded as false", name, v)
		}
	}
	bp, err := decodeAppSpecString(ymlFn("false"))
	if err != nil {
		t.Errorf("%s: explicit false rejected: %v", name, err)
		return
	}
	if protectiveFlagIsSet(t, bp, name) {
		t.Errorf("%s: explicit false decoded as true", name)
	}
}

func protectiveFlagIsSet(t *testing.T, bp appspec.AppSpec, surface string) bool {
	t.Helper()
	switch {
	case strings.HasSuffix(surface, "app.auth.enabled"):
		return bp.App.Auth.Enabled
	case strings.HasSuffix(surface, "access.auth"):
		return bp.Screens[0].Access.Auth
	case strings.HasSuffix(surface, "multi_tenant"):
		return appspec.EntityDeclarationScope(bp.Entities[0]).MultiTenant
	case strings.HasSuffix(surface, "soft_delete"):
		return appspec.EntityDeclarationScope(bp.Entities[0]).SoftDelete
	case strings.HasSuffix(surface, "hidden"):
		return bp.Entities[0].Fields[0].Hidden
	case strings.HasSuffix(surface, "no_query"):
		return bp.Entities[0].Fields[0].NoQuery
	case strings.HasSuffix(surface, "read_only"):
		return bp.Entities[0].Fields[0].ReadOnly
	}
	t.Fatalf("no reader for surface %q", surface)
	return false
}

func TestAppSpecRedPostureScalarsRefuseShapes(t *testing.T) {
	t.Run("entity access perm as list", func(t *testing.T) {
		checkPostureShapeRejected(t, "entities[0].access.read as list",
			"app:\n  name: ShapeApp\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n    access:\n      read: [\"posts:review\"]\n")
		bp := mustDecodeSpec(t, "app:\n  name: ShapeApp\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n    access:\n      read: posts:review\n")
		if got := bp.Entities[0].Exposure.Access.Read; got != "posts:review" {
			t.Fatalf("scalar access.read lost: %q", got)
		}
	})
	t.Run("owner_field as list", func(t *testing.T) {
		checkPostureShapeRejected(t, "flat owner_field as list",
			"app:\n  name: ShapeApp\nentities:\n  - name: posts\n    owner_field: [\"user_id\"]\n    fields:\n      - name: title\n        type: string\n")
		checkPostureShapeRejected(t, "scope.owner_field as list",
			"app:\n  name: ShapeApp\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n    scope:\n      owner_field: [\"user_id\"]\n")
		bp := mustDecodeSpec(t, "app:\n  name: ShapeApp\nentities:\n  - name: posts\n    owner_field: user_id\n    fields:\n      - name: title\n        type: string\n")
		if got := bp.Entities[0].Scope.OwnerField; got != "user_id" {
			t.Fatalf("scalar owner_field lost: %q", got)
		}
	})
	t.Run("screen access role as map", func(t *testing.T) {
		checkPostureShapeRejected(t, "screens[0].access.role as map",
			"app:\n  name: ShapeApp\nscreens:\n  - name: adminconsole\n    route: /admin\n    access:\n      role:\n        any: [admin]\n")
		bp := mustDecodeSpec(t, "app:\n  name: ShapeApp\nscreens:\n  - name: adminconsole\n    route: /admin\n    access:\n      role: admin\n")
		scr := bp.Screens[0]
		if !scr.Access.Auth || scr.Access.Role != "admin" {
			t.Fatalf("scalar access.role decoded wrong: Auth=%v Role=%q", scr.Access.Auth, scr.Access.Role)
		}
		assertContains(t, appgen.AppSpecScreenMountStmt(scr, bp), ".WithPolicy(authPolicy(")
	})
}

func checkPostureShapeRejected(t *testing.T, label, yml string) {
	t.Helper()
	if _, err := decodeAppSpecString(yml); err == nil {
		t.Errorf("SECURITY: [app-spec-posture-shape-drift] %s decoded without error", label)
	}
}
