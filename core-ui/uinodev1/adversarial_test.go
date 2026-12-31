package uinodev1

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
)

func assertRejects(t *testing.T, lim Limits, wantAny []string, cases ...string) {
	t.Helper()
	for _, j := range cases {
		_, err := Validate([]byte(j), lim)
		if err == nil {
			t.Fatalf("must reject: %s", j)
		}
		if len(wantAny) == 0 {
			continue
		}
		msg := err.Error()
		matched := false
		for _, w := range wantAny {
			if strings.Contains(msg, w) {
				matched = true
				break
			}
		}
		if !matched {
			t.Fatalf("error %v does not match %v (%s)", err, wantAny, j)
		}
	}
}

func TestValidateRejectsForgedDataFuiProps(t *testing.T) {
	for _, c := range []struct{ name, json string }{
		{"heading data-cui-rpc", `{"component":"heading","props":{"level":1,"text":"x","data-cui-rpc":"/auth/logout"}}`},
		{"heading data-cui-island", `{"component":"heading","props":{"level":1,"text":"x","data-cui-island":"42"}}`},
		{"button data-cui-rpc", `{"component":"button","props":{"label":"x","data-cui-rpc":"/evil"},"action_ref":"a"}`},
		{"link data-cui-args", `{"component":"link","props":{"text":"x","to":"/a","data-cui-args":"evil"}}`},
		{"card data-cui-confirm", `{"component":"card","props":{"title":"x","data-cui-confirm":"evil"}}`},
		{"divider data-cui-anything", `{"component":"divider","data-cui-anything":"evil"}`},
		{"data-foo arbitrary", `{"component":"heading","props":{"level":1,"text":"x","data-foo":"evil"}}`},
		{"id attempt", `{"component":"divider","id":"evil"}`},
		{"class attempt", `{"component":"divider","class":"evil"}`},
		{"style attempt", `{"component":"divider","style":"evil"}`},
		{"aria-hidden attempt", `{"component":"divider","aria-hidden":"true"}`},
	} {
		t.Run(c.name, func(t *testing.T) { assertRejects(t, DefaultLimits(), []string{"decode", "unknown"}, c.json) })
	}
}

func TestValidateRejectsOnHandlerProps(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil,
		`{"component":"button","props":{"label":"x","onclick":"evil()"},"action_ref":"a"}`,
		`{"component":"heading","props":{"level":1,"text":"x","onmouseover":"evil()"}}`,
		`{"component":"divider","onload":"evil()"}`,
		`{"component":"link","props":{"text":"x","to":"/a","onfocus":"evil()"}}`,
	)
}

func TestValidateRejectsJavascriptURL(t *testing.T) {
	assertRejects(t, DefaultLimits(), []string{"url"},
		`{"component":"link","props":{"text":"x","to":"javascript:alert(1)"}}`,
		`{"component":"link","props":{"text":"x","to":"JaVaScRiPt:alert(1)"}}`,
		`{"component":"link","props":{"text":"x","to":"javascript:/*"}}`,
	)
}

func TestValidateRejectsDataSchemeURL(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil,
		`{"component":"link","props":{"text":"x","to":"data:text/html,<script>alert(1)</script>"}}`,
		`{"component":"link","props":{"text":"x","to":"data:image/png;base64,abc"}}`,
	)
}

func TestValidateRejectsSchemeRelativeURL(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil,
		`{"component":"link","props":{"text":"x","to":"//evil.com/x"}}`,
		`{"component":"link","props":{"text":"x","to":"//evil.com"}}`,
	)
}

func TestValidateRejectsBackslashURL(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil,
		`{"component":"link","props":{"text":"x","to":"/\\evil.com"}}`,
		`{"component":"link","props":{"text":"x","to":"/path\\to"}}`,
		`{"component":"link","props":{"text":"x","to":"/\\javascript:alert(1)"}}`,
	)
}

func TestValidateRejectsOffOriginURL(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil,
		`{"component":"link","props":{"text":"x","to":"https://example.com"}}`,
		`{"component":"link","props":{"text":"x","to":"http://evil.com/x"}}`,
		`{"component":"link","props":{"text":"x","to":"https://localhost:3000"}}`,
	)
}

