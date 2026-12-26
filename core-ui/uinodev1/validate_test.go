package uinodev1

import (
	"encoding/json"
	"strconv"
	"testing"
)

func mustValidate(t *testing.T, raw string, lim Limits) *Tree {
	t.Helper()
	tree, err := Validate([]byte(raw), lim)
	if err != nil {
		t.Fatalf("Validate(%s): unexpected error: %v", raw, err)
	}
	return tree
}

func TestValidateAcceptsMinimal(t *testing.T) {
	tree := mustValidate(t, `{"component":"heading","props":{"level":1,"text":"Welcome"}}`, DefaultLimits())
	if tree.Root.Component != CompHeading {
		t.Fatalf("component = %q, want heading", tree.Root.Component)
	}
	hp, ok := tree.Root.Props.(HeadingProps)
	if !ok || hp.Level != 1 || hp.Text != "Welcome" {
		t.Fatalf("props = %T %+v, want HeadingProps{1, Welcome}", tree.Root.Props, tree.Root.Props)
	}
	if len(tree.Root.Children) != 0 || tree.Root.ActionRef != "" {
		t.Fatalf("children=%d action_ref=%q, want 0/empty", len(tree.Root.Children), tree.Root.ActionRef)
	}
}

func TestValidateAcceptsAllComponents(t *testing.T) {
	for _, c := range []struct {
		name, json string
		comp       Component
	}{
		{"stack", `{"component":"stack","props":{"direction":"vertical","gap":"md"},"children":[]}`, CompStack},
		{"cluster", `{"component":"cluster","props":{"gap":"sm"}}`, CompCluster},
		{"grid", `{"component":"grid","props":{"columns":3,"gap":"md"}}`, CompGrid},
		{"section", `{"component":"section","props":{"title":"S","subtitle":"sub"}}`, CompSection},
		{"card", `{"component":"card","props":{"title":"C","elevation":"low"}}`, CompCard},
		{"divider", `{"component":"divider"}`, CompDivider},
		{"heading", `{"component":"heading","props":{"level":2,"text":"Hi"}}`, CompHeading},
		{"paragraph", `{"component":"paragraph","props":{"text":"body"}}`, CompParagraph},
		{"text", `{"component":"text","props":{"text":"plain"}}`, CompText},
		{"strong", `{"component":"strong","props":{"text":"bold"}}`, CompStrong},
		{"em", `{"component":"em","props":{"text":"italic"}}`, CompEm},
		{"code", `{"component":"code","props":{"text":"x++"}}`, CompCode},
		{"small", `{"component":"small","props":{"text":"fine"}}`, CompSmall},
		{"badge", `{"component":"badge","props":{"text":"New","tone":"positive"}}`, CompBadge},
		{"detail-list", `{"component":"detail-list","props":{"items":[{"label":"L","value":"V"}]}}`, CompDetailList},
		{"key-value", `{"component":"key-value","props":{"items":[{"key":"K","value":"V"}]}}`, CompKeyValue},
		{"stat-card", `{"component":"stat-card","props":{"label":"L","value":"42","trend":"up"}}`, CompStatCard},
		{"data-table", `{"component":"data-table","props":{"columns":[{"key":"a","label":"A"}],"rows":[{"cells":[{"text":"1"}]}]}}`, CompDataTable},
		{"button", `{"component":"button","props":{"label":"Save","variant":"primary"},"action_ref":"save"}`, CompButton},
		{"link-action", `{"component":"link","props":{"text":"Act"},"action_ref":"act"}`, CompLink},
		{"image", `{"component":"image","props":{"src":"/img/logo.png","alt":"Logo"}}`, CompImage},
	} {
		t.Run(c.name, func(t *testing.T) {
			tree := mustValidate(t, c.json, DefaultLimits())
			if tree.Root.Component != c.comp || tree.Root.Props == nil {
				t.Fatalf("component=%q (want %q), props=%v", tree.Root.Component, c.comp, tree.Root.Props)
			}
		})
	}
}

func TestValidateAcceptsNestedTree(t *testing.T) {
	tree := mustValidate(t, `{"component":"section","props":{"title":"Dashboard"},"children":[{"component":"heading","props":{"level":2,"text":"Stats"}},{"component":"card","props":{"title":"Revenue"},"children":[{"component":"stat-card","props":{"label":"MRR","value":"$1k","trend":"up"}}]}]}`, DefaultLimits())
	if tree.Root.Component != CompSection || len(tree.Root.Children) != 2 {
		t.Fatalf("root=%q children=%d", tree.Root.Component, len(tree.Root.Children))
	}
	if card := tree.Root.Children[1]; len(card.Children) != 1 || card.Children[0].Component != CompStatCard {
		t.Fatalf("card children = %+v", card.Children)
	}
}

