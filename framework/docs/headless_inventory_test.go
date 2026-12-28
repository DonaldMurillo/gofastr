package docs

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// ui-headless.md lists every headless primitive and every headless runtime
// module by name.
func TestHeadlessPageListsEveryPrimitiveAndModule(t *testing.T) {
	headless.EnsureRegistered()
	body, err := Get("ui-headless")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(body)
	for _, s := range headless.Specs() {
		if want := "[" + s.Name + "](/headless/" + strings.ToLower(s.Name) + ")"; !strings.Contains(doc, want) {
			t.Errorf("ui-headless.md does not list %s", want)
		}
	}
	for _, b := range registry.Behaviors() {
		if (b.Name == "headless" || strings.HasPrefix(b.Name, "headless-")) && !strings.Contains(doc, "`"+b.Name+"`") {
			t.Errorf("ui-headless.md does not list the runtime module `%s`", b.Name)
		}
	}
}
