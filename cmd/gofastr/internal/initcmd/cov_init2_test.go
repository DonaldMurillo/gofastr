package initcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func TestRunInitPostgresWithEntities(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.CovT_capStdout(t, func() { RunInit([]string{"pg", "--db=postgres"}) })
	main, err := os.ReadFile(filepath.Join(dir, "pg", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(main), "postgres") && !strings.Contains(string(main), "pq") && !strings.Contains(string(main), "pgx") {
		t.Fatalf("postgres main.go should reference a pg driver:\n%s", main[:200])
	}
}

// The write* helpers osExit when their target directory does not exist.
// Pointing name at a missing path exercises the write-failure branch.
func covT_missingDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "does", "not", "exist")
}

func TestWriteMainGoWriteFailureExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { writeMainGo(covT_missingDir(t), "app", "m", templateFullstack, "sqlite", "file:x.db") })
	})
	if code != 1 {
		t.Fatalf("want 1 got %d", code)
	}
}

func TestWriteIsolationConfigWriteFailureExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { writeSettingsFile(covT_missingDir(t), "sqlite") })
	})
	if code != 1 {
		t.Fatalf("want 1 got %d", code)
	}
}

func TestWriteScreensGoWriteFailureExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { writeScreensGo(covT_missingDir(t), "app", templateMinimal) })
	})
	if code != 1 {
		t.Fatalf("want 1 got %d", code)
	}
}

func TestWriteDesignMDWriteFailure(t *testing.T) {
	if err := writeDesignMD(covT_missingDir(t)); err == nil {
		t.Fatal("writeDesignMD should fail when the target directory is missing")
	}
}

func TestWriteEntitiesGoWriteFailureExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { writeEntitiesGo(covT_missingDir(t)) })
	})
	if code != 1 {
		t.Fatalf("want 1 got %d", code)
	}
}

func TestWriteScreensGoNoEntityVsEntity(t *testing.T) {
	// Every template that has screens writes a flat screens.go; only
	// fullstack carries the entity hint.
	dirs := map[initTemplate]string{}
	for _, tmpl := range []initTemplate{templateMinimal, templateUI, templateFullstack} {
		dirs[tmpl] = t.TempDir()
		clitest.CovT_capStdout(t, func() { writeScreensGo(dirs[tmpl], "app", tmpl) })
	}

	// The entity hint is prose. It must land in the Section description,
	// never inside the shell CodeBlock; a sentence concatenated onto a
	// command renders as a nonsense line a new user may copy-paste.
	for tmpl, dir := range dirs {
		src := clitest.ReadFile(t, dir, "screens.go")
		if !strings.Contains(src, `Code:     "gofastr docs get-started\ngofastr new component\ngofastr verify",`) {
			t.Errorf("%s: generated CodeBlock must contain shell commands only:\n%s", tmpl, src)
		}
		hasHint := strings.Contains(src, "entities/entities.go") && strings.Contains(src, "/posts")
		if hasHint != (tmpl == templateFullstack) {
			t.Errorf("%s: entity hint present = %v, want it only in fullstack:\n%s", tmpl, hasHint, src)
		}
	}
}