func TestValidateUsesDefaultsOnZeroLimits(t *testing.T) {
	mustValidate(t, `{"component":"divider"}`, Limits{})
}

func TestValidateRejectsHeadingLevelOutOfRange(t *testing.T) {
	for _, level := range []int{0, 7, -1, 100} {
		assertRejects(t, DefaultLimits(), nil, `{"component":"heading","props":{"level":`+strconv.Itoa(level)+`,"text":"x"}}`)
	}
	for _, level := range []int{1, 2, 3, 4, 5, 6} {
		mustValidate(t, `{"component":"heading","props":{"level":`+strconv.Itoa(level)+`,"text":"x"}}`, DefaultLimits())
	}
}

func TestValidateRejectsButtonWithoutActionRef(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil, `{"component":"button","props":{"label":"x"}}`)
}

func TestValidateRejectsLinkWithoutToOrActionRef(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil,
		`{"component":"link","props":{"text":"x"}}`,
		`{"component":"link","props":{"text":"x","to":"/a"},"action_ref":"b"}`,
	)
}

func TestValidateRejectsActionRefOnWrongComponent(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil, `{"component":"divider","action_ref":"x"}`)
}

func TestValidateRejectsChildrenOnTextComponent(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil, `{"component":"heading","props":{"level":1,"text":"x"},"children":[{"component":"divider"}]}`)
}

func TestValidateRejectsDupColumnKeys(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil, `{"component":"data-table","props":{"columns":[{"key":"a","label":"First"},{"key":"a","label":"Second"}],"rows":[{"cells":[{"text":"x"},{"text":"y"}]}]}}`)
	mustValidate(t, `{"component":"data-table","props":{"columns":[{"key":"a","label":"First"},{"key":"A","label":"Second"}],"rows":[{"cells":[{"text":"x"},{"text":"y"}]}]}}`, DefaultLimits())
}

func TestIsValidHostRelative(t *testing.T) {
	for _, c := range []struct {
		name, in string
		want     bool
	}{
		{"root path", "/", true}, {"simple path", "/dashboard", true}, {"nested path", "/users/42/edit", true},
		{"with query", "/search?q=hello&pg=2", true}, {"with fragment", "/docs/intro#section", true},
		{"with dot segments", "/a/../b", true}, {"trailing slash", "/dashboard/", true},
		{"single char after slash", "/x", true}, {"many segments", "/a/b/c/d/e/f/g/h", true},
		{"empty", "", false}, {"relative bare", "foo", false}, {"relative dot-slash", "./foo", false}, {"relative dot-dot", "../escape", false},
		{"scheme-relative bare", "//evil.com", false}, {"scheme-relative path", "//evil.com/x", false}, {"scheme-relative with https", "//evil.com/https://x", false},
		{"javascript scheme", "javascript:alert(1)", false}, {"javascript scheme mixed case", "JaVaScRiPt:alert(1)", false},
		{"data scheme html", "data:text/html,<script>", false}, {"vbscript scheme", "vbscript:msgbox", false},
		{"blob scheme", "blob:https://evil.com/uuid", false}, {"file scheme", "file:///etc/passwd", false},
		{"https absolute", "https://example.com", false}, {"http absolute", "http://example.com/x", false},
		{"https absolute with port", "https://example.com:8443/x", false}, {"localhost absolute", "http://localhost:3000", false},
		{"backslash host", "/\\evil.com", false}, {"backslash path", "/path\\to", false}, {"backslash before scheme", "/\\javascript:alert(1)", false},
		{"leading space", " /dashboard", false}, {"trailing space", "/dashboard ", false},
		{"embedded tab", "/da\tshboard", false}, {"embedded newline", "/da\nshboard", false}, {"embedded cr", "/da\rshboard", false},
		{"embedded nul", "/da\x00shboard", false}, {"embedded del", "/da\x7fshboard", false}, {"embedded vt", "/da\x0bshboard", false}, {"embedded ff", "/da\x0cshboard", false},
		{"javascript in query", "/path?next=javascript:alert(1)", false}, {"data in fragment", "/path#data:text/html,x", false}, {"blob in path", "/blob:uuid", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := IsValidHostRelative(c.in); got != c.want {
				t.Fatalf("IsValidHostRelative(%q) = %v; want %v", c.in, got, c.want)
			}
		})
	}
}