func nestedJSON(depth int) string {
	s := `{"component":"card","props":{"title":"leaf"}}`
	for i := 1; i < max(depth, 1); i++ {
		s = `{"component":"card","props":{"title":"x"},"children":[` + s + `]}`
	}
	return s
}

func TestValidateRejectsDepthBomb(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil, nestedJSON(33))
	mustValidate(t, nestedJSON(32), DefaultLimits())
}

func repeatJSON(item string, n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat(item+",", n-1) + item
}

func balancedJSON(leavesPerChild int) string {
	child := `{"component":"stack","props":{},"children":[` + repeatJSON(`{"component":"divider"}`, leavesPerChild) + `]}`
	return `{"component":"stack","props":{},"children":[` + repeatJSON(child, 4) + `]}`
}

func flatChildrenJSON(totalNodes int) string {
	return `{"component":"stack","props":{},"children":[` + repeatJSON(`{"component":"divider"}`, totalNodes-1) + `]}`
}

func TestValidateRejectsNodeCountBomb(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil, balancedJSON(124))
	mustValidate(t, balancedJSON(123), DefaultLimits())
}

func TestValidateRejectsFatProp(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil, `{"component":"heading","props":{"level":1,"text":"`+strings.Repeat("x", 4097)+`"}}`)
	mustValidate(t, `{"component":"heading","props":{"level":1,"text":"`+strings.Repeat("x", 4096)+`"}}`, DefaultLimits())
}

func TestValidateRejectsFatEnumProp(t *testing.T) {
	assertRejects(t, Limits{MaxPropString: 2}, []string{"too long"},
		`{"component":"stack","props":{"direction":"vertical"}}`,
		`{"component":"stack","props":{"align":"center"}}`,
		`{"component":"cluster","props":{"align":"start"}}`,
		`{"component":"card","props":{"title":"x","elevation":"high"}}`,
		`{"component":"badge","props":{"text":"x","tone":"positive"}}`,
		`{"component":"stat-card","props":{"label":"x","value":"1","trend":"flat"}}`,
		`{"component":"button","props":{"label":"x","variant":"primary"},"action_ref":"a"}`,
	)
}

