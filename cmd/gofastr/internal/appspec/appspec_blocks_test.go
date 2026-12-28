package appspec

import (
	"fmt"
	"strings"
	"testing"
)

func TestAppSpecLayoutBlocksRejectNonTokenGap(t *testing.T) {
	bp := AppSpec{Screens: []AppSpecScreen{{Name: "home", Route: "/", Body: []AppSpecBlock{{Kind: "stack", Props: map[string]any{"gap": "23px"}}}}}}
	wantValidateErr(t, bp, "not a design token")
}

func TestChartWithoutSourceRejected(t *testing.T) {
	wantLoadErr(t, "app:\n  name: Charts\n  module: example.com/charts\nentities:\n  - name: orders\n    fields:\n      - name: status\n        type: string\nscreens:\n  - name: dashboard\n    route: /\n    body:\n      - kind: line_chart\n        props:\n          title: Broken\n", "source")
}

func TestAppSpecControlBlocksNeedLabels(t *testing.T) {
	for _, b := range []AppSpecBlock{
		{Kind: "action_button"},
		{Kind: "text_field", Props: map[string]any{"label": "Email"}},
		{Kind: "checkbox", Props: map[string]any{"name": "x"}},
		{Kind: "select_field", Props: map[string]any{"label": "A", "name": "a"}},
		{Kind: "radio_group", Props: map[string]any{"name": "a", "options": []any{"x"}}},
		{Kind: "custom_form"},
		{Kind: "custom_form", Props: map[string]any{"action": "javascript:alert(1)"}},
		{Kind: "data_table", Props: map[string]any{"caption": "T"}},
		{Kind: "data_table", Props: map[string]any{"columns": []any{"A"}, "caption_hidden": true}},
		{Kind: "data_table", Props: map[string]any{"columns": []any{"A"}, "rows": []any{[]any{"1", "2"}}}},
		{Kind: "action_button", Props: map[string]any{"label": "x", "variant": "loud"}},
		{Kind: "action_button", Props: map[string]any{"label": "x", "type": "image"}},
		{Kind: "custom_form", Props: map[string]any{"action": "/s", "method": "put"}},
		{Kind: "select_field", Props: map[string]any{"label": "A", "name": "a", "options": []any{map[string]any{"label": "A", "value": 1}}}},
		{Kind: "select_field", Props: map[string]any{"label": "A", "name": "a", "options": []any{map[string]any{"label": "A", "selected": "yes"}}}},
		{Kind: "nav_links"},
		{Kind: "custom_form", Props: map[string]any{"action": "/a"}, Children: []AppSpecBlock{{Kind: "custom_form", Props: map[string]any{"action": "/b"}}}},
		{Type: "div", Children: []AppSpecBlock{{Kind: "custom_form", Props: map[string]any{"action": "/b"}}}},
		{Type: "div", Children: []AppSpecBlock{{Kind: "section", Children: []AppSpecBlock{{Kind: "card"}}}}},
		{Type: "link", Href: "javascript:alert(1)", Text: "x"},
		{Type: "link", Href: "//evil.example", Text: "x"},
	} {
		if validateAppSpecBlock("s", nil, b) == nil {
			t.Errorf("%s %v validated", b.Kind, b.Props)
		}
	}
	ok := AppSpecBlock{Kind: "custom_form", Props: map[string]any{"action": "/s"}, Children: []AppSpecBlock{
		{Kind: "text_field", Props: map[string]any{"label": "Email", "name": "email"}},
		{Kind: "select_field", Props: map[string]any{"label": "A", "name": "a", "options": []any{"x", map[string]any{"label": "Y", "value": "y"}}}},
	}}
	if err := validateAppSpecBlock("s", nil, ok); err != nil {
		t.Errorf("valid form rejected: %v", err)
	}
	if err := validateAppSpecBlock("s", nil, AppSpecBlock{Type: "div", Children: []AppSpecBlock{{Kind: "section", Children: []AppSpecBlock{{Type: "text", Text: "x"}}}}}); err != nil {
		t.Errorf("section under div rejected: %v", err)
	}
}

