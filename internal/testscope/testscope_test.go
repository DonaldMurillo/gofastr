package testscope

import (
	"slices"
	"testing"
)

func TestAllIsOnlyOne(t *testing.T) {
	for value, want := range map[string]bool{"1": true, "": false, "0": false, "true": false} {
		t.Setenv(AllEnv, value)
		if got := All(); got != want {
			t.Errorf("All() with %q = %v, want %v", value, got, want)
		}
	}
}

func TestChangedSkipsBlankLines(t *testing.T) {
	t.Setenv(ChangedEnv, "")
	if got := slices.Collect(Changed()); got != nil {
		t.Errorf("Changed() with nothing set = %q", got)
	}
	t.Setenv(ChangedEnv, "a.go\n\ndir/b c.go\n")
	if got, want := slices.Collect(Changed()), []string{"a.go", "dir/b c.go"}; !slices.Equal(got, want) {
		t.Errorf("Changed() = %q, want %q", got, want)
	}
	for range Changed() {
		break
	}
}