func TestValidatePropErrorPrecedence(t *testing.T) {
	for _, tc := range []struct{ name, json, want string }{
		{"badge tone before text cap", `{"component":"badge","props":{"text":"long","tone":"bad"}}`, `uinodev1: enum: badge.tone="bad" is not a permitted value`},
		{"button variant before label cap", `{"component":"button","props":{"label":"long","variant":"bad"},"action_ref":"a"}`, `uinodev1: enum: button.variant="bad" is not a permitted value`},
		{"link URL before text cap", `{"component":"link","props":{"text":"long","to":"https://example.com"}}`, `uinodev1: url: link.to="https://example.com" is not a host-relative same-origin path`},
		{"image source cap before alt cap", `{"component":"image","props":{"src":"/source.png","alt":"long"}}`, `uinodev1: cap: image too long: got 11 bytes, max 2`},
		{"image required alt before source cap", `{"component":"image","props":{"src":"/source.png"}}`, `uinodev1: required: image.alt is required`},
		{"image source URL before required alt", `{"component":"image","props":{"src":"https://example.com"}}`, `uinodev1: url: image.src="https://example.com" is not a host-relative same-origin path`},
		{"link required text before URL", `{"component":"link","props":{"to":"https://example.com"}}`, `uinodev1: required: link.text is required`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Validate([]byte(tc.json), Limits{MaxPropString: 2})
			if err == nil || err.Error() != tc.want {
				t.Errorf("Validate error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestValidateNamesTheRejectedProp(t *testing.T) {
	tight := Limits{MaxPropString: 2}
	for _, tc := range []struct {
		json, want string
		lim        Limits
	}{
		{`{"component":"stack","props":{"direction":"diagonal"}}`, `uinodev1: enum: stack.direction="diagonal" is not a permitted value`, Limits{}},
		{`{"component":"stack","props":{"align":"middle"}}`, `uinodev1: enum: stack.align="middle" is not a permitted value`, Limits{}},
		{`{"component":"cluster","props":{"align":"middle"}}`, `uinodev1: enum: cluster.align="middle" is not a permitted value`, Limits{}},
		{`{"component":"grid","props":{"columns":13}}`, `uinodev1: range: grid.columns=13 out of range [0,12]`, Limits{}},
		{`{"component":"grid","props":{"columns":-1}}`, `uinodev1: range: grid.columns=-1 out of range [0,12]`, Limits{}},
		{`{"component":"heading","props":{"level":7,"text":"x"}}`, `uinodev1: range: heading.level=7 out of range [1,6]`, Limits{}},
		{`{"component":"heading","props":{"level":1}}`, `uinodev1: required: heading.text is required`, Limits{}},
		{`{"component":"paragraph"}`, `uinodev1: required: paragraph.text is required`, Limits{}},
		{`{"component":"text","props":{}}`, `uinodev1: required: text.text is required`, Limits{}},
		{`{"component":"strong","props":{"text":""}}`, `uinodev1: required: strong.text is required`, Limits{}},
		{`{"component":"em"}`, `uinodev1: required: em.text is required`, Limits{}},
		{`{"component":"code"}`, `uinodev1: required: code.text is required`, Limits{}},
		{`{"component":"small"}`, `uinodev1: required: small.text is required`, Limits{}},
		{`{"component":"badge","props":{"tone":"positive"}}`, `uinodev1: required: badge.text is required`, Limits{}},
		{`{"component":"button","action_ref":"a"}`, `uinodev1: required: button.label is required`, Limits{}},
		{`{"component":"detail-list","props":{"items":[]}}`, `uinodev1: required: detail-list.items is required`, Limits{}},
		{`{"component":"detail-list","props":{"items":[{"label":"L","value":"V"},{"label":"L"}]}}`, `uinodev1: required: detail-list.items[1] missing required field`, Limits{}},
		{`{"component":"key-value","props":{"items":[{"key":"long","value":"V"}]}}`, `uinodev1: cap: key-value too long: got 4 bytes, max 2`, tight},
		{`{"component":"stat-card","props":{"label":"L"}}`, `uinodev1: required: stat-card.label/value is required`, Limits{}},
		{`{"component":"stat-card","props":{"label":"L","value":"1","trend":"sideways"}}`, `uinodev1: enum: stat-card.trend="sideways" is not a permitted value`, Limits{}},
		{`{"component":"data-table","props":{"columns":[]}}`, `uinodev1: required: data-table.columns is required`, Limits{}},
		{`{"component":"data-table","props":{"columns":[{"key":"a"}]}}`, `uinodev1: required: data-table.columns[0] missing required field`, Limits{}},
		{`{"component":"data-table","props":{"columns":[{"key":"long","label":"A"}]}}`, `uinodev1: cap: data-table.column too long: got 4 bytes, max 2`, tight},
		{`{"component":"data-table","props":{"columns":[{"key":"a","label":"A"}],"rows":[{"cells":[{"text":"1"}]},{"cells":[]}]}}`,
			`uinodev1: required: data-table.rows.cells[1] missing required field`, Limits{}},
		{`{"component":"button","props":{"label":"x"},"action_ref":""}`, `uinodev1: action_ref: button requires an action_ref`, Limits{}},
		{`{"component":"divider"} {"component":"divider"}`, `uinodev1: input: unexpected trailing JSON after root object`, Limits{}},
	} {
		if _, err := Validate([]byte(tc.json), tc.lim); err == nil || err.Error() != tc.want {
			t.Errorf("%s\n got %v\nwant %s", tc.json, err, tc.want)
		}
	}
	if tree, err := Validate([]byte(`{"component":"divider"}`+" \t\r\n"), Limits{}); err != nil || tree.Root.Component != CompDivider {
		t.Errorf("trailing whitespace should be accepted: %v", err)
	}
}

func TestValidateRejectsTotalTextBomb(t *testing.T) {
	item := `{"component":"heading","props":{"level":1,"text":"` + strings.Repeat("x", 4096) + `"}}`
	assertRejects(t, DefaultLimits(), nil, `{"component":"stack","props":{},"children":[`+repeatJSON(item, 65)+`]}`)
}

func TestValidateRejectsChildrenBomb(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil, flatChildrenJSON(130))
	mustValidate(t, flatChildrenJSON(129), DefaultLimits())
}

func TestValidateRejectsComponentSpoofing(t *testing.T) {
	assertRejects(t, DefaultLimits(), []string{"component", "unknown"},
		`{"component":"Button","props":{"label":"x"}}`,
		`{"component":"BUTTON","props":{"label":"x"}}`,
		`{"component":"button ","props":{"label":"x"}}`,
		`{"component":" button","props":{"label":"x"}}`,
		`{"component":"script","props":{}}`,
		`{"component":"img","props":{}}`,
		`{"component":"iframe","props":{}}`,
		`{"component":"a","props":{}}`,
		`{"component":"div","props":{}}`,
		`{"component":"","props":{}}`,
		`{"component":"heading2","props":{}}`,
	)
}

func TestValidateRejectsEmptyTree(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil, ``, `   `, `\n\t`, `null`, `[]`, `42`, `"hello"`, `true`)
}

func TestValidateRejectsNullNodes(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil,
		`{"component":"stack","props":{},"children":[null]}`,
		`{"component":"stack","props":{},"children":[{"component":"divider"},null]}`,
	)
}

func TestValidateRejectsDuplicateKeys(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil,
		`{"component":"heading","component":"script","props":{"level":1,"text":"x"}}`,
		`{"component":"heading","props":{"level":1,"level":2,"text":"x"}}`,
		`{"component":"stack","props":{},"children":[{"component":"divider"},{"component":"divider"}],"children":[]}`,
	)
}

