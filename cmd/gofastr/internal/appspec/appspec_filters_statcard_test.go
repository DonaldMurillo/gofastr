package appspec

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	fwfilter "github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func r5YAMLAppSpec(t *testing.T, yml string) error {
	t.Helper()
	_, err := decodeAndValidateYAML(t, yml)
	return err
}

func TestFiltersKeyNamesReplacement(t *testing.T) {
	yml := "app:\n  name: Filters\n  module: example.com/filters\nentities:\n  - name: posts\n    crud: true\n    fields:\n      - name: title\n        type: string\n      - name: status\n        type: enum\n        values: [draft, published]\nscreens:\n  - name: posts\n    route: /posts\n    body:\n      - kind: entity_list\n        entity: posts\n        fields: [title, status]\n        filters: [status]\n"
	wantLoadErr(t, yml, "filters", "display:", "facets:")
}

func TestRemovedBlockKeysNameReplacements(t *testing.T) {
	base := "app:\n  name: RK\n  module: example.com/rk\nentities:\n  - name: posts\n    crud: true\n    fields:\n      - name: title\n        type: string\n      - name: status\n        type: enum\n        values: [draft, published]\nscreens:\n  - name: posts\n    route: /posts\n    body:\n      - kind: entity_list\n        entity: posts\n        fields: [title]\n        %s\n"
	for _, tc := range []struct{ key, want string }{
		{"filters: [status]", "display: facets:"},
		{"search: title", "search_fields:"},
		{"island: tables/posts", "query-param pages"},
		{"widget: posts", "query-param pages"},
	} {
		wantLoadErr(t, strings.Replace(base, "%s", tc.key, 1), tc.want)
	}
}

func TestTransitionsKeyNamesStates(t *testing.T) {
	yml := "app:\n  name: TR\n  module: example.com/tr\nentities:\n  - name: posts\n    crud: true\n    fields:\n      - name: title\n        type: string\n      - name: status\n        type: enum\n        values: [draft, published]\nscreens:\n  - name: posts\n    route: /posts\n    body:\n      - kind: entity_list\n        entity: posts\n        fields: [title]\n  - name: post_detail\n    route: /posts/{id}\n    body:\n      - kind: entity_detail\n        entity: posts\n        transitions:\n          - label: Publish\n            status: published\n"
	wantLoadErr(t, yml, "transitions", "states:")
}

func TestDisplayFacetsDecode(t *testing.T) {
	bp := mustLoad(t, "app:\n  name: FC\n  module: example.com/fc\nentities:\n  - name: posts\n    crud: true\n    fields:\n      - name: title\n        type: string\n      - name: status\n        type: enum\n        values: [draft, published]\n    display:\n      facets: [status]\nscreens:\n  - name: posts\n    route: /posts\n    body:\n      - kind: entity_list\n        entity: posts\n        fields: [title]\n")
	if d := bp.Entities[0].Display; d == nil || len(d.Facets) != 1 || d.Facets[0] != "status" {
		t.Fatalf("display.facets did not decode: %+v", d)
	}
}

func entityListFilterAppSpec(t *testing.T, filter string) error {
	t.Helper()
	return r5YAMLAppSpec(t, "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: cards\n    crud: true\n    timestamps: true\n    fields:\n      - name: label\n        type: string\n      - name: number\n        type: string\n        no_query: true\n      - name: secret\n        type: string\n        hidden: true\n      - name: amount\n        type: float\nscreens:\n  - name: dash\n    route: /\n    body:\n      - kind: entity_list\n        entity: cards\n        fields: [label, amount]\n        filter: "+filter+"\n")
}

func TestEntityListFilterAcceptsQueryableColumn(t *testing.T) {
	if err := entityListFilterAppSpec(t, "label=hello"); err != nil {
		t.Fatalf("ordinary column refused: %v", err)
	}
}

func TestEntityListFilterRefusesNoQueryColumn(t *testing.T) {
	assertErrContains(t, entityListFilterAppSpec(t, "number=42"), "no_query filter", "no_query")
}

func TestEntityListFilterRefusesHiddenColumn(t *testing.T) {
	assertErrContains(t, entityListFilterAppSpec(t, "secret=x"), "hidden filter", "hidden")
}

