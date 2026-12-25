package ui

import (
	"strings"
	"testing"
)

// FilterRows draws its value inputs outside any FormField, so the input
// itself must name the field sheet that styles .fui-input: on a page with
// no other field (the gallery tile) nothing else would fetch it, and the
// input drew as bare text.
func TestFilterRowsValueInputLoadsFieldSheet(t *testing.T) {
	t.Parallel()
	out := string(FilterRows(FilterRowsConfig{
		ID: "f", FieldName: "f", OpName: "op", ValueName: "v",
		Legend: "Filters", FieldLabel: "Field", OpLabel: "Operator", ValueLabel: "Value",
		Fields:    []SelectOption{{Value: "status", Text: "Status"}},
		Operators: []SelectOption{{Value: "eq", Text: "is"}},
		Rows:      []FilterRow{{Field: "status", Op: "eq", Value: "open"}},
	}))
	i := strings.Index(out, `id="f-1-v"`)
	if i < 0 {
		t.Fatalf("no value input:\n%s", out)
	}
	start := strings.LastIndex(out[:i], "<input")
	tag := out[start : strings.Index(out[start:], ">")+start]
	if !strings.Contains(tag, `data-cui-comp="ui-form-field"`) {
		t.Errorf("the value input does not carry the field sheet's marker: %s", tag)
	}
}

// A row's field or operator from the URL that the lists no longer hold
// selected nothing, so the browser showed the first choice and Apply
// rewrote the filter. Each draws as its own chosen option.
func TestFilterRowsKeepUnlistedChoices(t *testing.T) {
	t.Parallel()
	out := string(FilterRows(FilterRowsConfig{
		ID: "f", FieldName: "f", OpName: "op", ValueName: "v",
		Legend: "Filters", FieldLabel: "Field", OpLabel: "Operator", ValueLabel: "Value",
		Fields:    []SelectOption{{Value: "status", Text: "Status"}},
		Operators: []SelectOption{{Value: "eq", Text: "is"}},
		Rows:      []FilterRow{{Field: "gone", Op: "near", Value: "x"}},
	}))
	for _, v := range []string{"gone", "near"} {
		if tag := optionTagFor(out, v); !strings.Contains(tag, "selected") || !strings.Contains(out, ">"+v+"<") {
			t.Errorf("the unlisted %q is not kept and chosen (%q):\n%s", v, tag, out)
		}
	}
}
