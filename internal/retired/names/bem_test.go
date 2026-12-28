package names

import (
	"slices"
	"testing"
)

func TestClassMatchesOnlyBEMForms(t *testing.T) {
	for token, want := range map[string]bool{
		"ui-card": true, "ui-card--lg": true, "ui-card__title": true,
		"ui-cards": false, "ui-card-x": false, "ui-car": false, "xui-card": false,
	} {
		if got := ClassMatches(token, "ui-card"); got != want {
			t.Errorf("ClassMatches(%q, ui-card) = %v, want %v", token, got, want)
		}
	}
}

// Keep returns exactly what the runtime set reads, in order: the kit's
// namespaces only, the first note naming a name, attribute names folded
// (a prefix entry included), and nothing of an unknown kind. The table
// generator writes this list.
func TestKeep(t *testing.T) {
	button := &Note{Version: "v9.0.0", Change: "the ui-button class is gone"}
	form := &Note{Version: "v9.1.0", Change: "the ui-form family is renamed"}
	generic := &Note{Version: "v9.1.0", Change: "the kit stopped emitting two generic names"}
	in := []Entry{
		{Kind: "class", Name: "ui-button", Note: button},
		{Kind: "attr", Name: "data-fui-signal", Note: button},
		{Kind: "attr", Name: "data-fui-toggle-", Note: button},
		{Kind: "class", Name: "ui-hero", Note: button},
		{Kind: "class", Name: "ui-form", Note: form},
		{Kind: "class", Name: "ui-button", Note: form},
		{Kind: "attr", Name: "DATA-FUI-TOGGLE-", Note: form},
		{Kind: "class", Name: "card", Note: generic},
		{Kind: "class", Name: "fui-old", Note: generic},
		{Kind: "class", Name: "cui-pos-center", Note: generic},
		{Kind: "attr", Name: "data-placeholder", Note: generic},
		{Kind: "attr", Name: "data-when-name", Note: generic},
		{Kind: "attr", Name: "Data-Hui-Old", Note: generic},
		{Kind: "attr", Name: "data-cui-old", Note: generic},
		{Kind: "attr", Name: "DATA-FUI-SIGNAL", Note: generic},
		{Kind: "selector", Name: "ui-anything", Note: generic},
	}
	var got []string
	for _, e := range Keep(in) {
		got = append(got, e.Note.Version+" "+e.Kind+" "+e.Name)
	}
	want := []string{
		"v9.0.0 class ui-button", "v9.0.0 attr data-fui-signal", "v9.0.0 attr data-fui-toggle-",
		"v9.0.0 class ui-hero", "v9.1.0 class ui-form", "v9.1.0 class fui-old",
		"v9.1.0 class cui-pos-center", "v9.1.0 attr Data-Hui-Old", "v9.1.0 attr data-cui-old",
	}
	if !slices.Equal(got, want) {
		t.Errorf("Keep() =\n%q\nwant\n%q", got, want)
	}
	if again := Keep(Keep(in)); !slices.Equal(again, Keep(in)) {
		t.Errorf("Keep is not idempotent: %v", again)
	}
}

func TestKeepFoldsOnlyASCIIAttributeCase(t *testing.T) {
	entries := []Entry{
		{Kind: "attr", Name: "data-fui-toast-stacK"},
		{Kind: "attr", Name: "DATA-FUI-TOAST-STACK"},
		{Kind: "attr", Name: "data-fui-toast-stack"},
	}
	if got := Keep(entries); !slices.Equal(got, entries[:2]) {
		t.Errorf("Keep() = %v, want %v", got, entries[:2])
	}
}
