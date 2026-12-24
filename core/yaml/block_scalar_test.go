package yaml

import "testing"

// A block scalar with nothing indented under it, or only # lines, read as the
// text of its header: description: | stored the description "|".
func TestBlockScalarHeadersRefused(t *testing.T) {
	const why = "block scalars (| and >) are not supported; write the text on one line, in double quotes with \\n for a line break"
	for in, at := range map[string]string{
		"text: |\n":                         "yaml:1:7: ",
		"text: >-\nnext: a\n":               "yaml:1:7: ",
		"text: |2+ # note\n":                "yaml:1:7: ",
		"a: 1\ntext: >+1\n":                 "yaml:2:7: ",
		"- |\n":                             "yaml:1:3: ",
		"- text: >\n  next: a\n":            "yaml:1:9: ",
		"text: |\n  # A heading\nnext: a\n": "yaml:1:7: ",
		"text: |\n  a line\n":               "yaml:1:7: ",
	} {
		if _, err := Parse(in); err == nil || err.Error() != at+why {
			t.Errorf("Parse(%q) error = %v, want %q", in, err, at+why)
		}
	}
	for in, want := range map[string]string{
		"v: '|'\n": "|", "v: \">-\"\n": ">-", "v: >= 5\n": ">= 5", "v: a | b\n": "a | b", "v: \\|\n": "\\|",
	} {
		if n, err := Parse(in); err != nil || n.Map["v"].Value != want {
			t.Errorf("Parse(%q) = %#v, %v; want %q", in, n, err, want)
		}
	}
}

// Text after an inline list's closing bracket joined the list's items:
// tags: [a] [b] read as the one item "a] [b".
func TestInlineListEndsAtItsClosingBracket(t *testing.T) {
	const why = "unexpected text after the inline list's closing bracket"
	for in, at := range map[string]string{
		"tags: [a] [b]\n":         "yaml:1:11: ",
		"- [a, 'x]'] ]\n":         "yaml:1:13: ",
		"tags: [a]b, c]\n":        "yaml:1:10: ",
		"- tags: [a], [b]\n":      "yaml:1:12: ",
		"tags: [] []\n":           "yaml:1:10: ",
		"tags: [[a] b], c] # x\n": "yaml:1:14: ",
	} {
		if _, err := Parse(in); err == nil || err.Error() != at+why {
			t.Errorf("Parse(%q) error = %v, want %q", in, err, at+why)
		}
	}
	for in, want := range map[string][]string{
		"v: [a[0], 'b]', \"c [\", d]\n": {"a[0]", "b]", "c [", "d"},
		"v: [it's, a [b, c]\n":          {"it's", "a [b", "c"},
	} {
		n, err := Parse(in)
		if err != nil {
			t.Errorf("Parse(%q): %v", in, err)
			continue
		}
		for i, item := range n.Map["v"].List {
			if i >= len(want) || item.Value != want[i] {
				t.Errorf("Parse(%q) item %d = %#v, want %q", in, i, item.Value, want)
			}
		}
	}
}
