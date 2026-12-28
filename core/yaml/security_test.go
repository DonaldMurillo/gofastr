package yaml

import (
	"os"
	"os/exec"
	"runtime/debug"
	"strings"
	"testing"
)

func nestedYAML(n int) string {
	var sb strings.Builder
	for i := range n {
		sb.WriteString(strings.Repeat(" ", i))
		sb.WriteString("k:\n")
	}
	sb.WriteString(strings.Repeat(" ", n))
	sb.WriteString("v: 1\n")
	return sb.String()
}

func inlineBomb(n int) string { return "a: " + strings.Repeat("[", n) + strings.Repeat("]", n) }

func runCappedStackSubprocess(t *testing.T, testName, envKey, doc string) {
	t.Helper()
	if os.Getenv(envKey) == "1" {
		debug.SetMaxStack(1 << 20)
		_, _ = Parse(doc)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+testName+"$")
	cmd.Env = append(os.Environ(), envKey+"=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		if len(out) > 4000 {
			out = out[:4000]
		}
		t.Fatalf("SECURITY: [yaml] %s crashed subprocess: %v\n%s", testName, err, out)
	}
}

func TestYAML_DeepNestingRejected(t *testing.T) {
	if _, err := Parse(nestedYAML(200)); err == nil {
		t.Fatal("SECURITY: [yaml] Parse accepted 200-level nesting")
	}
}

func TestYAML_ShallowNestingStillParses(t *testing.T) {
	if node := mustParse(t, nestedYAML(50)); node.Kind != Map {
		t.Fatalf("expected Map root, got %#v", node)
	}
}

func TestYAML_DeepNestingNoStackExhaust(t *testing.T) {
	runCappedStackSubprocess(t, "TestYAML_DeepNestingNoStackExhaust", "YAML_DEEP_SUBPROCESS", nestedYAML(3000))
}

func TestYAMLDepthBoundaryExact(t *testing.T) {
	mustParse(t, nestedYAML(127))
	if _, err := Parse(nestedYAML(128)); err == nil {
		t.Error("SECURITY: [yaml] 128-level nesting parsed")
	}
}

func TestYAML_InlineListNoStackExhaust(t *testing.T) {
	runCappedStackSubprocess(t, "TestYAML_InlineListNoStackExhaust", "YAML_INLINE_SUBPROCESS", inlineBomb(50000))
}

func TestYAML_FlatInlineListStillParses(t *testing.T) {
	if inner := mustParse(t, "a: [1, 2, 3]\n").Map["a"]; inner == nil || inner.Kind != List || len(inner.List) != 3 {
		t.Errorf("flat inline list regressed: %#v", inner)
	}
}

func TestYAMLAnchorAliasRejectedAtValueSurfaces(t *testing.T) {
	for name, doc := range map[string]string{
		"anchor as map value": "a: &anch 1\n", "alias as map value": "a: *anch\n",
		"anchor in nested map": "outer:\n  inner: &x 1\n", "alias as list item": "items:\n  - *x\n",
		"anchor in list-item map": "items:\n  - k: &x 1\n", "anchor in inline list": "a: [&x 1, b]\n",
		"alias in inline list": "a: [b, *x]\n", "tag as map value": "a: !!str 1\n",
		"tag in nested map": "outer:\n  inner: !!int 7\n", "anchor at deep indent": "a:\n  b:\n    c:\n      d: &deep 1\n",
	} {
		if _, err := Parse(doc); err == nil {
			t.Errorf("SECURITY: [yaml] accepted anchor/alias/tag at %q: %q", name, doc)
		}
	}
}

func TestYAMLAnchorGuardsComposeWithDepth(t *testing.T) {
	deepAnchor := func(levels int) string {
		var sb strings.Builder
		for i := range levels {
			sb.WriteString(strings.Repeat(" ", i))
			sb.WriteString("k:\n")
		}
		sb.WriteString(strings.Repeat(" ", levels))
		sb.WriteString("v: &boom 1\n")
		return sb.String()
	}
	assertParseErr(t, deepAnchor(100), "")
	assertParseErr(t, deepAnchor(200), "")
}

