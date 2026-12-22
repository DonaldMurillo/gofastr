package embedcheck

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCheckAllDefaultsToEveryPackage(t *testing.T) {
	t.Chdir(testdataDir(t))
	findings, _, _, _ := CheckAll()
	for _, f := range findings {
		if f.Surface == "bad" {
			return
		}
	}
	t.Fatalf("CheckAll with no pattern did not scan ./...: %+v", findings)
}

func TestCheckAllChecksEachPackageOnce(t *testing.T) {
	t.Chdir(testdataDir(t))
	findings, _, _, err := CheckAll("./src/bad", "./src/bad")
	if err != nil || len(findings) != 1 {
		t.Fatalf("findings=%+v err=%v; want the one finding once", findings, err)
	}
}

func TestCheckSkipsTestFiles(t *testing.T) {
	t.Chdir(testdataDir(t))
	findings, _, err := Check("./src/testonly")
	if err != nil || len(findings) != 0 {
		t.Fatalf("a surface declared in a _test.go file was checked: findings=%+v err=%v", findings, err)
	}
}

// TestCheckAllLoadsSourceOnce counts the loads with a go command that notes
// each call. One load for each pattern takes 500 MB more for every package.
func TestCheckAllLoadsSourceOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the counting go command is a shell script")
	}
	real, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"$@\" >> '" + calls + "'\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(filepath.ListSeparator)+os.Getenv("PATH"))
	t.Chdir(testdataDir(t))
	findings, _, _, err := CheckAll("./src/testonly", "./src/bad", "./src/bad/...")
	if err != nil || len(findings) != 1 {
		t.Fatalf("findings=%+v err=%v; want the one finding once", findings, err)
	}
	seen, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(seen), "-deps=true"); n != 1 {
		t.Errorf("%d loads of the packages with their dependencies, want 1:\n%s", n, seen)
	}
}