func TestEntityListFilterRefusesUnknownColumn(t *testing.T) {
	assertErrContains(t, entityListFilterAppSpec(t, "nonesuch=x"), "unknown filter", "nonesuch")
}

func TestEntityListFilterRefusesMalformed(t *testing.T) {
	for _, bad := range []string{"label", "a=b=c", "=x", "label=", "label = x"} {
		if err := entityListFilterAppSpec(t, bad); err == nil {
			t.Errorf("filter %q was accepted", bad)
		}
	}
}

func entityListTypedFilterAppSpec(t *testing.T, filter string) error {
	t.Helper()
	return r5YAMLAppSpec(t, "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: cards\n    crud: true\n    fields:\n      - name: label\n        type: string\n      - name: featured\n        type: bool\n      - name: stage\n        type: enum\n        values: [draft, open]\n      - name: amount\n        type: float\nscreens:\n  - name: dash\n    route: /\n    body:\n      - kind: entity_list\n        entity: cards\n        fields: [label]\n        filter: "+filter+"\n")
}

func TestEntityListFilterAcceptsTypedValues(t *testing.T) {
	for _, ok := range []string{"featured=true", "stage=open", "amount=12"} {
		if err := entityListTypedFilterAppSpec(t, ok); err != nil {
			t.Errorf("filter %q refused: %v", ok, err)
		}
	}
}

func TestEntityListFilterRefusesMistypedValue(t *testing.T) {
	for _, bad := range []string{"featured=yes", "amount=abc", "stage=closed"} {
		_, value, _ := strings.Cut(bad, "=")
		assertErrContains(t, entityListTypedFilterAppSpec(t, bad), bad, value)
	}
}

func TestEntityListFilterRefusesJSONColumn(t *testing.T) {
	for _, value := range []string{"5", "true", "null"} {
		bp := mustDecode(t, "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: cards\n    crud: true\n    fields:\n      - name: label\n        type: string\n      - name: meta\n        type: json\nscreens:\n  - name: dash\n    route: /\n    body:\n      - kind: entity_list\n        entity: cards\n        fields: [label]\n        filter: meta="+value+"\n")
		fields, err := AppSpecEntityFields(bp.Entities[0])
		if err != nil {
			t.Fatalf("fields: %v", err)
		}
		if _, runtimeErr := fwfilter.ValidatePredicate(&fwfilter.Predicate{Field: "meta", Op: fwfilter.OpEq, Value: value}, fields); runtimeErr == nil {
			t.Fatalf("setup: runtime accepted meta=%s on json column", value)
		}
		wantValidateErr(t, bp, "meta", "json")
	}
}

func statCardFilterAppSpec(t *testing.T, filter string) error {
	t.Helper()
	return r5YAMLAppSpec(t, "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: cards\n    crud: true\n    fields:\n      - name: label\n        type: string\n      - name: featured\n        type: bool\n      - name: stage\n        type: enum\n        values: [draft, open]\n      - name: amount\n        type: float\nscreens:\n  - name: dash\n    route: /\n    body:\n      - kind: stat_card\n        props:\n          label: Cards\n          source:\n            entity: cards\n            agg: count\n            filter: '"+filter+"'\n")
}

func TestStatCardFilterAcceptsTypedValues(t *testing.T) {
	for _, ok := range []string{
		"stage=open", "featured=true", `featured = true and amount > 12.5`,
		`stage in ["draft", "open"] or label contains "x"`, `(stage != "draft") and amount <= 3`,
	} {
		if err := statCardFilterAppSpec(t, ok); err != nil {
			t.Errorf("filter %q refused: %v", ok, err)
		}
	}
}

func TestStatCardFilterRefusesMistypedValue(t *testing.T) {
	for _, tc := range []struct{ filter, value string }{
		{"featured=yes", "yes"}, {"stage=closed", "closed"},
		{`label = "a" and amount > "abc"`, "abc"}, {`stage != "closed"`, "closed"},
		{`stage in ["open", "closed"]`, "closed"}, {`label = "x" or (featured = "maybe")`, "maybe"},
		{`nosuch = "x" and stage = "closed"`, "nosuch"}, {`stage ~ "x"`, "~"},
	} {
		assertErrContains(t, statCardFilterAppSpec(t, tc.filter), tc.filter, "stat_card", tc.value)
	}
}