func TestValidateRejectsSmuggledActions(t *testing.T) {
	assertRejects(t, DefaultLimits(), []string{"decode", "unknown"},
		`{"component":"divider","actions":{"kind":"create_entity","params":{}}}`,
		`{"component":"button","props":{"label":"x"},"actions":{"kind":"emit_event"},"action_ref":"a"}`,
		`{"component":"heading","props":{"level":1,"text":"x"},"actions":{}}`,
	)
}

func TestValidateRejectsSmuggledBindings(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil,
		`{"component":"divider","bindings":{"x":"signal"}}`,
		`{"component":"button","props":{"label":"x"},"bindings":{"x":"y"},"action_ref":"a"}`,
	)
}

func TestValidateRejectsTrailingJSON(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil,
		`{"component":"divider"}{}`,
		`{"component":"divider"} 42`,
		`{"component":"divider"} garbage`,
	)
}

func TestValidateRejectsInputBytesCap(t *testing.T) {
	const tree = `{"component":"divider"}`
	lim := Limits{MaxInputBytes: len(tree) + 1}
	mustValidate(t, " "+tree, lim)
	assertRejects(t, lim, []string{"input bytes"}, "  "+tree)
}

func TestValidateRejectsImageBadScheme(t *testing.T) {
	assertRejects(t, DefaultLimits(), []string{"url"},
		`{"component":"image","props":{"src":"javascript:alert(1)","alt":"x"}}`,
		`{"component":"image","props":{"src":"data:image/png;base64,abc","alt":"x"}}`,
		`{"component":"image","props":{"src":"//evil.com/x.png","alt":"x"}}`,
		`{"component":"image","props":{"src":"/\\evil.com/x.png","alt":"x"}}`,
		`{"component":"image","props":{"src":"https://example.com/x.png","alt":"x"}}`,
		`{"component":"image","props":{"src":"vbscript:msgbox","alt":"x"}}`,
		`{"component":"image","props":{"src":"blob:abc","alt":"x"}}`,
		`{"component":"image","props":{"src":"file:///etc/passwd","alt":"x"}}`,
	)
}

func TestValidateRejectsImageMissingFields(t *testing.T) {
	assertRejects(t, DefaultLimits(), nil,
		`{"component":"image","props":{"alt":"x"}}`,
		`{"component":"image","props":{"src":"/x.png"}}`,
		`{"component":"image","props":{"src":"/x.png","alt":""}}`,
	)
}

func TestValidateAcceptsImageHostRelative(t *testing.T) {
	tree := mustValidate(t, `{"component":"image","props":{"src":"/assets/logo.png","alt":"Acme logo"}}`, DefaultLimits())
	if ip := tree.Root.Props.(ImageProps); tree.Root.Component != CompImage || ip.Src != "/assets/logo.png" || ip.Alt != "Acme logo" {
		t.Fatalf("got %q %+v", tree.Root.Component, ip)
	}
}

