package scantest

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/upgrade"
)

func TestKitStubResolvesUses(t *testing.T) {
	kit := map[string]string{"framework/ui/ui.go": "package ui\n\nfunc SiteHeader() string { return \"\" }\n"}
	app := App(t, map[string]string{
		"main.go": "package main\n\nimport \"github.com/DonaldMurillo/gofastr/framework/ui\"\n\nfunc main() { _ = ui.SiteHeader() }\n",
	}, Options{Kit: kit})
	n := &upgrade.Note{Find: upgrade.Find{Uses: []upgrade.Symbol{{Pkg: upgrade.ModulePath + "/framework/ui", Name: "SiteHeader"}}}}
	res := Run(t, app, []*upgrade.Note{n}, upgrade.MarkerSinks{})
	if !res.TypeChecked {
		t.Fatalf("app did not type-check against the stub: %v", res.Unexplained)
	}
	want := []string{"main.go:5:22 " + upgrade.ModulePath + "/framework/ui.SiteHeader"}
	if got := Hits(res, n); !slices.Equal(got, want) {
		t.Fatalf("hits = %v, want %v", got, want)
	}
}

func TestStringsNeedNoKit(t *testing.T) {
	app := App(t, map[string]string{"main.go": "package main\n\nvar c = \"ui-shell\"\n\nfunc main() { _ = c }\n"}, Options{})
	n := &upgrade.Note{Find: upgrade.Find{Strings: upgrade.StringMatch{Classes: []string{"ui-shell"}}}}
	res := Run(t, app, []*upgrade.Note{n}, upgrade.MarkerSinks{})
	if got := Hits(res, n); len(got) != 1 {
		t.Fatalf("hits = %v, want one", got)
	}
}

func TestOnlyKeepsNamedKinds(t *testing.T) {
	n := &upgrade.Note{Find: upgrade.Find{
		Uses:    []upgrade.Symbol{{Pkg: "p", Name: "N"}},
		Strings: upgrade.StringMatch{Classes: []string{"x"}},
	}}
	got := Only(n, "strings")
	if len(got.Find.Uses) != 0 || len(got.Find.Strings.Classes) != 1 || len(n.Find.Uses) != 1 {
		t.Fatalf("Only = %+v (original %+v), want strings kept, uses dropped, original intact", got.Find, n.Find)
	}
}

// The scan shows the settings the go command ran with: a go.work naming a
// missing module fails the load unless GOWORK=off, lib resolves through its
// replace only under -mod=mod, and fetch's module, which only the file proxy
// below serves, stays unresolved only under GOPROXY=off.
func TestRunIsHermetic(t *testing.T) {
	proxy := t.TempDir()
	const mod = "example.com/served"
	writeProxyModule(t, proxy, mod)
	t.Setenv("GOPROXY", "file://"+filepath.ToSlash(proxy))
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOMODCACHE", t.TempDir())
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOWORK", "")
	app := App(t, map[string]string{
		"go.mod":         "module example.com/app\n\ngo 1.27.0\n\nreplace example.com/lib => ./lib\n",
		"go.work":        "go 1.27.0\n\nuse (\n\t.\n\t./absent\n)\n",
		"main.go":        "package main\n\nimport \"example.com/lib\"\n\nfunc main() { lib.F() }\n",
		"lib/go.mod":     "module example.com/lib\n\ngo 1.27.0\n",
		"lib/lib.go":     "package lib\n\nfunc F() {}\n",
		"fetch/fetch.go": "package fetch\n\nimport _ \"" + mod + "\"\n",
	}, Options{})
	res := Run(t, app, nil, upgrade.MarkerSinks{})
	if want := []string{"example.com/app/fetch"}; !slices.Equal(res.Broken, want) {
		t.Errorf("Broken = %v, want %v", res.Broken, want)
	}
	for key, want := range map[string]string{"GOPROXY": "off", "GOFLAGS": "-mod=mod", "GOWORK": "off"} {
		if got := os.Getenv(key); got != want {
			t.Errorf("%s = %q after the scan, want %q for the rest of the test", key, got, want)
		}
	}
}

// writeProxyModule lays out mod at v0.1.0 in a GOPROXY file tree.
func writeProxyModule(t *testing.T, proxy, mod string) {
	t.Helper()
	dir := filepath.Join(proxy, filepath.FromSlash(mod), "@v")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gomod := "module " + mod + "\n\ngo 1.27.0\n"
	var zipped bytes.Buffer
	zw := zip.NewWriter(&zipped)
	for name, src := range map[string]string{"go.mod": gomod, "served.go": "package served\n"} {
		w, err := zw.Create(mod + "@v0.1.0/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(src)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"list":        []byte("v0.1.0\n"),
		"v0.1.0.info": []byte(`{"Version":"v0.1.0"}`),
		"v0.1.0.mod":  []byte(gomod),
		"v0.1.0.zip":  zipped.Bytes(),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

type fatalTB struct {
	testing.TB
	msg string
}

func (f *fatalTB) Helper()                      {}
func (f *fatalTB) Fatal(args ...any)            { f.msg = fmt.Sprint(args...); panic(f) }
func (f *fatalTB) Fatalf(s string, args ...any) { f.msg = fmt.Sprintf(s, args...); panic(f) }

func TestAppRefusesPathsOutsideTheModule(t *testing.T) {
	tb := &fatalTB{TB: t}
	var dir string
	func() {
		defer func() {
			if r := recover(); r != nil && r != tb {
				panic(r)
			}
		}()
		dir = App(tb, map[string]string{"../escaped.go": "package x\n"}, Options{})
	}()
	if tb.msg == "" {
		t.Fatalf("App wrote ../escaped.go outside the module (returned %s)", dir)
	}
}

func TestRegistryParsesOnce(t *testing.T) {
	reg := Registry(t)
	if len(reg.Releases) == 0 {
		t.Fatal("shared registry has no releases")
	}
	if Registry(t) != reg {
		t.Fatal("Registry parsed the embedded registry twice")
	}
}
