//gofastr:test-reads /framework/mcp_contracts_analyzers.go

package devcmd

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/treetest"
)

// framework guards its analyzers import with this tag, so the name here
// and the constraint there have to agree.
func TestDevTagLinksTheContractAnalyzers(t *testing.T) {
	const analyzers = "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	links := func(args ...string) bool {
		t.Helper()
		out, err := exec.Command("go", append(append([]string{"list", "-buildvcs=false", "-deps"}, args...),
			"github.com/DonaldMurillo/gofastr/framework")...).Output()
		if err != nil {
			t.Fatalf("go list %v: %v", args, err)
		}
		return strings.Contains(string(out), analyzers+"\n")
	}
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "")
	if links() {
		t.Error("a plain build of framework links the contract analyzers")
	}
	if !links(devTagsFlag()) {
		t.Errorf("a %s build of framework does not link the contract analyzers", devTagsFlag())
	}
}

// goflagsTags is GOFLAGS and the -tags argument a dev build then passes.
// devTagsFlag and scripts/dev-watch.sh each work it out.
var goflagsTags = map[string]string{
	"":                                 "-tags=gofastr_dev",
	"-mod=mod":                         "-tags=gofastr_dev",
	"-tags=":                           "-tags=gofastr_dev",
	"-tags=fts5":                       "-tags=fts5,gofastr_dev",
	"-mod=mod --tags=fts5,json1":       "-tags=fts5,json1,gofastr_dev",
	"-tags=old -tags=new":              "-tags=new,gofastr_dev",
	`'-tags=fts5' "-ldflags=-s -w"`:    "-tags=fts5,gofastr_dev",
	`"-ldflags=-X=main.v=1" -trimpath`: "-tags=gofastr_dev",
	// A quote inside a field is a plain character to go.
	`-ldflags=-X=main.v=O'Reilly -tags=fts5`:          "-tags=fts5,gofastr_dev",
	`-ldflags=-X=main.v=it's -tags=fts5 -gcflags=x's`: "-tags=fts5,gofastr_dev",
	// go build takes these spellings too, but not mixed with a comma.
	`"-tags=fts5 json1"`: "-tags=fts5,json1,gofastr_dev",
	`"-tags='a' 'b'"`:    "-tags=a,b,gofastr_dev",
	`-tags='a'`:          "-tags=a,gofastr_dev",
	`-tags=a "-ldflags=-X main.v=x -tags=zz"`: "-tags=a,gofastr_dev",
}

// A -tags argument replaces the one in GOFLAGS, so an app that builds
// with tags of its own would lose them under the dev loop.
func TestDevBuildKeepsTheTagsInGoflags(t *testing.T) {
	t.Setenv("GOENV", "off")
	for goflags, want := range goflagsTags {
		t.Setenv("GOFLAGS", goflags)
		if got := devTagsFlag(); got != want {
			t.Errorf("GOFLAGS=%s: %s, want %s", goflags, got, want)
		}
	}

	root := t.TempDir()
	treetest.Write(t, root, map[string]string{
		"go.mod":  "module example.com/tags\n\ngo 1.22\n",
		"main.go": "package main\n\nfunc main() { both() }\n",
		"both.go": "//go:build mine && gofastr_dev\n\npackage main\n\nfunc both() {}\n",
	})
	for _, goflags := range []string{"-tags=mine", `"-tags=other mine"`} {
		t.Setenv("GOFLAGS", goflags)
		build := BuildCommand(filepath.Join(t.TempDir(), "app"), ".")
		build.Dir = root
		if out, err := build.CombinedOutput(); err != nil {
			t.Errorf("GOFLAGS=%s: the dev build lost a tag: %v\n%s", goflags, err, out)
		}
	}
}

// go env -w saves flags in a file that only the go command reads.
func TestDevBuildKeepsTheTagsGoEnvSaved(t *testing.T) {
	saved := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(saved, []byte("GOFLAGS=-tags=fts5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOENV", saved)
	t.Setenv("GOFLAGS", "")
	if got, want := devTagsFlag(), "-tags=fts5,gofastr_dev"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

// A go.mod may name a toolchain that is not installed yet. The build
// downloads it under the heartbeat, where a signal stops it; reading
// GOFLAGS runs before both, so it must not start that download.
func TestReadingGoflagsDownloadsNoToolchain(t *testing.T) {
	var asked atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		http.Error(w, "no such toolchain", http.StatusNotFound)
	}))
	defer proxy.Close()
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{
		"go.mod": "module example.com/newer\n\ngo 1.22\n\ntoolchain go1.999.0\n",
	})
	t.Chdir(root)
	t.Setenv("GOENV", "off")
	t.Setenv("GOTOOLCHAIN", "auto")
	t.Setenv("GOPROXY", proxy.URL)
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "-tags=fts5")
	if got, want := devTagsFlag(), "-tags=fts5,gofastr_dev"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("reading GOFLAGS asked the module proxy %d times", n)
	}
}

// The watch follows the packages the dev build compiles, so a package
// imported only under the dev tag is watched as well.
func TestWatchListsWhatTheDevTagAdds(t *testing.T) {
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	treetest.Write(t, root, map[string]string{
		"go.mod":           "module example.com/watched\n\ngo 1.22\n",
		"main.go":          "package main\n\nfunc main() {}\n",
		"dev.go":           "//go:build gofastr_dev\n\npackage main\n\nimport _ \"example.com/watched/devonly\"\n",
		"devonly/tools.go": "package devonly\n",
	})
	dirs, err := listDeps(t.Context(), root, ".", os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "devonly"); !slices.Contains(dirs, want) {
		t.Errorf("the watch lists %v, without %s", dirs, want)
	}
}