func buildBoundedArrayPayload(component string, length int) (string, any) {
	cols := []DataColumn{{Key: "id", Label: "ID"}}
	rows := []DataRow{{Cells: []DataCell{{Text: ""}}}}
	switch component {
	case "rows":
		r := make([]DataRow, length)
		for i := range r {
			r[i] = rows[0]
		}
		return "data-table", DataTableProps{Columns: cols, Rows: r}
	case "columns":
		many := make([]DataColumn, length)
		for i := range many {
			k := "c" + strconv.Itoa(i)
			many[i] = DataColumn{Key: k, Label: k}
		}
		return "data-table", DataTableProps{Columns: many, Rows: rows}
	case "cells":
		return "data-table", DataTableProps{Columns: cols, Rows: []DataRow{{Cells: make([]DataCell, length)}}}
	case "detail-list":
		items := make([]DetailItem, length)
		for i := range items {
			items[i] = DetailItem{Label: "a", Value: "b"}
		}
		return component, DetailListProps{Items: items}
	case "key-value":
		items := make([]KeyValueItem, length)
		for i := range items {
			items[i] = KeyValueItem{Key: "a", Value: "b"}
		}
		return component, KeyValueProps{Items: items}
	}
	return "data-table", DataTableProps{Columns: cols, Rows: rows}
}

func checkBoundedArray(t *testing.T, component string, length int) {
	t.Helper()
	kind, props := buildBoundedArrayPayload(component, length)
	data, err := json.Marshal(map[string]any{"component": kind, "props": props})
	if err != nil {
		t.Fatal(err)
	}
	tree, err := Validate(data, Limits{})
	if length == 128 && err != nil {
		t.Fatalf("boundary array rejected: %v", err)
	}
	if length == 129 && (err == nil || tree != nil) {
		t.Fatalf("oversized %s array accepted (length %d)", component, length)
	}
}

func TestPropArraysAreBounded(t *testing.T) {
	for _, component := range []string{"rows", "columns", "cells", "detail-list", "key-value"} {
		for _, length := range []int{128, 129} {
			t.Run(component+"/"+strconv.Itoa(length), func(t *testing.T) {
				checkBoundedArray(t, component, length)
			})
		}
	}
}

func TestPropArrayLimitUsesOverride(t *testing.T) {
	data := []byte(`{"component":"data-table","props":{"columns":[{"key":"id","label":"ID"}],"rows":[{"cells":[{"text":""}]},{"cells":[{"text":""}]}]}}`)
	for _, limit := range []int{1, 2} {
		_, err := Validate(data, Limits{MaxPropItems: limit})
		if (err == nil) != (limit == 2) {
			t.Errorf("two rows with MaxPropItems=%d: %v", limit, err)
		}
	}
}

func FuzzValidate(f *testing.F) {
	for _, s := range []string{
		`{"component":"heading","props":{"level":1,"text":"Hi"}}`,
		`{"component":"divider"}`,
		`{"component":"link","props":{"text":"Home","to":"/home"}}`,
		`{"component":"button","props":{"label":"Save"},"action_ref":"save"}`,
		`{"component":"stack","props":{"gap":"md"},"children":[{"component":"divider"}]}`,
		`{"component":"data-table","props":{"columns":[{"key":"a","label":"A"}],"rows":[{"cells":[{"text":"1"}]}]}}`,
		`{"component":"script","props":{}}`,
		`{"component":"heading","props":{"data-cui-rpc":"/evil"}}`,
		`{"component":"link","props":{"to":"javascript:alert(1)","text":"x"}}`,
		`{"component":"link","props":{"to":"//evil.com","text":"x"}}`,
		`{"component":"divider","onclick":"evil()"}`,
		`{"component":"divider","actions":{"kind":"create_entity"}}`,
		`{"component":"BUTTON","props":{"label":"x"}}`,
		`{"component":"heading","component":"script","props":{"level":1,"text":"x"}}`,
		`null`, ``, `[]`, `{"component":"divider"}{}`,
		`{"component":"heading","props":{"level":7,"text":"x"}}`,
		`{"component":"heading","props":{"level":0,"text":"x"}}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		tree, err := Validate(data, DefaultLimits())
		if err != nil {
			return
		}
		if tree == nil || tree.Root.Props == nil || tree.Root.Component == "" {
			t.Fatalf("accepted invalid tree %+v for %q", tree, data)
		}
		if _, ok := componentDecoders[tree.Root.Component]; !ok {
			t.Fatalf("accepted tree has unknown component %q: %q", tree.Root.Component, data)
		}
	})
}
