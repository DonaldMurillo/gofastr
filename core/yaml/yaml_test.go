package yaml

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func mustParse(t *testing.T, src string) *Node {
	t.Helper()
	n, err := Parse(src)
	if err != nil {
		t.Fatalf("Parse(%q): %v", src, err)
	}
	return n
}

func assertParseErr(t *testing.T, src, wantSub string) {
	t.Helper()
	_, err := Parse(src)
	if err == nil {
		t.Fatalf("Parse(%q) succeeded, want error (%q)", src, wantSub)
	}
	if wantSub != "" && !strings.Contains(err.Error(), wantSub) {
		t.Fatalf("Parse(%q) err = %q, want %q", src, err, wantSub)
	}
}

func TestMappingScalarColumnUsesValuePosition(t *testing.T) {
	for _, tt := range []struct {
		name, yaml string
		column     int
	}{
		{"map", "name: name", 7},
		{"list item", "- name: name", 9},
		{"list item with extra spaces", "-   name: \t name", 13},
		{"quoted key with colon", `"name: name": name`, 15},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := mustParse(t, tt.yaml)
			if root.Kind == List {
				root = root.List[0]
			}
			if len(root.Map) != 1 {
				t.Fatalf("got %d mapping values, want 1", len(root.Map))
			}
			for _, value := range root.Map {
				if value.Column != tt.column {
					t.Errorf("value column = %d, want %d", value.Column, tt.column)
				}
			}
		})
	}
}

func TestParseSubsetMapsListsAndScalars(t *testing.T) {
	node := mustParse(t, "\napp:\n  name: \"Demo # not a comment\"\n  enabled: true\n  retries: 3\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n        values: [draft, \"published\"]\n")
	if node.Kind != Map {
		t.Fatalf("root kind = %v, want Map", node.Kind)
	}
	app := node.Map["app"]
	if app.Map["name"].Value != "Demo # not a comment" || app.Map["enabled"].Value != true || app.Map["retries"].Value != int64(3) {
		t.Fatalf("app = %#v", app.Map)
	}
	values := node.Map["entities"].List[0].Map["fields"].List[0].Map["values"].List
	if len(values) != 2 || values[0].Value != "draft" || values[1].Value != "published" {
		t.Fatalf("values = %#v", values)
	}
}

func TestParseSubsetScalarVariants(t *testing.T) {
	node := mustParse(t, "\nsingle: 'it''s fine'\ndouble: \"line\\nbreak\"\nnull_a: null\nnull_b: ~\nfloat: 1.25\nnegative: -7\ncommented: value # removed\nhash: \"value # kept\"\nempty_list: []\n")
	for key, want := range map[string]any{
		"single": "it's fine", "double": "line\nbreak", "null_a": nil, "null_b": nil,
		"float": 1.25, "negative": int64(-7), "commented": "value", "hash": "value # kept",
	} {
		if got := node.Map[key].Value; got != want {
			t.Fatalf("%s = %#v, want %#v", key, got, want)
		}
	}
	if len(node.Map["empty_list"].List) != 0 {
		t.Fatalf("empty_list len = %d", len(node.Map["empty_list"].List))
	}
}

func TestParseSubsetNestedListItems(t *testing.T) {
	node := mustParse(t, "\nscreens:\n  -\n    name: home\n    body:\n      -\n        type: heading\n        text: Home\n")
	if body := node.Map["screens"].List[0].Map["body"].List[0].Map; body["type"].Value != "heading" || body["text"].Value != "Home" {
		t.Fatalf("body = %#v", body)
	}
}

