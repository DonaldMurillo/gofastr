package runtime

import (
	"io/fs"
	"slices"
	"strings"
	"testing"
)

// TestReservedEmbeddedModuleNamesMatchesSrcFS ensures the static reservation
// list used at init stays identical to the .js files embedded under src/.
func TestReservedEmbeddedModuleNamesMatchesSrcFS(t *testing.T) {
	entries, err := fs.ReadDir(modulesFS, "src")
	if err != nil {
		t.Fatalf("read src/: %v", err)
	}
	var want []string
	for _, e := range entries {
		if n := e.Name(); strings.HasSuffix(n, ".js") {
			want = append(want, strings.TrimSuffix(n, ".js"))
		}
	}
	slices.Sort(want)
	got := slices.Clone(reservedEmbeddedModuleNames)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("reservedEmbeddedModuleNames = %v, want %v", got, want)
	}
}