func TestLinkContentMatchesRenderer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block AppSpecBlock
		valid bool
	}{
		{"href label", AppSpecBlock{Type: "link", Href: "/docs"}, true},
		{"styled href label", AppSpecBlock{Type: "link", Href: "/docs", Class: "docs"}, true},
		{"kind", AppSpecBlock{Kind: "link", Href: "/docs"}, false},
		{"anchor", AppSpecBlock{Kind: "a", Href: "/docs"}, false},
		{"props", AppSpecBlock{Type: "link", Props: map[string]any{"href": "/docs"}}, false},
		{"actions", AppSpecBlock{Type: "link", Href: "/docs", Actions: []AppSpecAction{{Name: "docs"}}}, false},
		{"island", AppSpecBlock{Type: "link", Href: "/docs", Island: "docs"}, false},
		{"widget", AppSpecBlock{Type: "link", Href: "/docs", Widget: "docs"}, false},
		{"node text", AppSpecBlock{Kind: "link", Href: "/docs", Text: "Docs"}, true},
		{"node children", AppSpecBlock{Kind: "a", Href: "/docs", Children: []AppSpecBlock{{Kind: "span", Text: "Docs"}}}, true},
		{"aria label", AppSpecBlock{Kind: "link", Href: "/docs", Props: map[string]any{"aria-label": "Open docs"}}, true},
		{"aria labelledby", AppSpecBlock{Kind: "a", Href: "/docs", Props: map[string]any{"aria-labelledby": "docs-title"}}, true},
		{"blank label with labelledby", AppSpecBlock{Kind: "a", Href: "/docs", Props: map[string]any{"aria-label": " \t", "aria-labelledby": "docs-title"}}, true},
		{"blank aria label", AppSpecBlock{Kind: "link", Href: "/docs", Props: map[string]any{"aria-label": " \t\n"}}, false},
		{"blank aria labelledby", AppSpecBlock{Kind: "a", Href: "/docs", Props: map[string]any{"aria-labelledby": " \t\n"}}, false},
		{"nonstring aria label", AppSpecBlock{Kind: "a", Href: "/docs", Props: map[string]any{"aria-label": false}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateAppSpecBlock("home", nil, tc.block)
			if tc.valid && err != nil {
				t.Fatalf("valid link rejected: %v", err)
			}
			if !tc.valid {
				assertErrContains(t, err, tc.name, "text or children are required")
			}
		})
	}
}

func TestBlocksNeedRequiredProps(t *testing.T) {
	for _, block := range []AppSpecBlock{
		{Kind: "label", Text: "Email"}, {Kind: "fieldset"},
		{Kind: "img", Props: map[string]any{"alt": "chart"}}, {Kind: "link", Href: "/target"},
	} {
		if validateAppSpecBlock("home", nil, block) == nil {
			t.Errorf("%s without required prop accepted", block.Kind)
		}
	}
}

func TestDecodeReadsTypeSpelledCatalogKindAsKind(t *testing.T) {
	bp := mustDecode(t, "app:\n  name: Demo\n  module: example.com/demo\nscreens:\n  - name: home\n    route: /\n    body:\n      - type: card\n        children:\n          - type: text_field\n            props:\n              name: q\n              label: Query\n          - type: paragraph\n            text: hello\n      - type: section\n        text: plain\n      - type: heading\n        text: Title\n      - type: Stat_Card\n        props:\n          label: Posts\n      - type: card\n        kind: div\n")
	body := bp.Screens[0].Body
	got := [][2]string{
		{body[0].Type, body[0].Kind}, {body[0].Children[0].Type, body[0].Children[0].Kind},
		{body[0].Children[1].Type, body[0].Children[1].Kind}, {body[1].Type, body[1].Kind},
		{body[2].Type, body[2].Kind}, {body[3].Type, body[3].Kind}, {body[4].Type, body[4].Kind},
	}
	want := [][2]string{{"", "card"}, {"", "text_field"}, {"paragraph", ""}, {"section", ""}, {"heading", ""}, {"", "Stat_Card"}, {"card", "div"}}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("block %d decoded as %v, want %v", i, got[i], want[i])
		}
	}
}

const catalogBlockHead = "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: posts\n    crud: true\n    fields:\n      - name: title\n        type: string\nscreens:\n  - name: dash\n    route: /\n    body:\n"

