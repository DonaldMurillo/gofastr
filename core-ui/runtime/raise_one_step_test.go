//gofastr:test-reads /framework/headless/
package runtime

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var ownRaiseStep = regexp.MustCompile(`catch\s*\(\w*\)\s*\{[^}]*removeAttribute\(\s*'popover'\s*\)`)

// TestRaiseIsTheOneManualPopoverStep keeps the kernel's _raise the only
// show-as-manual-popover-or-drop-the-attribute step in the runtime and the
// headless modules, and every module that raises one calling it.
func TestRaiseIsTheOneManualPopoverStep(t *testing.T) {
	callers := map[string]bool{
		filepath.Join("src", "popover.js"):                                  true,
		filepath.Join("..", "..", "framework", "headless", "feedback.js"):   true,
		filepath.Join("..", "..", "framework", "headless", "disclosure.js"): true,
	}
	kernel := filepath.Join("frag", "kernel.js")
	var files []string
	for _, dir := range []string{"frag", "src", filepath.Join("..", "..", "framework", "headless")} {
		m, err := filepath.Glob(filepath.Join(dir, "*.js"))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		switch {
		case f == kernel:
			if !strings.Contains(src, "_raise(el) {") || !ownRaiseStep.MatchString(src) {
				t.Errorf("%s no longer defines _raise with its refusal drop", f)
			}
		case ownRaiseStep.MatchString(src):
			t.Errorf("%s raises a manual popover with its own refusal drop; call NS._raise", f)
		}
		if callers[f] {
			delete(callers, f)
			if !strings.Contains(src, "NS._raise(") {
				t.Errorf("%s no longer calls NS._raise", f)
			}
		}
	}
	for f := range callers {
		t.Errorf("%s was not read", f)
	}
}
