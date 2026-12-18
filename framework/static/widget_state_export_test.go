package static

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// The catalog names a statePath for every widget with signals; the
// export wrote no file there, so opening such a widget on a static
// host fetched a 404.
func TestExportWritesWidgetStateFile(t *testing.T) {
	widget.IsolateForTest(t)
	a := coreapp.NewApp("SSGWidgetState")
	a.Register("/", &homeScreen{}, nil)
	host := uihost.New(a)
	live := router.New()
	n := widget.SignalFunc(func() (any, error) { return 3, nil })
	open := widget.New("ssg-state-open").Hidden().Slot("body", homeScreen{}).Signal("n", n).Build()
	widget.Mount(live, &open)
	gated := widget.New("ssg-state-gated").Hidden().Slot("body", homeScreen{}).Signal("n", n).Build()
	gated.RequireSession = true
	widget.Mount(live, &gated)

	out := t.TempDir()
	if _, err := (&Builder{Host: host, OutDir: out, BasePath: "/site"}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	state, err := os.ReadFile(filepath.Join(out, "core-ui/widget/ssg-state-open/state"))
	if err != nil {
		t.Fatalf("anonymous widget's state file missing: %v", err)
	}
	if strings.TrimSpace(string(state)) != `{"n":3}` {
		t.Errorf("state = %s; want {\"n\":3}", state)
	}
	if _, err := os.Stat(filepath.Join(out, "core-ui/widget/ssg-state-gated/state")); err == nil {
		t.Error("a gated widget's state shipped in the public export")
	}
	cat, err := os.ReadFile(filepath.Join(out, "__gofastr", "widgets.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cat), `"statePath":"/site/core-ui/widget/ssg-state-open/state"`) {
		t.Errorf("catalog statePath does not name the written file:\n%s", cat)
	}
}
