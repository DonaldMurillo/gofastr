package names

import "testing"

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
