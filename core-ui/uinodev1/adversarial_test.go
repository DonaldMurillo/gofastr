package uinodev1

import (
	"fmt"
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