func TestYAMLQuotedKeysEvadeDuplicateGuard(t *testing.T) {
	for name, doc := range map[string]string{
		"quoted twin at top level": "\"title\": second\ntitle: first\n",
		"single-quoted twin":       "'title': second\ntitle: first\n",
		"anchor-decorated key":     "&title: second\ntitle: first\n",
		"tag-decorated key":        "!!str title: second\ntitle: first\n",
		"nested map keys":          "auth:\n  \"enabled\": true\n  enabled: false\n",
		"list-item continuation":   "items:\n  - a: 1\n    \"a\": 2\n",
		"list-item flow-char key":  "items:\n  - a[b]: 1\n",
	} {
		if _, err := Parse(doc); err == nil {
			t.Errorf("SECURITY: [yaml] %s parsed cleanly:\n%s", name, doc)
		}
	}
	mustParse(t, "title: first\nother: second\n")
}

func TestYAML_DuplicateKeysRejected(t *testing.T) {
	for _, c := range []struct{ name, doc string }{
		{"top level, different values", "auth: false\nauth: true\n"},
		{"nested map, different values", "app:\n  auth:\n    enabled: false\n    enabled: true\n"},
		{"duplicate key with map values", "dev:\n  a: 1\ndev:\n  a: 2\n"},
		{"duplicate key inside one list item", "items:\n  - a: 1\n    a: 2\n"},
	} {
		t.Run(c.name, func(t *testing.T) { assertParseErr(t, c.doc, "") })
	}
	mustParse(t, "a: 1\nb: 2\n")
	mustParse(t, "items:\n  - a: 1\n  - a: 2\n")
}

func TestYAML_DuplicateKeyErrorNamesKeyAndLines(t *testing.T) {
	for _, c := range []struct{ name, doc, want string }{
		{"flat", "auth: false\nauth: true\n", `yaml:2:1: duplicate mapping key "auth" (first defined at line 1)`},
		{"nested", "app:\n  auth:\n    enabled: false\n    enabled: true\n", `yaml:4:5: duplicate mapping key "enabled" (first defined at line 3)`},
		{"list item then two continuations", "items:\n  - a: 1\n    a: 2\n    a: 3\n", `yaml:3:5: duplicate mapping key "a" (first defined at line 2)`},
		{"list item then one continuation", "items:\n  - a: 1\n    a: 2\n", `yaml:3:5: duplicate mapping key "a" (first defined at line 2)`},
		{"list item nested first value", "- a:\n    b: 1\n  a: 2\n", `yaml:3:3: duplicate mapping key "a" (first defined at line 1)`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Parse(c.doc); err == nil || err.Error() != c.want {
				t.Fatalf("got %v, want %s", err, c.want)
			}
		})
	}
	_, err := Parse("items:\n  - a: 1\n    a: 2\n")
	if err == nil || !strings.Contains(err.Error(), `duplicate mapping key "a"`) || !strings.Contains(err.Error(), "first defined at line 2") {
		t.Fatalf("list-item error = %v", err)
	}
}

func TestYAML_YAML11BooleansStayStrings(t *testing.T) {
	for _, raw := range []string{"yes", "no", "on", "off", "y", "n", "Yes", "NO", "TRUE", "True", "false", "False"} {
		v := mustParse(t, "k: "+raw+"\n").Map["k"].Value
		switch raw {
		case "TRUE", "True", "false", "False":
			if _, ok := v.(bool); !ok {
				t.Errorf("%q should decode as bool, got %T(%v)", raw, v, v)
			}
		default:
			if s, ok := v.(string); !ok || s != raw {
				t.Errorf("%q should stay string, got %T(%v)", raw, v, v)
			}
		}
	}
}