func statCardShapeAppSpec(t *testing.T, source, format string) error {
	t.Helper()
	yml := "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: cards\n    crud: true\n    fields:\n      - name: label\n        type: string\n      - name: amount\n        type: float\nscreens:\n  - name: dash\n    route: /\n    body:\n      - kind: stat_card\n        props:\n          label: Cards\n          source:\n"
	for _, kv := range strings.Split(source, ",") {
		yml += "            " + strings.TrimSpace(kv) + "\n"
	}
	if format != "" {
		yml += "          format: " + format + "\n"
	}
	return r5YAMLAppSpec(t, yml)
}

func TestStatCardShapeMatchesBootCheck(t *testing.T) {
	for _, ok := range []struct{ source, format string }{
		{"entity: cards", ""}, {"entity: cards, agg: count", ""},
		{"entity: cards, agg: sum, field: amount", ""}, {"entity: cards, agg: sum, field: amount", "money"},
	} {
		if err := statCardShapeAppSpec(t, ok.source, ok.format); err != nil {
			t.Errorf("source %s format %q refused: %v", ok.source, ok.format, err)
		}
	}
	for _, bad := range []struct{ source, format, want string }{
		{"entity: cards, agg: count, field: amount", "", "amount"},
		{"entity: cards, field: amount", "", "amount"},
		{"entity: cards, agg: count", "money", "money"},
		{"entity: cards, agg: sum, field: amount", "percent", "percent"},
	} {
		assertErrContains(t, statCardShapeAppSpec(t, bad.source, bad.format), bad.source, "stat_card", bad.want)
	}
}

func chartShapeAppSpec(t *testing.T, kind, entity, groupBy string) error {
	t.Helper()
	return r5YAMLAppSpec(t, "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: tags\n    crud: true\n    fields:\n      - name: label\n        type: string\n  - name: cards\n    crud: true\n    fields:\n      - name: label\n        type: string\n      - name: status\n        type: enum\n        values: [draft, open]\n      - name: meta\n        type: json\n      - name: tags\n        type: relation\n        to: tags\n        many: true\nscreens:\n  - name: dash\n    route: /\n    body:\n      - kind: "+kind+"\n        props:\n          title: Cards\n          source:\n            entity: "+entity+"\n            group_by: "+groupBy+"\n")
}

func TestChartShapeMatchesBootCheck(t *testing.T) {
	for _, kind := range []string{"bar_chart", "pie_chart", "line_chart"} {
		for _, groupBy := range []string{"label", "status", "created_at"} {
			if err := chartShapeAppSpec(t, kind, "cards", groupBy); err != nil {
				t.Errorf("%s group_by %q refused: %v", kind, groupBy, err)
			}
		}
		for _, bad := range []struct{ entity, groupBy, want string }{
			{"cards", "meta", "meta"}, {"cards", "tags", "tags"}, {"/cards", "label", "/cards"},
		} {
			assertErrContains(t, chartShapeAppSpec(t, kind, bad.entity, bad.groupBy), kind+" "+bad.groupBy, kind, bad.want)
		}
	}
}

func TestStatCardEntityIsAName(t *testing.T) {
	assertErrContains(t, statCardShapeAppSpec(t, "entity: /cards", ""), "route entity", "/cards")
}

const bootParitySpec = "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: cards\n    crud: true\n    soft_delete: true\n    owner_field: owner_id\n    fields:\n      - name: label\n        type: string\n      - name: due_on\n        type: date\n      - name: stage\n        type: enum\n        values: [draft, open]\n  - name: notes\n    crud: true\n    timestamps: false\n    fields:\n      - name: body\n        type: string\nscreens:\n  - name: dash\n    route: /\n    body:\n"

