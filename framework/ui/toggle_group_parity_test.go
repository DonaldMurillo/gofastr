package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
)

// RadioGroup and CheckboxGroup map every config field the same way through
// toggleGroupConfig: given the same fields they differ only in input type.
func TestRadioAndCheckboxGroupsMapEveryField(t *testing.T) {
	t.Parallel()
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
	if !classTokenPresent(radio, "c") {
		t.Errorf("RadioGroup lacks its Class token c:\n%s", radio)
	}
	for _, want := range []string{`id="g"`, `data-x="1"`, `>L<`, `>e<`, `value="b"`, `disabled`, `checked`, `required`} {
		if !strings.Contains(radio, want) {
			t.Errorf("RadioGroup lacks %q:\n%s", want, radio)
		}
	}
	// Help shows only without an Error, so it gets a render of its own.
	radioHelp := string(RadioGroup(RadioGroupConfig{Name: "n", Legend: "L", Help: "h", ID: "g", Options: []RadioGroupOption{{Value: "a", Label: "A"}}}))
	checkHelp := string(CheckboxGroup(CheckboxGroupConfig{Name: "n", Legend: "L", Help: "h", ID: "g", Options: []CheckboxGroupOption{{Value: "a", Label: "A"}}}))
	if !strings.Contains(radioHelp, ">h<") || strings.ReplaceAll(checkHelp, "checkbox", "radio") != radioHelp {
		t.Errorf("Help is not mapped alike, or not drawn:\nradio    %s\ncheckbox %s", radioHelp, checkHelp)
	}
	if strings.Contains(radio, "dropped") {
		t.Errorf("ExtraAttrs role reached the fieldset:\n%s", radio)
	}
}
