package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
)

// RadioGroup and CheckboxGroup map every config field the same way through
// toggleGroupConfig: given the same fields they differ only in input type.
func TestRadioAndCheckboxGroupsMapEveryField(t *testing.T) {
	extra := html.Attrs{"data-x": "1", "role": "dropped"}
	radio := string(RadioGroup(RadioGroupConfig{
		Name: "n", Legend: "L", Help: "h", Error: "e", Required: true, ID: "g", Class: "c", ExtraAttrs: extra,
		Options: []RadioGroupOption{{Value: "a", Label: "A", Checked: true}, {Value: "b", Label: "B", Disabled: true}},
	}))
	check := string(CheckboxGroup(CheckboxGroupConfig{
		Name: "n", Legend: "L", Help: "h", Error: "e", Required: true, ID: "g", Class: "c", ExtraAttrs: extra,
		Options: []CheckboxGroupOption{{Value: "a", Label: "A", Checked: true}, {Value: "b", Label: "B", Disabled: true}},
	}))
	if got := strings.ReplaceAll(check, "checkbox", "radio"); got != radio {
		t.Fatalf("the groups differ beyond the input type:\nradio    %s\ncheckbox %s", radio, check)
	}
	for _, want := range []string{`id="g"`, ` c`, `data-x="1"`, `>L<`, `>e<`, `value="b"`, `disabled`, `checked`, `required`} {
		if !strings.Contains(radio, want) {
			t.Errorf("RadioGroup lacks %q:\n%s", want, radio)
		}
	}
	if strings.Contains(radio, "dropped") {
		t.Errorf("ExtraAttrs role reached the fieldset:\n%s", radio)
	}
}