func TestCatalogBlockNeedsRequiredProps(t *testing.T) {
	for _, tc := range []struct{ name, block, want string }{
		{"stat text not label", "      - kind: stat_card\n        text: Posts\n        props:\n          source:\n            entity: posts\n            agg: count\n", "label"},
		{"stat no value", "      - kind: stat_card\n        props:\n          label: Uptime\n", "value"},
		{"stat number value", "      - kind: stat_card\n        props:\n          label: Uptime\n          value: 42\n", "quote"},
		{"button no label", "      - kind: link_button\n        props:\n          href: /docs\n", "label"},
		{"button no href", "      - kind: link_button\n        props:\n          label: Docs\n", "href"},
		{"button bad href", "      - kind: link_button\n        props:\n          label: Docs\n          href: \"javascript:alert(1)\"\n", "href"},
		{"hero cta no href", "      - kind: hero\n        props:\n          title: Hi\n          cta_text: Start\n", "cta_href"},
		{"hero second no href", "      - kind: hero\n        props:\n          title: Hi\n          secondary_text: Learn\n", "secondary_href"},
		{"hero number cta", "      - kind: hero\n        props:\n          title: Hi\n          cta_text: 42\n          cta_href: /start\n", "quote"},
		{"hero bool second", "      - kind: hero\n        props:\n          title: Hi\n          secondary_text: true\n          secondary_href: /learn\n", "quote"},
		{"hero number title", "      - kind: hero\n        props:\n          title: 2026\n", "quote"},
		{"hero number image", "      - kind: hero\n        props:\n          title: Hi\n          image: 404\n", "quote"},
		{"hero bool media", "      - kind: hero\n        props:\n          title: Hi\n          media: true\n", "quote"},
		{"page_header number title", "      - kind: page_header\n        props:\n          title: 2026\n", "quote"},
		{"page_header no title", "      - kind: page_header\n        props:\n          subtitle: Every plan\n", "title is required"},
		{"page_header blank title", "      - kind: page_header\n        props:\n          title: \"  \"\n", "title is required"},
		{"page_header number eyebrow", "      - kind: page_header\n        props:\n          title: Plans\n          eyebrow: 3\n", "quote"},
		{"markdown no text", "      - kind: markdown\n", "text"},
		{"callout empty", "      - kind: callout\n", "callout block needs"},
		{"callout blank", "      - kind: callout\n        text: \"  \"\n        props:\n          title: \" \"\n", "callout block needs"},
		{"callout number title", "      - kind: callout\n        props:\n          title: 404\n", "quote"},
		{"pricing cta no href", "      - kind: pricing\n        props:\n          plans:\n            - name: Pro\n              price: \"$9\"\n              cta_text: Buy\n", "cta_href is required"},
		{"pricing bad href", "      - kind: pricing\n        props:\n          plans:\n            - name: Pro\n              price: \"$9\"\n              cta_href: \"javascript:alert(1)\"\n", "not a safe link"},
		{"pricing number price", "      - kind: pricing\n        props:\n          plans:\n            - name: Pro\n              price: 9\n", "quote"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertErrContains(t, r5YAMLAppSpec(t, catalogBlockHead+tc.block), tc.name, tc.want)
		})
	}
	for _, ok := range []string{
		"      - kind: stat_card\n        props:\n          label: Posts\n          source:\n            entity: posts\n            agg: count\n",
		"      - kind: stat_card\n        props:\n          label: Uptime\n          value: \"99.9%\"\n",
		"      - kind: link_button\n        props:\n          label: Docs\n          href: /docs\n",
		"      - kind: hero\n        props:\n          title: Hi\n          cta_text: Start\n          cta_href: /start\n",
		"      - kind: markdown\n        text: \"# Hi\"\n",
		"      - kind: callout\n        props:\n          title: Heads up\n",
		"      - kind: callout\n        text: Backups run nightly.\n",
		"      - kind: pricing\n        props:\n          plans:\n            - name: Free\n              price: \"$0\"\n            - name: Pro\n              price: \"$9\"\n              cta_text: Buy\n              cta_href: /buy\n",
	} {
		if err := r5YAMLAppSpec(t, catalogBlockHead+ok); err != nil {
			t.Errorf("refused complete block: %v\n%s", err, ok)
		}
	}
}

func checkCatalogKindNumericProps(t *testing.T, kind, base string, keys []string) {
	t.Helper()
	head := catalogBlockHead + "      - kind: %s\n        props:\n%s"
	if err := r5YAMLAppSpec(t, fmt.Sprintf(head, kind, base)); err != nil {
		t.Fatalf("%s base block refused: %v", kind, err)
	}
	for _, key := range keys {
		props := "          " + key + ": 2026\n"
		for _, line := range strings.SplitAfter(base, "\n") {
			if line != "" && !strings.HasPrefix(line, "          "+key+":") {
				props += line
			}
		}
		assertErrContains(t, r5YAMLAppSpec(t, fmt.Sprintf(head, kind, props)), kind+"."+key, "quote 2026")
	}
}

