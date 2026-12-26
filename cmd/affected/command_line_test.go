package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/treetest"
)

func TestLongPackageListIsSpelledAsDirectories(t *testing.T) {
	root := newRepo(t)
	pkgs, _, err := selectPackages(options{root: root, all: true, format: "import"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, cwd string
		limit     int
		want      []string
	}{
		{"no limit", "", 0, []string{"example.com/m/a", "example.com/m/b"}},
		{"fits", "", 1000, []string{"example.com/m/a", "example.com/m/b"}},
		{"too long", "", 40, []string{"./a", "./b"}},
		{"too long, below the root", "b", 40, []string{".", "./../a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(filepath.Join(root, tc.cwd))
			o := options{root: root, format: "import"}
			got, err := commandPackages(o, pkgs[:2], []string{"go", "vet", "-tags", "x"}, tc.limit)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("commandPackages = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWrappedCommandTakesALongPackageList(t *testing.T) {
	bin := buildAffected(t)
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	root := t.TempDir()
	git(t, root, "init", "-q")
	files := map[string]string{"go.mod": "module example.com/" + strings.Repeat("x", 900) + "\n\ngo 1.22\n"}
	for i := range 40 {
		files[fmt.Sprintf("p%02d/p.go", i)] = "package p\n"
	}
	treetest.Write(t, root, files)

	list, code := affectedIn(t, bin, root, nil, "-all")
	if code != 0 || len(list) < 32768 {
		t.Fatalf("exit status %d and a list of %d bytes, want 0 and more than Windows accepts", code, len(list))
	}
	want := strings.Fields(list)
	for _, dir := range []string{root, filepath.Join(root, "p00")} {
		out, code := affectedIn(t, bin, dir, nil, "-all", "--", "go", "list")
		if code != 0 {
			t.Fatalf("from %s: exit status %d, want 0", dir, code)
		}
		got := strings.Fields(out)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("from %s: the command got %d packages, want %d", dir, len(got), len(want))
		}
	}
}