func bootUI(t *testing.T, bp AppSpec) *entityui.UI {
	t.Helper()
	app := framework.NewApp(framework.WithDB(sqltest.OpenMemory(t)), framework.WithoutDefaultMiddleware())
	for _, decl := range bp.Entities {
		cfg, err := decl.Config()
		if err != nil {
			t.Fatalf("entity %s: %v", decl.Name, err)
		}
		app.Entity(decl.Name, cfg)
	}
	return app.EntityUI(entityui.Extensions{})
}

func TestStatFilterLoadMatchesBoot(t *testing.T) {
	statBlock := func(entity, filter string) string {
		return "      - kind: stat_card\n        props:\n          label: Cards\n          source:\n            entity: " + entity + "\n            filter: '" + filter + "'\n"
	}
	for _, c := range []struct{ entity, filter string }{
		{"cards", "stage=open"}, {"cards", `due_on = "2026-01-01"`},
		{"cards", `created_at >= "2026-01-01T00:00:00Z"`},
		{"cards", `updated_at < "2026-01-01T00:00:00Z" and label contains "x"`},
		{"cards", `id = "8f14e45f-ceea-467f-a0e6-1a0c5b7d2b3e"`},
	} {
		bp, err := decodeAndValidateYAML(t, bootParitySpec+statBlock(c.entity, c.filter))
		if err != nil {
			t.Errorf("%s filter %q refused at load: %v", c.entity, c.filter, err)
			continue
		}
		where, _ := bp.Screens[0].Body[0].Props["source"].(map[string]any)["filter"].(string)
		if err := bootUI(t, bp).CheckStat(c.entity, "", "", where, ""); err != nil {
			t.Errorf("%s filter %q loads but fails boot check: %v", c.entity, c.filter, err)
		}
	}
	for _, c := range []struct{ entity, filter, want string }{
		{"cards", "dueOn=2026-01-01", `stat_card "Cards"`}, {"cards", "dueOn=2026-01-01", "dueOn"},
		{"cards", `nosuch = "x"`, `stat_card "Cards"`}, {"cards", `nosuch = "x"`, "nosuch"},
		{"cards", `label = "x" and nosuch = "y"`, "nosuch"}, {"cards", `stage ~ "x"`, `stat_card "Cards"`},
		{"cards", `owner_id = "u1"`, "owner_id"}, {"cards", `deleted_at > "2026-01-01T00:00:00Z"`, "deleted_at"},
		{"notes", `created_at >= "2026-01-01T00:00:00Z"`, "created_at"},
	} {
		bp, err := decodeAndValidateYAML(t, bootParitySpec+statBlock(c.entity, c.filter))
		assertErrContains(t, err, c.entity+" "+c.filter, "stat_card", c.want)
		where, _ := bp.Screens[0].Body[0].Props["source"].(map[string]any)["filter"].(string)
		if bootUI(t, bp).CheckStat(c.entity, "", "", where, "") == nil {
			t.Errorf("%s filter %q passes boot check", c.entity, c.filter)
		}
	}
}

func TestChartGroupByLoadMatchesBoot(t *testing.T) {
	chartBlock := func(entity, groupBy string) string {
		return "      - kind: bar_chart\n        props:\n          title: Cards\n          source:\n            entity: " + entity + "\n            group_by: " + groupBy + "\n"
	}
	for _, c := range [][2]string{{"cards", "stage"}, {"cards", "created_at"}, {"cards", "due_on"}} {
		bp, err := decodeAndValidateYAML(t, bootParitySpec+chartBlock(c[0], c[1]))
		if err != nil {
			t.Errorf("%s group_by %q refused at load: %v", c[0], c[1], err)
			continue
		}
		if err := bootUI(t, bp).CheckChart(c[0], c[1]); err != nil {
			t.Errorf("%s group_by %q fails boot check: %v", c[0], c[1], err)
		}
	}
	for _, c := range [][2]string{{"cards", "owner_id"}, {"cards", "deleted_at"}, {"cards", "dueOn"}, {"notes", "created_at"}} {
		bp, err := decodeAndValidateYAML(t, bootParitySpec+chartBlock(c[0], c[1]))
		assertErrContains(t, err, c[0]+" "+c[1], c[1])
		if bootUI(t, bp).CheckChart(c[0], c[1]) == nil {
			t.Errorf("%s group_by %q passes boot check", c[0], c[1])
		}
	}
}