func checkPricingNumericProps(t *testing.T) {
	t.Helper()
	const pricingHead = "app:\n  name: Demo\n  module: example.com/demo\nscreens:\n  - name: dash\n    route: /\n    body:\n      - kind: pricing\n        props:\n          plans:\n            - name: Pro\n              price: \"$9\"\n              cta_text: Buy\n              cta_href: /buy\n              features:\n                - Unlimited posts\n%s"
	if err := r5YAMLAppSpec(t, fmt.Sprintf(pricingHead, "")); err != nil {
		t.Fatalf("pricing base block refused: %v", err)
	}
	for key, was := range map[string]string{"name": "name: Pro", "price": `price: "$9"`, "cta_text": "cta_text: Buy", "cta_href": "cta_href: /buy", "period": "", "description": ""} {
		spec := fmt.Sprintf(pricingHead, "              "+key+": 2026\n")
		if was != "" {
			spec = fmt.Sprintf(strings.Replace(pricingHead, was, key+": 2026", 1), "")
		}
		assertErrContains(t, r5YAMLAppSpec(t, spec), "pricing."+key, "quote 2026")
	}
	for name, extra := range map[string]string{"number feature": "                - 2026\n", "bool feature": "                - true\n"} {
		assertErrContains(t, r5YAMLAppSpec(t, fmt.Sprintf(pricingHead, extra)), name, "features")
	}
	scalarFeatures := strings.Replace(pricingHead, "              features:\n                - Unlimited posts\n", "              features: Unlimited posts\n", 1)
	assertErrContains(t, r5YAMLAppSpec(t, fmt.Sprintf(scalarFeatures, "")), "scalar features", "features")
}

func TestCatalogTextPropRefusesNumber(t *testing.T) {
	source := "          source:\n            entity: posts\n            group_by: title\n"
	for _, tc := range []struct {
		kind, base string
		keys       []string
	}{
		{"section", "          heading: About\n", []string{"heading", "eyebrow", "description", "label", "class", "id"}},
		{"card", "          heading: Hi\n", []string{"heading", "text"}},
		{"bar_chart", source, []string{"title"}},
		{"pie_chart", source, []string{"title"}},
		{"line_chart", source, []string{"title"}},
		{"link_button", "          label: Docs\n          href: /docs\n", []string{"label", "href", "variant"}},
		{"stat_card", "          label: Uptime\n          value: \"1\"\n", []string{"label", "value"}},
		{"page_header", "          title: Hi\n", []string{"title", "eyebrow", "subtitle"}},
		{"hero", "          title: Hi\n", []string{"eyebrow", "title", "subtitle", "cta_text", "cta_href", "secondary_text", "secondary_href", "image", "media"}},
		{"callout", "          title: Hi\n", []string{"title"}},
	} {
		checkCatalogKindNumericProps(t, tc.kind, tc.base, tc.keys)
	}
	checkPricingNumericProps(t)
	sourced := "      - kind: stat_card\n        props:\n          label: Users\n          value: 0\n          source:\n            entity: posts\n            agg: count\n"
	if err := r5YAMLAppSpec(t, catalogBlockHead+sourced); err != nil {
		t.Errorf("sourced stat_card with value: 0 refused: %v", err)
	}
}

func entityFormSpec(form, extra, spec string) string {
	return "app:\n  name: Demo\n  module: ex.com/demo\nentities:\n  - name: properties\n    crud: true\n    fields:\n      - name: title\n        type: string\n  - name: tours\n    crud: true\n    fields:\n      - name: property_id\n        type: relation\n        to: properties\n        required: true\n      - name: visitor_name\n        type: string\n        required: true\n      - name: duration_minutes\n        type: int\n        required: true\n        default: 30\n" + extra + "\nscreens:\n  - name: schedule_tour\n    route: /schedule-tour\n    body:\n" + form + spec
}

func TestCreateFormMustCoverRequired(t *testing.T) {
	for name, form := range map[string]string{
		"create":           "      - kind: entity_form\n        entity: tours\n        mode: create\n        fields: [visitor_name, duration_minutes]\n",
		"mode omitted":     "      - kind: entity_form\n        entity: tours\n        fields: [visitor_name]\n",
		"nested in a card": "      - type: card\n        children:\n          - kind: entity_form\n            entity: tours\n            fields: [visitor_name]\n",
	} {
		t.Run(name, func(t *testing.T) { wantLoadErr(t, entityFormSpec(form, "", ""), `"property_id"`) })
	}
}

