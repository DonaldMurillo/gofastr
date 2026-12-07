package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

func TestParseZeroContextDiffKeepsNewSideLines(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/a/a.go b/a/a.go",
		"--- a/a/a.go",
		"+++ b/a/a.go",
		"@@ -10,2 +12,3 @@ func f() {",
		"@@ -40 +44 @@",
		"diff --git a/a/gone.go b/a/gone.go",
		"--- a/a/gone.go",
		"+++ /dev/null",
		"@@ -1,3 +0,0 @@",
		"diff --git a/a/cut.go b/a/cut.go",
		"--- a/a/cut.go",
		"+++ b/a/cut.go",
		"@@ -7,2 +6,0 @@",
		"diff --git a/b/new.go b/b/new.go",
		"--- /dev/null",
		"+++ b/b/new.go",
		"@@ -0,0 +1,2 @@",
	}, "\n")
	got := parseZeroContextDiff([]byte(diff))
	want := map[string][]int{"a/a.go": {12, 13, 14, 44}, "a/cut.go": {}, "b/new.go": {1, 2}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseZeroContextDiff = %v, want %v", got, want)
	}
}

const proveRegistry = "primitive: x\nsummary: Does x.\ncode:\n  - a/\ninvariants:\n  - id: picks\n    rule: Pick answers by band.\n    enforced_by:\n      - test: a.TestPick\n      - test: b.TestFar\n"

const proveSource = "package a\n\nfunc Pick(v int) int {\n\tif v > 10 {\n\t\treturn 2\n\t}\n\tif v < -10 &&\n\t\tv != -99 {\n\t\treturn 1\n\t}\n\treturn 0\n}\n"

func TestProvePlanPicksTheChangedGuardsAndTheirNamedTests(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"go.mod":                     "module example.test/m\n",
		"a/a.go":                     proveSource,
		"a/a_test.go":                "package a\n\nfunc helper(v int) bool {\n\tif v > 0 {\n\t\treturn true\n\t}\n\treturn false\n}\n",
		"a/testdata/x.go":            proveSource,
		"a/inner/go.mod":             "module example.test/inner\n",
		"a/inner/i.go":               strings.Replace(proveSource, "package a", "package inner", 1),
		"c/c.go":                     strings.Replace(proveSource, "package a", "package c", 1),
		"primitives/x/primitive.yml": proveRegistry,
	})
	c, findings, err := primitives.Load(root)
	if err != nil || len(findings) > 0 {
		t.Fatalf("load: %v %v", err, findings)
	}
	defer c.Close()
	got, err := provePlan(c, map[string][]int{
		"a/a.go":          {8},
		"a/a_test.go":     nil,
		"a/testdata/x.go": nil,
		"a/inner/i.go":    nil,
		"c/c.go":          {2, 3},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []proveTarget{{File: "a/a.go", Lines: []int{7}, Guards: 1, Tests: []string{"TestPick"}, Elsewhere: []string{"b.TestFar"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("plan for an edit to a condition's second line = %+v, want %+v", got, want)
	}
	got, err = provePlan(c, map[string][]int{"a/a.go": nil, "c/c.go": {4}})
	if err != nil {
		t.Fatal(err)
	}
	want = []proveTarget{
		{File: "a/a.go", Lines: []int{4, 7}, Guards: 2, Tests: []string{"TestPick"}, Elsewhere: []string{"b.TestFar"}},
		{File: "c/c.go", Lines: []int{4}, Guards: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("plan for a new file and an unowned one = %+v, want %+v", got, want)
	}
}

func TestProveRefusesAGuardNoNamedTestCanReach(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"go.mod":                     "module example.test/m\n",
		"a/a.go":                     "package a\n",
		"c/c.go":                     "package c\n",
		"primitives/x/primitive.yml": proveRegistry,
	})
	if err := os.WriteFile(filepath.Join(root, "c/c.go"), []byte(strings.Replace(proveSource, "package a", "package c", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	called := false
	defer func(old func(string, proveTarget, io.Writer, io.Writer) error) { runMutate = old }(runMutate)
	runMutate = func(string, proveTarget, io.Writer, io.Writer) error { called = true; return nil }
	var stdout, stderr bytes.Buffer
	code := run(root, []string{"prove", "--base", "HEAD"}, strings.NewReader(""), &stdout, &stderr)
	if code != 1 || called || !strings.Contains(stdout.String(), "UNPROVEN  no test the registry names for this file runs in ./c/") {
		t.Fatalf("prove over an unowned guard: exit %d, mutate called %v\n%s%s", code, called, stdout.String(), stderr.String())
	}
}

func TestProveReportsTheGuardItsNamedTestsMiss(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "mutate")
	if out, err := exec.Command("go", "build", "-o", bin, "../mutate").CombinedOutput(); err != nil {
		t.Fatalf("build mutate: %v\n%s", err, out)
	}
	defer func(old []string) { mutateCommand = old }(mutateCommand)
	mutateCommand = []string{bin}
	t.Setenv("GOWORK", "off")
	root := fixtureRepo(t, map[string]string{
		"go.mod":                     "module example.test/m\n\ngo 1.21\n",
		"a/a.go":                     "package a\n",
		"a/a_test.go":                "package a\n\nimport \"testing\"\n\nfunc TestPick(t *testing.T) {\n\tif Pick(11) != 2 || Pick(0) != 0 {\n\t\tt.Fatal(\"wrong band\")\n\t}\n}\n",
		"primitives/x/primitive.yml": proveRegistry,
	})
	start := strings.TrimSpace(gitOut(t, root, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(root, "a/a.go"), []byte(proveSource), 0o600); err != nil {
		t.Fatal(err)
	}
	gitOut(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-am", "add Pick")
	var stdout, stderr bytes.Buffer
	code := run(root, []string{"prove", "--base", start}, strings.NewReader(""), &stdout, &stderr)
	out := stdout.String()
	if code != 1 || !strings.Contains(out, "SURVIVED  a.go:7 never") || strings.Contains(out, "a.go:4") ||
		!strings.Contains(out, "0 proven, 1 with a guard no named test catches") {
		t.Fatalf("prove over a committed change: exit %d\n%s%s", code, out, stderr.String())
	}
}

func gitOut(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}
