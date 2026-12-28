package appspec

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework"
)

func decodeAndValidateYAML(t *testing.T, yml string) (AppSpec, error) {
	t.Helper()
	node, err := coreyaml.Parse(yml)
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, yml)
	}
	bp, err := DecodeAppSpec(node)
	if err != nil {
		return bp, err
	}
	return bp, ValidateAppSpec(bp)
}

func r5AppSpec(t *testing.T, block string) error {
	t.Helper()
	_, err := decodeAndValidateYAML(t, "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: cards\n    crud: true\n    timestamps: true\n    fields:\n      - name: label\n        type: string\n      - name: number\n        type: string\n        no_query: true\n      - name: amount\n        type: float\nscreens:\n  - name: dash\n    route: /\n    body:\n"+block)
	return err
}

func TestNoQuerySearchFieldRejected(t *testing.T) {
	wantDecodeErr(t, "app:\n  name: cards\nentities:\n  - name: cards\n    search_fields: [number]\n    fields:\n      - name: number\n        type: string\n        no_query: true\n", "no_query")
}

func TestNoQueryAcceptedInAppSpec(t *testing.T) {
	bp := mustDecode(t, "app:\n  name: cards\nentities:\n  - name: cards\n    fields:\n      - name: number\n        type: string\n        no_query: true\n")
	var found *framework.FieldDeclaration
	for i := range bp.Entities {
		for j := range bp.Entities[i].Fields {
			if bp.Entities[i].Fields[j].Name == "number" {
				found = &bp.Entities[i].Fields[j]
			}
		}
	}
	if found == nil || !found.NoQuery {
		t.Fatalf("no_query field missing or false: %#v", bp.Entities)
	}
}