func TestCreateFormMayOmitServerSet(t *testing.T) {
	for name, c := range map[string]struct{ form, extra, spec, route string }{
		"all required listed": {form: "      - kind: entity_form\n        entity: tours\n        fields: [property_id, visitor_name]\n"},
		"no fields list":      {form: "      - kind: entity_form\n        entity: tours\n"},
		"edit form":           {form: "      - kind: entity_form\n        entity: tours\n        mode: edit\n        fields: [visitor_name]\n", route: "/tours/{id}/edit"},
		"before_create hook":  {form: "      - kind: entity_form\n        entity: tours\n        fields: [visitor_name]\n", spec: "hooks:\n  - id: pick_property\n    entity: tours\n    when: before_create\n    handler: PickProperty\n"},
	} {
		t.Run(name, func(t *testing.T) {
			src := entityFormSpec(c.form, c.extra, c.spec)
			if c.route != "" {
				src = strings.Replace(src, "route: /schedule-tour", "route: "+c.route, 1)
			}
			mustLoad(t, src)
		})
	}
	mustLoad(t, "app:\n  name: Demo\n  module: ex.com/demo\n  auth:\n    enabled: true\nentities:\n  - name: notes\n    crud: true\n    owner_field: author_id\n    fields:\n      - name: author_id\n        type: string\n        required: true\n      - name: body\n        type: string\n        required: true\n      - name: status\n        type: enum\n        values: [draft, published]\n        required: true\n    states:\n      field: status\n      initial: [draft]\n      transitions:\n        - key: publish\n          from: [draft]\n          to: published\nscreens:\n  - name: new_note\n    route: /new-note\n    body:\n      - kind: entity_form\n        entity: notes\n        fields: [body]\n")
}

func TestFormFieldsEntryMustDraw(t *testing.T) {
	hidden := "      - name: id\n        type: string\n      - name: notes\n        type: string\n        hidden: true\n      - name: code\n        type: string\n        read_only: true\n      - name: ref\n        type: uuid\n        auto_generate: uuid"
	for name, c := range map[string]struct{ form, entry string }{
		"typo":                    {"      - kind: entity_form\n        entity: tours\n        fields: [property_id, visitor_name, visitor_emial]\n", "visitor_emial"},
		"typo on edit":            {"      - kind: entity_form\n        entity: tours\n        mode: edit\n        fields: [visitor_nmae]\n", "visitor_nmae"},
		"hidden":                  {"      - kind: entity_form\n        entity: tours\n        fields: [property_id, visitor_name, notes]\n", "notes"},
		"read_only on create":     {"      - kind: entity_form\n        entity: tours\n        fields: [property_id, visitor_name, code]\n", "code"},
		"auto_generate on create": {"      - kind: entity_form\n        entity: tours\n        fields: [property_id, visitor_name, ref]\n", "ref"},
		"system column on create": {"      - kind: entity_form\n        entity: tours\n        fields: [property_id, visitor_name, id]\n", "id"},
		"listed twice":            {"      - kind: entity_form\n        entity: tours\n        fields: [property_id, visitor_name, visitor_name]\n", "visitor_name"},
	} {
		t.Run(name, func(t *testing.T) {
			src := entityFormSpec(c.form, hidden, "")
			if strings.Contains(c.form, "mode: edit") {
				src = strings.Replace(src, "route: /schedule-tour", "route: /tours/{id}/edit", 1)
			}
			wantLoadErr(t, src, `entity_form field "`+c.entry+`"`)
		})
	}
}

func TestNodeBlockRefusesEntityAndAuth(t *testing.T) {
	for name, form := range map[string]string{
		"entity_form in div":            "      - type: div\n        children:\n          - kind: entity_form\n            entity: tours\n",
		"entity_list in header":         "      - type: header\n        children:\n          - kind: entity_list\n            entity: tours\n            fields: [visitor_name]\n",
		"entity_detail in type section": "      - type: section\n        children:\n          - kind: entity_detail\n            entity: tours\n",
		"login_form deep in article":    "      - type: article\n        children:\n          - type: div\n            children:\n              - kind: login_form\n",
		"signup_form spelled type":      "      - type: div\n        children:\n          - type: signup_form\n",
	} {
		t.Run(name, func(t *testing.T) {
			src := entityFormSpec(form, "", "")
			if strings.Contains(form, "entity_detail") {
				src = strings.Replace(src, "route: /schedule-tour", "route: /tours/{id}", 1)
			}
			wantLoadErr(t, src, "node blocks draw only node kinds")
		})
	}
}
