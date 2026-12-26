package appgen

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework"
	fwentity "github.com/DonaldMurillo/gofastr/framework/entity"
)

// softDeleteOnlyAppSpec is the edge case for import flags: an entity with
// soft_delete, no screens, no nav, no marketing. Before the ConfirmAction
// removal, appSpecHasSoftDelete alone forced the ui + widget imports into
// app.go (for the now-dead ConfirmAction mount). After removal those imports
// must NOT be emitted for this shape, or the generated package fails to build
// with "imported and not used".
func softDeleteOnlyAppSpec() appspec.AppSpec {
	return appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"},
		Entities: []framework.EntityDeclaration{{
			Name:  "posts",
			Scope: &fwentity.ScopeDeclaration{SoftDelete: true},
			Fields: []framework.FieldDeclaration{
				{Name: "title", Type: "string"},
			},
		}},
	}
}

// The dead ui.ConfirmAction mount (trigger discarded, RPCPath wrong on three
// axes, nothing referencing it) must not be emitted. The entityui record
// page ships the working delete.
func TestSoftDeleteAppOmitsDeadConfirmAction(t *testing.T) {
	t.Parallel()
	app := RenderAppSpecApp(softDeleteOnlyAppSpec())
	if strings.Contains(app, "ConfirmAction") {
		t.Errorf("generated app.go still emits the dead ConfirmAction widget mount:\n%s", app)
	}
	if strings.Contains(app, "delete-") {
		t.Errorf("generated app.go still emits a delete-* ConfirmAction name:\n%s", app)
	}
}

// The minimal soft-delete-only shape must still render a compiling app.go: the
// ui/widget imports must be absent (nothing uses them), not merely unreferenced.
func TestSoftDeleteOnlyAppCompiles(t *testing.T) {
	t.Parallel()
	clitest.VariantBuild(t)
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	if err != nil {
		t.Fatalf("repoGoVersion: %v", err)
	}
	goMod := "module example.com/demo\n\ngo " + goVersion + "\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\n\nreplace github.com/DonaldMurillo/gofastr => " + repoRoot + "\n"
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), goMod)
	if err := clitest.CopyGoSum(repoRoot, dir); err != nil {
		t.Fatalf("copy go.sum: %v", err)
	}
	bp := softDeleteOnlyAppSpec()
	bp.App.OutputDir = "gen"
	files, err := RenderAppSpecFiles(bp)
	if err != nil {
		t.Fatalf("renderAppSpecFiles: %v", err)
	}
	for _, file := range files {
		full := filepath.Join(dir, "gen", file.Name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(file.Content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "build", "-mod=mod", "./gen/entities", "./gen")
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("minimal soft-delete app did not build: %v\n%s", err, output)
	}
}
