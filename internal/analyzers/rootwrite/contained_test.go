package rootwrite_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/rootwrite"
	fixturei "github.com/DonaldMurillo/gofastr/internal/analyzers/rootwrite/testdata/src/i"
	fixture "github.com/DonaldMurillo/gofastr/internal/analyzers/rootwrite/testdata/src/k"
	"golang.org/x/tools/go/analysis/analysistest"
)

// The quiet postures in fixture k must confine for real: a link inside
// the root that points outside is refused, and the outside file keeps
// its bytes (#665).
func TestQuietPosturesRefuseOutsideLink(t *testing.T) {
	for name, write := range map[string]func(string, string, []byte) error{
		"Contained": fixture.Contained,
		"ViaRoot":   fixture.ViaRoot,
	} {
		t.Run(name, func(t *testing.T) {
			base, outside := t.TempDir(), t.TempDir()
			victim := filepath.Join(outside, "file")
			if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(base, "link")); err != nil {
				t.Fatal(err)
			}
			if err := write(base, "link/file", []byte("pwned")); err == nil {
				t.Fatal("wrote through a link that leaves the root")
			}
			if got, _ := os.ReadFile(victim); string(got) != "keep" {
				t.Fatalf("outside file = %q", got)
			}
		})
	}
}

func TestContainedWritesInsideRoot(t *testing.T) {
	base := t.TempDir()
	p := filepath.Join(base, "file")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fixture.Contained(base, "file", []byte("ok")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); string(got) != "ok" {
		t.Fatalf("file = %q", got)
	}
}

func TestJobDirSafeCreatesMissingLeaf(t *testing.T) {
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "jobs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := fixturei.JobDirSafe(base, "new-job"); err != nil {
		t.Fatalf("create missing leaf: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "jobs", "new-job")); err != nil {
		t.Fatal(err)
	}
	if err := fixturei.JobDirSafe(base, "new-job"); !os.IsExist(err) {
		t.Fatalf("existing leaf: %v", err)
	}
}

func TestJobDirSafeRefusesOutsideParent(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(base, "jobs")); err != nil {
		t.Fatal(err)
	}
	if err := fixturei.JobDirSafe(base, "new-job"); err == nil {
		t.Fatal("accepted escaping parent")
	}
	if _, err := os.Stat(filepath.Join(outside, "new-job")); !os.IsNotExist(err) {
		t.Fatalf("created outside leaf: %v", err)
	}
}

func TestRootWrite(t *testing.T) {
	// The O_NOFOLLOW fixture targets Unix; run every case on all hosts.
	t.Setenv("GOOS", "linux")
	t.Setenv("CGO_ENABLED", "0")
	analysistest.Run(t, analysistest.TestData(), rootwrite.Analyzer, "a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k")
}

// TestRootWriteLstatMustDominateTheSink: an Lstat+ModeSymlink check of
// the leaf after the write, or in a branch the write does not take,
// does not confine it.
func TestRootWriteLstatMustDominateTheSink(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), rootwrite.Analyzer, "lstatorder")
}

func TestStageViaRootConfinesToBase(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "stage", "user"), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := fixturei.StageViaRoot(base, "user")
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	if err := os.Symlink(outside, filepath.Join(base, "stage", "escape")); err != nil {
		t.Fatal(err)
	}
	traversal, err := filepath.Rel(filepath.Join(base, "stage"), outside)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"escape", traversal} {
		file, err := fixturei.StageViaRoot(base, name)
		if err == nil {
			file.Close()
			t.Errorf("accepted outside stage %q", name)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "run-1")); !os.IsNotExist(err) {
		t.Fatalf("created outside file: %v", err)
	}
}