func TestValidateRejectsCaseFoldedKeysRed(t *testing.T) {
	for _, tc := range []struct{ name, doc string }{
		{"root component folds onto the component field", `{"Component":"paragraph","component":"text","props":{"text":"folded root"}}`},
		{"child node component folds one level down", `{"component":"stack","props":{},"children":[{"Component":"paragraph","component":"text","props":{"text":"folded child"}}]}`},
		{"image src folds inside props, hiding a scheme-relative URL", `{"component":"image","props":{"src":"//evil.example/x","Src":"/ok.jpg","alt":"folded props"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree, err := Validate([]byte(tc.doc), DefaultLimits())
			if err != nil {
				return
			}
			detail := ""
			if ip, ok := tree.Root.Props.(ImageProps); ok {
				detail = fmt.Sprintf(", decoded src=%q", ip.Src)
			}
			t.Errorf("SECURITY: [uinodev1-casefold] Validate accepted case-folded keys (%s): component=%q%s", tc.name, tree.Root.Component, detail)
		})
	}
	for _, doc := range []string{
		`{"component":"paragraph","props":{"text":"clean tree"}}`,
		`{"component":"image","props":{"src":"/ok.jpg","alt":"clean alt text"}}`,
	} {
		mustValidate(t, doc, DefaultLimits())
	}
}

func TestEachCapRefusesByName(t *testing.T) {
	for _, c := range []struct {
		name, json, want string
		lim              Limits
	}{
		{"input bytes", `{"component":"text","props":{"text":"` + strings.Repeat("x", 2000) + `"}}`, "input bytes", Limits{MaxInputBytes: 1024}},
		{"null child", `{"component":"stack","props":{},"children":[null]}`, "null node", DefaultLimits()},
		{"trailing object", `{"component":"divider"}{}`, "trailing", DefaultLimits()},
		{"trailing scalar", `{"component":"divider"} 42`, "trailing", DefaultLimits()},
		{"fat cell", `{"component":"data-table","props":{"columns":[{"key":"k","label":"K"}],"rows":[{"cells":[{"text":"` + strings.Repeat("x", 64) + `"}]}]}}`, "too long", Limits{MaxPropString: 32}},
		{"long action_ref", `{"component":"button","props":{"label":"x"},"action_ref":"` + strings.Repeat("a", 200) + `"}`, "action_ref length", DefaultLimits()},
		{"action_ref with a space", `{"component":"button","props":{"label":"x"},"action_ref":"a b"}`, "whitespace", DefaultLimits()},
		{"badge tone", `{"component":"badge","props":{"text":"x","tone":"evil"}}`, "enum", DefaultLimits()},
		{"stack align", `{"component":"stack","props":{"align":"evil"}}`, "enum", DefaultLimits()},
		{"card elevation", `{"component":"card","props":{"elevation":"evil"}}`, "enum", DefaultLimits()},
		{"button variant", `{"component":"button","props":{"label":"x","variant":"evil"},"action_ref":"a"}`, "enum", DefaultLimits()},
	} {
		assertRejects(t, c.lim, []string{c.want}, c.json)
	}
}

func TestErrorsEchoABoundedInput(t *testing.T) {
	_, err := Validate([]byte(`{"component":"`+strings.Repeat("z", 5000)+`"}`), DefaultLimits())
	if err == nil || len(err.Error()) > 300 || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("err = %.400v", err)
	}
}

func nestedArrays(n int) []byte {
	return []byte(`{"x":` + strings.Repeat("[", n-1) + strings.Repeat("]", n-1) + `}`)
}

func TestDupWalkDepthBound(t *testing.T) {
	const jsonMaxDepth = 10000
	if err := rejectDuplicateKeys(nestedArrays(jsonMaxDepth)); err != nil {
		t.Fatalf("depth %d: %v, want the walk to pass it", jsonMaxDepth, err)
	}
	for name, doc := range map[string][]byte{
		"arrays":    nestedArrays(jsonMaxDepth + 1),
		"objects":   []byte(strings.Repeat(`{"x":`, jsonMaxDepth+1) + "1" + strings.Repeat("}", jsonMaxDepth+1)),
		"input cap": nestedArrays(DefaultLimits().MaxInputBytes/2 - 8),
	} {
		if err := rejectDuplicateKeys(doc); err == nil || !strings.Contains(err.Error(), "exceeded max depth") {
			t.Errorf("%s: %v, want encoding/json's depth refusal", name, err)
		}
	}
}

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
