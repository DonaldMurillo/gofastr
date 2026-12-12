package yaml

import (
	"strings"
	"testing"
)

func TestMappingScalarColumnUsesValuePosition(t *testing.T) {
	for _, tt := range []struct {
		name   string
		yaml   string
		column int
	}{
		{"map", "name: name", 7},
		{"list item", "- name: name", 9},
		{"list item with extra spaces", "-   name: \t name", 13},
		{"quoted key with colon", `"name: name": name`, 15},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root, err := Parse(tt.yaml)
			if err != nil {
				t.Fatal(err)
			}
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
	node, err := Parse(`
app:
  name: "Demo # not a comment"
  enabled: true
  retries: 3
entities:
  - name: posts
    fields:
      - name: title
        type: string
        values: [draft, "published"]
`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if node.Kind != Map {
		t.Fatalf("root kind = %v, want Map", node.Kind)
	}
	app := node.Map["app"]
	if got := app.Map["name"].Value; got != "Demo # not a comment" {
		t.Fatalf("app.name = %v", got)
	}
	if got := app.Map["enabled"].Value; got != true {
		t.Fatalf("app.enabled = %v", got)
	}
	if got := app.Map["retries"].Value; got != int64(3) {
		t.Fatalf("app.retries = %#v", got)
	}
	values := node.Map["entities"].List[0].Map["fields"].List[0].Map["values"].List
	if len(values) != 2 || values[0].Value != "draft" || values[1].Value != "published" {
		t.Fatalf("values = %#v", values)
	}
}

func TestParseSubsetScalarVariants(t *testing.T) {
	node, err := Parse(`
single: 'it''s fine'
double: "line\nbreak"
null_a: null
null_b: ~
float: 1.25
negative: -7
commented: value # removed
hash: "value # kept"
empty_list: []
`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	cases := map[string]any{
		"single":    "it's fine",
		"double":    "line\nbreak",
		"null_a":    nil,
		"null_b":    nil,
		"float":     1.25,
		"negative":  int64(-7),
		"commented": "value",
		"hash":      "value # kept",
	}
	for key, want := range cases {
		if got := node.Map[key].Value; got != want {
			t.Fatalf("%s = %#v, want %#v", key, got, want)
		}
	}
	if got := len(node.Map["empty_list"].List); got != 0 {
		t.Fatalf("empty_list len = %d", got)
	}
}

func TestParseSubsetNestedListItems(t *testing.T) {
	node, err := Parse(`
screens:
  -
    name: home
    body:
      -
        type: heading
        text: Home
`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	body := node.Map["screens"].List[0].Map["body"].List[0].Map
	if body["type"].Value != "heading" || body["text"].Value != "Home" {
		t.Fatalf("body = %#v", body)
	}
}

func TestFlowMapErrMentionsBlockStyle(t *testing.T) {
	_, err := Parse(`
entities:
  - name: Article
    fields:
      - { name: title, type: string }
`)
	if err == nil {
		t.Fatal("Parse returned nil error for flow-mapping list item")
	}
	want := `yaml:5:9: flow mapping "{ ... }" is not supported; use block style (one "key: value" per indented line)`
	if err.Error() != want {
		t.Fatalf("err = %q, want %q", err, want)
	}
}

func TestFlowMapValueErrMatches(t *testing.T) {
	_, err := Parse("fields: { name: title }\n")
	if err == nil {
		t.Fatal("Parse returned nil error for flow-mapping value")
	}
	want := `yaml:1:9: flow mapping "{ ... }" is not supported; use block style (one "key: value" per indented line)`
	if err.Error() != want {
		t.Fatalf("err = %q, want %q", err, want)
	}
}

// A list item's first key with an empty value owns the lines indented
// past that key: they are its value, not siblings flattened into the
// item. "- props:" over a deeper "register_href:" put register_href on
// the item, where nothing reading props.register_href looked.
func TestListItemFirstKeyOwnsDeeperLines(t *testing.T) {
	node, err := Parse(`
body:
  - props:
      href: /a
      label: A
    kind: link
`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	item := node.Map["body"].List[0].Map
	props := item["props"]
	if props == nil || props.Kind != Map || props.Map["href"] == nil || props.Map["href"].Value != "/a" || props.Map["label"].Value != "A" {
		t.Fatalf("props = %#v, want the map {href: /a, label: A}", props)
	}
	if item["kind"] == nil || item["kind"].Value != "link" {
		t.Fatalf("kind = %#v, want the item's sibling key", item["kind"])
	}
	if _, flat := item["href"]; flat {
		t.Fatalf("href flattened into the item: %#v", item)
	}
	seq, err := Parse("- a:\n  - x\n")
	if err != nil {
		t.Fatalf("Parse key-column sequence: %v", err)
	}
	if a := seq.List[0].Map["a"]; a == nil || a.Kind != List || len(a.List) != 1 || a.List[0].Value != "x" {
		t.Fatalf("a = %#v, want the list [x] at the key column", a)
	}
}

// A continuation line between the dash and the item's key column, or
// past it after a scalar first value, belongs to nothing: refuse it.
func TestListItemMisindentedContinuation(t *testing.T) {
	for _, src := range []string{
		"body:\n  - kind: link\n      href: /a\n",
		"body:\n  - kind: link\n   href: /a\n",
		"body:\n  - props:\n      href: /a\n     label: A\n",
	} {
		if _, err := Parse(src); err == nil {
			t.Errorf("Parse accepted %q", src)
		}
	}
}

func TestParseSubsetRejectsUnsupportedSyntax(t *testing.T) {
	cases := []string{
		"app: {name: demo}\n",
		"items:\n  - [a: b, c]\n",
		"app:\n\tname: demo\n",
		"values: [one, \"two]\n",
		"name: \"unterminated\n",
		"bad scalar: value: nested\n",
		"defaults: &base\n",
		"copy: *base\n",
		"name: !!str demo\n",
	}
	for _, input := range cases {
		if _, err := Parse(input); err == nil {
			t.Fatalf("Parse returned nil error for %q", input)
		}
	}
}

func TestNestedMappingSeparatorsInScalars(t *testing.T) {
	for _, input := range []string{
		`description: - "Refund: order"`,
		"name: key:\tvalue",
		"- name: key:\tvalue",
		"values: [draft, published:\tactive]",
		"values: [draft, published:]",
	} {
		if _, err := Parse(input); err == nil || !strings.Contains(err.Error(), "nested mapping") {
			t.Errorf("Parse(%q) error = %v, want a nested mapping error", input, err)
		}
	}
	node, err := Parse("values: [https://example.org, 'published:\tactive', 'published:']")
	if err != nil {
		t.Fatal(err)
	}
	values := node.Map["values"].List
	if len(values) != 3 || values[0].Value != "https://example.org" || values[1].Value != "published:\tactive" || values[2].Value != "published:" {
		t.Fatalf("unexpected values: %#v", values)
	}
}

// A leading byte order mark is not part of the first key (YAML 1.2
// section 5.2): a gofastr.yml saved by a Windows editor reported an
// unknown key that named an invisible character.
func TestParseSkipsLeadingBOM(t *testing.T) {
	node, err := Parse("\ufeffapp: demo\n")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := node.Map["app"]; got == nil || got.Value != "demo" {
		t.Fatalf("app = %#v, keys %v", got, node.Map)
	}
}

// A # after a tab starts a comment, as after a space: `port: 8080<TAB>#
// note` kept the comment in the value and the int failed to parse.
func TestParseCommentAfterTab(t *testing.T) {
	node, err := Parse("port: 8080\t# note\nname: demo \t # note\n")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := node.Map["port"].Value; got != int64(8080) {
		t.Fatalf("port = %#v, want 8080", got)
	}
	if got := node.Map["name"].Value; got != "demo" {
		t.Fatalf("name = %#v, want demo", got)
	}
}

// A trailing comma ends a flow list (YAML 1.2); it adds no "" item, which
// an app-spec enum would then accept as a value.
func TestInlineListTrailingComma(t *testing.T) {
	node, err := Parse("values: [draft, published,]\nquoted: [\"\", a]\n")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := node.Map["values"].List; len(got) != 2 || got[1].Value != "published" {
		t.Fatalf("values = %d items, want [draft published]", len(got))
	}
	if got := node.Map["quoted"].List; len(got) != 2 || got[0].Value != "" {
		t.Fatalf("quoted empty item lost: %d items", len(got))
	}
	for _, in := range []string{"v: [a,,b]\n", "v: [,]\n", "v: [,a]\n", "v: [a,,]\n"} {
		if _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) accepted an empty flow item", in)
		}
	}
}

// A compact nested sequence ("- - a") is outside the subset: it was read
// as the string "- a", or a map key "- name", without a word.
func TestCompactNestedListRefused(t *testing.T) {
	for _, in := range []string{"- - a\n", "items:\n  - - name: x\n", "- -\n", "-   - a\n"} {
		if _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) accepted a compact nested sequence", in)
		}
	}
	node, err := Parse("- -5\n- \"- a\"\n")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := node.List; len(got) != 2 || got[0].Value != int64(-5) || got[1].Value != "- a" {
		t.Fatalf("list = %v", got)
	}
}

func TestMappingValueColumn(t *testing.T) {
	node, err := Parse("outer:\n  same: same\nitems:\n  -   same: same")
	if err != nil {
		t.Fatal(err)
	}
	if got := node.Map["outer"].Map["same"].Column; got != 9 {
		t.Errorf("mapping value column = %d, want 9", got)
	}
	if got := node.Map["items"].List[0].Map["same"].Column; got != 13 {
		t.Errorf("list mapping value column = %d, want 13", got)
	}
}

func TestListIndentedScalarColumn(t *testing.T) {
	node, err := Parse("-   value")
	if err != nil {
		t.Fatal(err)
	}
	if got := node.List[0].Column; got != 5 {
		t.Errorf("scalar column = %d, want 5", got)
	}
}

func TestCRLineBreak(t *testing.T) {
	node, err := Parse("first: 1\rsecond: 2")
	if err != nil {
		t.Fatal(err)
	}
	if node.Map["first"].Value != int64(1) || node.Map["second"].Value != int64(2) {
		t.Fatalf("incorrect mapping after CR line break: %#v", node.Map)
	}
}

func TestListMappingDuplicateReportsKeyLine(t *testing.T) {
	_, err := Parse("- item:\n    child: value\n  item: repeated")
	if err == nil || !strings.Contains(err.Error(), "first defined at line 1") {
		t.Fatalf("duplicate error = %v, want original key on line 1", err)
	}
}

func TestInlineListScalarColumns(t *testing.T) {
	node, err := Parse("items: [  first, 'has, comma', third]")
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []int{11, 18, 32} {
		if got := node.Map["items"].List[i].Column; got != want {
			t.Errorf("item %d column = %d, want %d", i, got, want)
		}
	}
}