func TestFlowMapErrMentionsBlockStyle(t *testing.T) {
	_, err := Parse("\nentities:\n  - name: Article\n    fields:\n      - { name: title, type: string }\n")
	if want := `yaml:5:9: flow mapping "{ ... }" is not supported; use block style (one "key: value" per indented line)`; err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func TestFlowMapValueErrMatches(t *testing.T) {
	_, err := Parse("fields: { name: title }\n")
	if want := `yaml:1:9: flow mapping "{ ... }" is not supported; use block style (one "key: value" per indented line)`; err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func TestListItemFirstKeyOwnsDeeperLines(t *testing.T) {
	node := mustParse(t, "\nbody:\n  - props:\n      href: /a\n      label: A\n    kind: link\n")
	item := node.Map["body"].List[0].Map
	props := item["props"]
	if props == nil || props.Kind != Map || props.Map["href"] == nil || props.Map["href"].Value != "/a" || props.Map["label"].Value != "A" {
		t.Fatalf("props = %#v", props)
	}
	if item["kind"] == nil || item["kind"].Value != "link" {
		t.Fatalf("kind = %#v", item["kind"])
	}
	if _, flat := item["href"]; flat {
		t.Fatalf("href flattened into item: %#v", item)
	}
	seq := mustParse(t, "- a:\n  - x\n")
	if a := seq.List[0].Map["a"]; a == nil || a.Kind != List || len(a.List) != 1 || a.List[0].Value != "x" {
		t.Fatalf("a = %#v", a)
	}
}

func TestListItemMisindentedContinuation(t *testing.T) {
	for _, src := range []string{
		"body:\n  - kind: link\n      href: /a\n",
		"body:\n  - kind: link\n   href: /a\n",
		"body:\n  - props:\n      href: /a\n     label: A\n",
	} {
		assertParseErr(t, src, "")
	}
}

func TestParseSubsetRejectsUnsupportedSyntax(t *testing.T) {
	for _, input := range []string{
		"app: {name: demo}\n", "items:\n  - [a: b, c]\n", "app:\n\tname: demo\n",
		"values: [one, \"two]\n", "name: \"unterminated\n", "bad scalar: value: nested\n",
		"defaults: &base\n", "copy: *base\n", "name: !!str demo\n",
	} {
		assertParseErr(t, input, "")
	}
}

func TestNestedMappingSeparatorsInScalars(t *testing.T) {
	for _, input := range []string{
		`description: - "Refund: order"`, "name: key:\tvalue", "- name: key:\tvalue",
		"values: [draft, published:\tactive]", "values: [draft, published:]",
	} {
		assertParseErr(t, input, "nested mapping")
	}
	values := mustParse(t, "values: [https://example.org, 'published:\tactive', 'published:']").Map["values"].List
	if len(values) != 3 || values[0].Value != "https://example.org" || values[1].Value != "published:\tactive" || values[2].Value != "published:" {
		t.Fatalf("unexpected values: %#v", values)
	}
}

func TestParseSkipsLeadingBOM(t *testing.T) {
	if got := mustParse(t, "\ufeffapp: demo\n").Map["app"]; got == nil || got.Value != "demo" {
		t.Fatalf("app = %#v", got)
	}
}

func TestParseCommentAfterTab(t *testing.T) {
	node := mustParse(t, "port: 8080\t# note\nname: demo \t # note\n")
	if node.Map["port"].Value != int64(8080) || node.Map["name"].Value != "demo" {
		t.Fatalf("got %#v", node.Map)
	}
}

func TestInlineListTrailingComma(t *testing.T) {
	node := mustParse(t, "values: [draft, published,]\nquoted: [\"\", a]\n")
	if got := node.Map["values"].List; len(got) != 2 || got[1].Value != "published" {
		t.Fatalf("values = %#v", got)
	}
	if got := node.Map["quoted"].List; len(got) != 2 || got[0].Value != "" {
		t.Fatalf("quoted = %#v", got)
	}
	for _, in := range []string{"v: [a,,b]\n", "v: [,]\n", "v: [,a]\n", "v: [a,,]\n"} {
		assertParseErr(t, in, "")
	}
}

func TestCompactNestedListRefused(t *testing.T) {
	for _, in := range []string{"- - a\n", "items:\n  - - name: x\n", "- -\n", "-   - a\n"} {
		assertParseErr(t, in, "")
	}
	if got := mustParse(t, "- -5\n- \"- a\"\n").List; len(got) != 2 || got[0].Value != int64(-5) || got[1].Value != "- a" {
		t.Fatalf("list = %v", got)
	}
}

func TestMappingValueColumn(t *testing.T) {
	node := mustParse(t, "outer:\n  same: same\nitems:\n  -   same: same")
	if got := node.Map["outer"].Map["same"].Column; got != 9 {
		t.Errorf("mapping value column = %d, want 9", got)
	}
	if got := node.Map["items"].List[0].Map["same"].Column; got != 13 {
		t.Errorf("list mapping value column = %d, want 13", got)
	}
}

func TestListIndentedScalarColumn(t *testing.T) {
	if got := mustParse(t, "-   value").List[0].Column; got != 5 {
		t.Errorf("scalar column = %d, want 5", got)
	}
	for _, item := range []string{"{key: value}", "- nested"} {
		assertParseErr(t, "items:\n  -   "+item, "yaml:2:7:")
	}
}

func TestCRLineBreak(t *testing.T) {
	node := mustParse(t, "first: 1\rsecond: 2")
	if node.Map["first"].Value != int64(1) || node.Map["second"].Value != int64(2) {
		t.Fatalf("got %#v", node.Map)
	}
}

func TestListMappingDuplicateReportsKeyLine(t *testing.T) {
	assertParseErr(t, "- item:\n    child: value\n  item: repeated", "first defined at line 1")
}

func TestInlineListScalarColumns(t *testing.T) {
	assertParseErr(t, "v: [,a]", "yaml:1:5: empty inline list item")
	assertParseErr(t, "v: [a,  ,b]", "yaml:1:9: empty inline list item")
	assertParseErr(t, "v: [a,  'b]", "yaml:1:9: unterminated quoted scalar")
	node := mustParse(t, "items: [  first, 'has, comma', third]")
	for i, want := range []int{11, 18, 32} {
		if got := node.Map["items"].List[i].Column; got != want {
			t.Errorf("item %d column = %d, want %d", i, got, want)
		}
	}
}

func TestBlockScalarHeadersRefused(t *testing.T) {
	const why = "block scalars (| and >) are not supported; write the text on one line, in double quotes with \\n for a line break"
	for in, at := range map[string]string{
		"text: |\n": "yaml:1:7: ", "text: >-\nnext: a\n": "yaml:1:7: ", "text: |2+ # note\n": "yaml:1:7: ",
		"a: 1\ntext: >+1\n": "yaml:2:7: ", "- |\n": "yaml:1:3: ", "- text: >\n  next: a\n": "yaml:1:9: ",
		"text: |\n  # A heading\nnext: a\n": "yaml:1:7: ", "text: |\n  a line\n": "yaml:1:7: ",
	} {
		if _, err := Parse(in); err == nil || err.Error() != at+why {
			t.Errorf("Parse(%q) = %v, want %q", in, err, at+why)
		}
	}
	for in, want := range map[string]string{
		"v: '|'\n": "|", "v: \">-\"\n": ">-", "v: >= 5\n": ">= 5", "v: a | b\n": "a | b", "v: \\|\n": "\\|",
	} {
		if got := mustParse(t, in).Map["v"].Value; got != want {
			t.Errorf("Parse(%q) = %#v, want %q", in, got, want)
		}
	}
}

func TestInlineListEndsAtItsClosingBracket(t *testing.T) {
	const why = "unexpected text after the inline list's closing bracket"
	for in, at := range map[string]string{
		"tags: [a] [b]\n": "yaml:1:11: ", "- [a, 'x]'] ]\n": "yaml:1:13: ", "tags: [a]b, c]\n": "yaml:1:10: ",
		"- tags: [a], [b]\n": "yaml:1:12: ", "tags: [] []\n": "yaml:1:10: ", "tags: [[a] b], c] # x\n": "yaml:1:14: ",
	} {
		if _, err := Parse(in); err == nil || err.Error() != at+why {
			t.Errorf("Parse(%q) = %v, want %q", in, err, at+why)
		}
	}
	for in, want := range map[string][]string{
		"v: [a[0], 'b]', \"c [\", d]\n": {"a[0]", "b]", "c [", "d"},
		"v: [it's, a [b, c]\n":          {"it's", "a [b", "c"},
	} {
		for i, item := range mustParse(t, in).Map["v"].List {
			if i >= len(want) || item.Value != want[i] {
				t.Errorf("Parse(%q)[%d] = %#v, want %q", in, i, item.Value, want)
			}
		}
	}
}

func TestCoreSchemaScalarResolution(t *testing.T) {
	for raw, want := range map[string]any{
		"true": true, "True": true, "TRUE": true, "false": false, "False": false, "FALSE": false,
		"null": nil, "Null": nil, "NULL": nil, "~": nil, "tRuE": "tRuE", "fAlSe": "fAlSe", "nUlL": "nUlL",
		"0x1.8p1": "0x1.8p1", "0x1ep1": "0x1ep1", "-0x1.0p0": "-0x1.0p0", "1.5": 1.5, "-2.5e3": -2500.0,
		"1e3": 1000.0, ".5": 0.5, "1.": 1.0, "Infinity": "Infinity", "1_000.5": "1_000.5", "42": int64(42),
	} {
		if got := mustParse(t, "v: "+raw+"\n").Map["v"].Value; got != want {
			t.Errorf("v: %s = %#v, want %#v", raw, got, want)
		}
	}
}

func TestCoreSchemaIntegerResolution(t *testing.T) {
	for raw, want := range map[string]any{
		"0x10": int64(16), "0xAf": int64(175), "0o10": int64(8),
		"0x7fffffffffffffff": int64(1<<63 - 1), "0o777777777777777777777": int64(1<<63 - 1),
		"010": int64(10), "+010": int64(10), "-010": int64(-10),
		"0x8000000000000000": "0x8000000000000000", "0o1000000000000000000000": "0o1000000000000000000000",
		"0x": "0x", "0o": "0o", "0xg": "0xg", "0o8": "0o8", "0x+10": "0x+10", "0o-10": "0o-10",
		"-0x10": "-0x10", "+0x1F": "+0x1F", "+0o10": "+0o10", "0X10": "0X10", "0O10": "0O10",
		"0b10": "0b10", "1_000": "1_000", "0x1_0": "0x1_0", "0o1_0": "0o1_0", `"0x10"`: "0x10", "'0o10'": "0o10",
	} {
		t.Run(raw, func(t *testing.T) {
			if got := mustParse(t, "v: "+raw+"\n").Map["v"].Value; got != want {
				t.Errorf("got %T(%v), want %T(%v)", got, got, want, want)
			}
		})
	}
}

func TestCoreSchemaOutOfRangeFloatRefused(t *testing.T) {
	for _, raw := range []string{"1e999", "-1e999", "[1, 1e400]"} {
		assertParseErr(t, "v: "+raw+"\n", "out of range")
	}
	if got := mustParse(t, "v: \"1e999\"\n").Map["v"].Value; got != "1e999" {
		t.Errorf("quoted 1e999 = %v", got)
	}
}

func TestNeedsQuote(t *testing.T) {
	for _, s := range []string{
		"True", "FALSE", "Null", "~", "+010", "0x10", "0o10", ".5", "1e3", "1e999",
		"", " leading", "trailing ", "interior\ttab", "first\nsecond", "a\x7fb", "a\xffb",
		"#comment", "a #comment", "a: b", "trailing:", "- list", "a,b", "a[b]", "a{b}", "it's", `"quote"`,
	} {
		if !NeedsQuote(s) {
			t.Errorf("NeedsQuote(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"tRuE", "yes", "open", "+0x1F", "1_000", "0x1.8p1", "1_000.5", "9:30", "café", "a#b"} {
		if NeedsQuote(s) {
			t.Errorf("NeedsQuote(%q) = true, want false", s)
		}
	}
}

func TestLocalTagRefused(t *testing.T) {
	for _, in := range []string{"v: !foo bar\n", "v: !foo\n", "v: !\n", "v: [a, !x b]\n", "v:\n  - !env HOME\n"} {
		assertParseErr(t, in, "tag")
	}
	if got := mustParse(t, "v: \"!foo\"\n").Map["v"].Value; got != "!foo" {
		t.Errorf("quoted !foo = %v", got)
	}
}

func TestDoubleQuotedEscapesFollowYAML(t *testing.T) {
	for in, want := range map[string]string{
		`"caf\xe9"`: "café", `"\x41\u00e9\U0001F600"`: "Aé😀", `"a\/b"`: "a/b", `"\e[0m"`: "\x1b[0m",
		`"\N\_\L\P"`: "\u0085\u00a0\u2028\u2029", `"\0\a\b\t\n\v\f\r"`: "\x00\a\b\t\n\v\f\r",
		`"\ x"`: " x", `"q\"q\\"`: `q"q\`, `"plain é"`: "plain é",
	} {
		got, _ := mustParse(t, "k: "+in).Map["k"].Value.(string)
		if got != want || !utf8.ValidString(got) {
			t.Errorf("%s = %q (valid=%v), want %q", in, got, utf8.ValidString(got), want)
		}
	}
}

func TestDoubleQuotedRefusesNonYAMLEscapes(t *testing.T) {
	for _, in := range []string{`"\101"`, `"\'"`, `"\q"`, `"\x4"`, `"\u12"`, `"\uD800"`, `"\U00110000"`, `"\x+1"`, `"a\"`} {
		if n, err := Parse("k: " + in); err == nil {
			t.Errorf("%s accepted as %q", in, n.Map["k"].Value)
		} else if strings.Contains(err.Error(), "invalid syntax") {
			t.Errorf("%s: error %q names no YAML rule", in, err)
		}
	}
}

func TestIndentlessMappingLists(t *testing.T) {
	for _, input := range []string{
		"items:\n- a\n- b\nnext: done\n",
		"outer:\n  items:\n  - a\n  - b\n  next: done\n",
		"- items:\n  - a\n  - b\n  next: done\n",
	} {
		t.Run(input, func(t *testing.T) {
			node := mustParse(t, input)
			if node.Kind == List {
				node = node.List[0]
			} else if outer := node.Map["outer"]; outer != nil {
				node = outer
			}
			items := node.Map["items"]
			if items.Kind != List || len(items.List) != 2 || items.List[0].Value != "a" || items.List[1].Value != "b" || node.Map["next"].Value != "done" {
				t.Fatalf("got %#v", node)
			}
		})
	}
}

func TestYAMLKeyRejectReason_EachVectorIndependently(t *testing.T) {
	for _, tc := range []struct{ name, key, want string }{
		{"empty", "", "empty key"}, {"newline only", "a\nb", "control or invisible"},
		{"carriage return only", "a\rb", "control or invisible"}, {"flow indicator only", "a[b", "flow indicators"},
		{"tab only", "a\tb", "control or invisible"}, {"leading space only", " a", "edge whitespace"},
		{"trailing space only", "a ", "edge whitespace"}, {"DEL only", "a\x7fb", "control or invisible"},
		{"bidi override only", "a\u202eb", "control or invisible"}, {"zero width only", "a\u200bb", "control or invisible"},
		{"invalid UTF-8 only", "a\xffb", "control or invisible"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := KeyRejectReason(tc.key); !strings.Contains(got, tc.want) {
				t.Errorf("KeyRejectReason(%q) = %q, want %q", tc.key, got, tc.want)
			}
		})
	}
}

func TestYAMLKeyRejectReason_AcceptsRealKeys(t *testing.T) {
	for _, key := range []string{"name", "created_at", "data-label", "primary-fg", "text-muted", "icon", "-a", "a-b", "a.b", "a b", "Title", "id"} {
		if reason := KeyRejectReason(key); reason != "" {
			t.Errorf("KeyRejectReason(%q) = %q", key, reason)
		}
	}
}

func TestFormatKeyRoundTrips(t *testing.T) {
	for _, key := range []string{"plain", "café: #1", "`back\\slash'\"key", "- key", "&key", "*key", "!key"} {
		text := FormatKey(key) + ": value"
		if doc := mustParse(t, text); doc.Map[key] == nil || doc.Map[key].Value != "value" || len(doc.Map) != 1 {
			t.Errorf("FormatKey(%q): %q lost mapping", key, text)
		}
	}
}

func TestPlainApostropheIsNotAQuote(t *testing.T) {
	for _, c := range []struct {
		in, key string
		want    any
	}{
		{"name: O'Reilly # note\n", "name", "O'Reilly"},
		{"name: it's \"fine\" # note\n", "name", `it's "fine"`},
		{"name: 'it''s # kept' # note\n", "name", "it's # kept"},
		{"name: \"a # b\" # note\n", "name", "a # b"},
		{"owner's: x # note\n", "owner's", "x"},
		{"'k # 1': v # note\n", "k # 1", "v"},
	} {
		if got := mustParse(t, c.in).Map[c.key]; got == nil || got.Value != c.want {
			t.Errorf("Parse(%q)[%q] = %#v, want %q", c.in, c.key, got, c.want)
		}
	}
	want := []string{"O'Reilly", "Jane", "a, b", "c # d"}
	got := mustParse(t, "authors: [O'Reilly, Jane, 'a, b', \"c # d\"] # note\n").Map["authors"]
	if got == nil || len(got.List) != len(want) {
		t.Fatalf("inline list = %#v", got)
	}
	for i, w := range want {
		if got.List[i].Value != w {
			t.Errorf("item %d = %#v, want %q", i, got.List[i].Value, w)
		}
	}
	n := mustParse(t, "- O'Reilly # note\n- 'x # y'\n")
	if n.List[0].Value != "O'Reilly" || n.List[1].Value != "x # y" {
		t.Errorf("list items = %#v, %#v", n.List[0].Value, n.List[1].Value)
	}
}

func TestSplitMappingSharesQuoteScanner(t *testing.T) {
	for _, c := range []struct {
		in, key string
		ok      bool
	}{
		{`"host:port": ok`, `"host:port"`, true}, {`'it''s: x': y`, `'it''s: x'`, true},
		{`owner's: ok`, `owner's`, true}, {`"a\": b": c`, `"a\": b"`, true},
		{`url: https://x.test`, `url`, true}, {`https://x.test`, ``, false},
		{`"unterminated: x`, ``, false}, {`[a, "b: c"]`, ``, false},
		{`- 'x: y'`, ``, false}, {`{ "k: v" }: w`, `{ "k: v" }`, true},
	} {
		if key, _, _, ok := splitMapping(c.in); ok != c.ok || key != c.key {
			t.Errorf("splitMapping(%q) = %q, %v; want %q, %v", c.in, key, ok, c.key, c.ok)
		}
	}
}

func TestMappingColonRespectsQuotesAndSeparation(t *testing.T) {
	if n := mustParse(t, "\"host:port\": ok\n"); n.Map["host:port"].Value != "ok" {
		t.Fatalf("quoted key: %v", n)
	}
	if n := mustParse(t, "- https://example.com\n"); n.List[0].Kind != Scalar || n.List[0].Value != "https://example.com" {
		t.Fatalf("URL list: %v", n)
	}
}

func TestMappingKeepsPlainApostropheKeys(t *testing.T) {
	if n := mustParse(t, "owner's: ok\n"); n.Map["owner's"].Value != "ok" {
		t.Fatal(n)
	}
}

func TestSingleQuotedScalarsRejectInteriorQuote(t *testing.T) { assertParseErr(t, "key: 'a'b'\n", "") }

func TestTabInsideQuotedValue(t *testing.T) {
	if n := mustParse(t, "key: \"a\tb\"\n"); n.Map["key"].Value != "a\tb" {
		t.Fatal(n.Map["key"].Value)
	}
}

func TestMappingKeysRejectDecodedControls(t *testing.T) {
	for _, input := range []string{`"a\nb": x`, `"a\u0000b": x`, "a\tb: x", "a\rb: x"} {
		assertParseErr(t, input, "")
	}
}

func TestListItemKeyColumnLineIsSibling(t *testing.T) {
	item := mustParse(t, "- a:\n  b: 1\n").List[0].Map
	if item["b"] == nil || item["b"].Value != int64(1) {
		t.Fatalf("b = %#v", item["b"])
	}
	if a := item["a"]; a == nil || a.Kind != Map || len(a.Map) != 0 {
		t.Fatalf("a = %#v", a)
	}
}

func TestParseErrorsNameLineAndColumn(t *testing.T) {
	for doc, want := range map[string]string{
		"a: 1\n- b\n":            "yaml:2:1: unexpected indentation",
		"- a\nb: 1\n":            "yaml:2:1: unexpected indentation",
		"a:\n    b: 1\n  c: 2\n": "yaml:3:3: unexpected indentation",
		"\ta: 1\n":               "yaml:1:1: tabs are not supported for indentation",
		"\" pad \": 1\n":         `yaml:1:1: invalid quoted mapping key "\" pad \""`,
		"a:\n  \"\": 1\n":        `yaml:2:3: invalid quoted mapping key "\"\""`,
		"-\n  : 1\n":             "yaml:2:3: expected key: value",
		"- a:\n    : 1\n":        "yaml:2:5: expected key: value",
		"a: [x, y\n":             "yaml:1:4: unterminated inline list",
		"a: [[x]]\n":             "yaml:1:5: inline lists may only contain scalar values",
		"a: \"\n":                "yaml:1:4: unterminated quoted scalar",
		"a: \"x\"y\"\n":          "yaml:1:4: unescaped quote in scalar",
	} {
		if node, err := Parse(doc); node != nil || err == nil || err.Error() != want {
			t.Errorf("Parse(%q) = %v, %v; want error %q", doc, node, err, want)
		}
	}
}

func TestScalarsThatOnlyLookNumericStayStrings(t *testing.T) {
	for raw, want := range map[string]any{".": ".", "1e": "1e", "e5": "e5", "1e+": "1e+", "-.e1": "-.e1", "1e5": 100000.0, ".5": 0.5, "1.": 1.0} {
		root, err := Parse("a: " + raw + "\n")
		if err != nil || root.Map["a"].Value != want {
			t.Errorf("a: %s parsed as %#v (%v), want %#v", raw, root.Map["a"].Value, err, want)
		}
	}
	list, err := Parse("-\n- a\n")
	if err != nil || len(list.List) != 2 || list.List[0].Kind != Map || len(list.List[0].Map) != 0 || list.List[1].Value != "a" {
		t.Fatalf("a bare dash is an empty map item: %+v, %v", list, err)
	}
}

func TestBoolValueAndExpectMapNameTheField(t *testing.T) {
	root, err := Parse("on: true\noff: false\nword: \"true\"\nnested:\n  k: v\n")
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]bool{"on": true, "off": false} {
		if got, err := BoolValue(root.Map[key], key); err != nil || got != want {
			t.Errorf("BoolValue(%s) = %v, %v", key, got, err)
		}
	}
	for _, key := range []string{"word", "nested", "absent"} {
		if got, err := BoolValue(root.Map[key], "cfg."+key); got || err == nil || err.Error() != "cfg."+key+" must be a boolean" {
			t.Errorf("BoolValue(%s) = %v, %v", key, got, err)
		}
	}
	for _, key := range []string{"word", "on", "absent"} {
		if m, err := ExpectMap(root.Map[key], "cfg."+key); m != nil || err == nil || err.Error() != "cfg."+key+" must be a map" {
			t.Errorf("ExpectMap(%s) = %v, %v", key, m, err)
		}
	}
	if m, err := ExpectMap(root.Map["nested"], "cfg.nested"); err != nil || m["k"].Value != "v" {
		t.Errorf("ExpectMap(nested) = %v, %v", m, err)
	}
}