func TestPackReadsNoQueryFromSource(t *testing.T) {
	src := "package p\nvar x = []schema.Field{\n\t{Name: \"number\", Type: schema.String, NoQuery: true},\n\t{Name: \"label\", Type: schema.String},\n}"
	file, err := parser.ParseFile(token.NewFileSet(), "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var lit ast.Expr
	ast.Inspect(file, func(n ast.Node) bool {
		if cl, ok := n.(*ast.CompositeLit); ok && lit == nil {
			lit = cl
			return false
		}
		return true
	})
	fields, err := packReadFields(lit)
	if err != nil || len(fields) != 2 || !fields[0].NoQuery || fields[1].NoQuery {
		t.Fatalf("packReadFields = %+v, %v", fields, err)
	}
}

func TestNoQuerySearchBlockRejected(t *testing.T) {
	wantLoadErr(t, clitest.AppSpecWithNoQuery+"\nscreens:\n  - name: cards\n    route: /cards\n    body:\n      - kind: entity_list\n        entity: cards\n        fields: [label]\n        search: number\n", "search_fields:")
}

func TestSearchFieldsAcceptsPlainColumns(t *testing.T) {
	bp := mustDecode(t, clitest.AppSpecWithNoQuery)
	bp.Entities[0].SearchFields = []string{"label"}
	if err := ValidateAppSpec(bp); err != nil {
		t.Errorf("search_fields: label must stay valid, got %v", err)
	}
}

func TestStatCardNoQueryFilterRejected(t *testing.T) {
	bp := mustDecode(t, clitest.AppSpecWithNoQuery+"\nscreens:\n  - name: dash\n    route: /dash\n    body:\n      - kind: stat_card\n        props:\n          label: Matching\n          source:\n            entity: cards\n            agg: count\n            filter: number=4111\n")
	wantValidateErr(t, bp, "no_query")
}

func TestStatCardPlainFilterAccepted(t *testing.T) {
	bp := mustDecode(t, clitest.AppSpecWithNoQuery+"\nscreens:\n  - name: dash\n    route: /dash\n    body:\n      - kind: stat_card\n        props:\n          label: Matching\n          source:\n            entity: cards\n            agg: count\n            filter: label=gold\n")
	if err := ValidateAppSpec(bp); err != nil {
		t.Errorf("plain column filter must stay valid, got %v", err)
	}
}

func TestEntityListNoQueryFacetRejected(t *testing.T) {
	wantLoadErr(t, clitest.AppSpecWithNoQuery+"\nscreens:\n  - name: cards\n    route: /cards\n    body:\n      - kind: entity_list\n        entity: cards\n        fields: [label, number]\n        filters: [number]\n", "display:", "facets:")
}

func TestChartGroupByRefusesMaskedColumn(t *testing.T) {
	for _, kind := range []string{"bar_chart", "pie_chart", "line_chart"} {
		err := r5AppSpec(t, "      - kind: "+kind+"\n        props:\n          source:\n            entity: cards\n            group_by: number\n")
		assertErrContains(t, err, kind+" masked group_by", "no_query")
	}
}

func TestChartGroupByRefusesUnknownColumn(t *testing.T) {
	if err := r5AppSpec(t, "      - kind: bar_chart\n        props:\n          source:\n            entity: cards\n            group_by: no_such_column\n"); err == nil {
		t.Fatal("bar_chart group_by accepted unknown column")
	}
}

func TestStatCardSumRefusesMaskedColumn(t *testing.T) {
	err := r5AppSpec(t, "      - kind: stat_card\n        props:\n          label: Total\n          source:\n            entity: cards\n            agg: sum\n            field: number\n")
	assertErrContains(t, err, "stat_card sum masked", "no_query", "number")
}

func TestStatCardAggIsExact(t *testing.T) {
	stat := func(agg, field string) error {
		return r5AppSpec(t, "      - kind: stat_card\n        props:\n          label: Total\n          source:\n            entity: cards\n            agg: \""+agg+"\"\n            field: "+field+"\n")
	}
	for _, c := range [][2]string{{"SUM", "amount"}, {"avg", "amount"}, {" sum", "amount"}, {"sum", "label"}, {"sum", "created_at"}, {"count", "label"}, {"", "label"}} {
		if err := stat(c[0], c[1]); err == nil {
			t.Errorf("stat_card agg %q field %q was accepted", c[0], c[1])
		}
	}
	if err := stat("sum", "amount"); err != nil {
		t.Errorf("stat_card agg sum field amount: %v", err)
	}
}

func TestChartGroupByAcceptsOrdinaryColumn(t *testing.T) {
	if err := r5AppSpec(t, "      - kind: bar_chart\n        props:\n          source:\n            entity: cards\n            group_by: label\n"); err != nil {
		t.Fatalf("bar_chart on ordinary column failed: %v", err)
	}
}

func TestCursorFieldRefusesMaskedColumnAtDecode(t *testing.T) {
	wantDecodeErr(t, "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: cards\n    crud: true\n    cursor_field: number\n    fields:\n      - name: number\n        type: string\n        no_query: true\n", "cursor")
}

func TestCursorFieldsRefusesUnknownColumn(t *testing.T) {
	wantDecodeErr(t, "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: cards\n    crud: true\n    cursor_fields: [nope]\n    fields:\n      - name: label\n        type: string\n")
}

func TestScreenGuardsRejectHiddenColumns(t *testing.T) {
	base := "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: cards\n    crud: true\n    timestamps: true\n    fields:\n      - name: label\n        type: string\n      - name: secret\n        type: string\n        hidden: true\n"
	for name, screens := range map[string]string{
		"chart group_by":      "screens:\n  - name: dash\n    route: /\n    body:\n      - kind: bar_chart\n        props:\n          source:\n            entity: cards\n            group_by: secret\n",
		"stat_card sum field": "screens:\n  - name: dash\n    route: /\n    body:\n      - kind: stat_card\n        props:\n          label: Total\n          source:\n            entity: cards\n            agg: sum\n            field: secret\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := decodeAndValidateYAML(t, base+screens)
			assertErrContains(t, err, name, "hidden")
		})
	}
}

func TestCursorFieldRejectsHiddenColumn(t *testing.T) {
	wantDecodeErr(t, "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: cards\n    crud: true\n    cursor_field: secret\n    fields:\n      - name: secret\n        type: string\n        hidden: true\n")
}

func TestCursorFieldRejectsNullableColumn(t *testing.T) {
	spec := func(req string) string {
		return "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: cards\n    crud: true\n    cursor_fields: [published_at, id]\n    fields:\n      - name: published_at\n        type: timestamp" + req + "\n"
	}
	wantDecodeErr(t, spec(""), "can hold NULL")
	mustDecode(t, spec("\n        required: true"))
}

func TestCursorFieldRejectsJSONColumn(t *testing.T) {
	wantDecodeErr(t, "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: cards\n    crud: true\n    cursor_field: meta\n    fields:\n      - name: meta\n        type: json\n        required: true\n", `cursor field "meta" is json`)
}

func TestSearchFieldsRefuseUndeclaredColumn(t *testing.T) {
	wantDecodeErr(t, "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: plain\n    crud: true\n    timestamps: false\n    search_fields: [created_at]\n    fields:\n      - name: label\n        type: string\n", "created_at")
}
