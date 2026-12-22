package devcmd

import (
	"os/exec"
	"path/filepath"
	"strings"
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
	t.Setenv("GOFLAGS", "")
	if links() {
		t.Error("a plain build of framework links the contract analyzers")
	}
	if !links(devTagsFlag()) {
		t.Errorf("a %s build of framework does not link the contract analyzers", devTagsFlag())
	}
}

// A -tags argument replaces the one in GOFLAGS, so an app that builds
// with tags of its own would lose them under the dev loop.
func TestDevBuildKeepsTheTagsInGoflags(t *testing.T) {
	for goflags, want := range map[string]string{
		"":                                 "-tags=gofastr_dev",
		"-mod=mod":                         "-tags=gofastr_dev",
		"-tags=":                           "-tags=gofastr_dev",
		"-tags=fts5":                       "-tags=fts5,gofastr_dev",
		"-mod=mod --tags=fts5,json1":       "-tags=fts5,json1,gofastr_dev",
		"-tags=old -tags=new":              "-tags=new,gofastr_dev",
		`'-tags=fts5' "-ldflags=-s -w"`:    "-tags=fts5,gofastr_dev",
		`"-ldflags=-X=main.v=1" -trimpath`: "-tags=gofastr_dev",
	} {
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
	t.Setenv("GOFLAGS", "-tags=mine")
	build := BuildCommand(filepath.Join(t.TempDir(), "app"), ".")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Errorf("the dev build dropped a tag: %v\n%s", err, out)
	}
}
