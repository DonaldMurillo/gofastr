package appgen

import (
	"go/build"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// entitiesNamed is an app spec with one entity per name.
func entitiesNamed(names ...string) string {
	var spec strings.Builder
	spec.WriteString("app:\n  name: AddTest\n  module: example.com/addtest\nentities:\n")
	for _, name := range names {
		spec.WriteString("  - name: " + name + "\n    fields:\n      - name: title\n        type: string\n")
	}
	return spec.String()
}

// entityRegistrations counts the entities Go registers from dir/entities when it builds for goos/goarch.
func entityRegistrations(t *testing.T, dir, goos, goarch string) int {
	t.Helper()
	target := build.Default
	target.GOOS, target.GOARCH = goos, goarch
	pkg, err := target.ImportDir(filepath.Join(dir, "entities"), 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, file := range pkg.GoFiles {
		n += strings.Count(clitest.ReadFile(t, dir, "entities/"+file), "app.Entity(")
	}
	return n
}

// Go reads user_windows.go as Windows-only and notes_test.go as a test, so an
// entity in such a file is in the project and missing from the app.
func TestEveryEntityFileIsBuilt(t *testing.T) {
	names := []string{"posts", "windows", "user_windows", "maintenance_linux_amd64", "scores_arm", "notes_test", "MobileIos"}
	dir, _ := generateBaseProject(t, entitiesNamed(names...))
	for _, target := range [][2]string{{"linux", "amd64"}, {"windows", "arm64"}, {"plan9", "386"}} {
		if got := entityRegistrations(t, dir, target[0], target[1]); got != len(names) {
			t.Errorf("a %s/%s build registers %d of %d entities", target[0], target[1], got, len(names))
		}
	}
	for _, kept := range []string{"entities/posts.go", "entities/windows.go"} {
		if !clitest.FileExists(dir, kept) {
			t.Errorf("%s is gone; a name Go builds everywhere keeps its file", kept)
		}
	}
	bp, err := PackReadEntities(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(bp) != len(names) {
		t.Errorf("pack reads back %d of %d entities", len(bp), len(names))
	}
}

// olderEntityFiles moves the project's entity files to the names a release before the safe ending gave them.
func olderEntityFiles(t *testing.T, dir string) []string {
	t.Helper()
	older := []string{"entities/user_windows.go", "entities/notes_test.go"}
	for _, name := range older {
		from := filepath.Join(dir, strings.TrimSuffix(name, ".go")+"_.go")
		if err := os.Rename(from, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	return older
}

func TestAddKeepsAnOlderEntityFile(t *testing.T) {
	dir, spec := generateBaseProject(t, entitiesNamed("posts", "user_windows", "notes_test"))
	older := olderEntityFiles(t, dir)
	out := generationRun(t, GenerateOptions{Spec: spec, add: true})
	for _, name := range older {
		safe := strings.TrimSuffix(name, ".go") + "_.go"
		if clitest.FileExists(dir, safe) {
			t.Errorf("--add wrote %s beside %s, which already declares the entity", safe, name)
		}
		if !strings.Contains(out, "Rename it to "+safe) {
			t.Errorf("--add does not say that %s is left out of the build:\n%s", name, out)
		}
	}
	js := generationRun(t, GenerateOptions{Spec: spec, add: true, json: true})
	if !strings.Contains(js, `"entities/notes_test.go"`) {
		t.Errorf("the kept file is not in skipped_existing:\n%s", js)
	}
}

func TestForceReplacesAnOlderEntityFile(t *testing.T) {
	dir, spec := generateBaseProject(t, entitiesNamed("posts", "user_windows", "notes_test"))
	older := olderEntityFiles(t, dir)
	edited := clitest.ReadFile(t, dir, older[0]) + "\nfunc mine() {}\n"
	clitest.WriteTestFile(t, filepath.Join(dir, older[0]), edited)
	out := generationRun(t, GenerateOptions{Spec: spec, force: true})
	if !strings.Contains(out, older[0]) || strings.Contains(out, older[1]) {
		t.Errorf("--force must name %s, which was edited, and not %s:\n%s", older[0], older[1], out)
	}
	for _, name := range older {
		if clitest.FileExists(dir, name) {
			t.Errorf("--force left %s behind as a second definition", name)
		}
	}
	if got := entityRegistrations(t, dir, "windows", "amd64"); got != 3 {
		t.Errorf("a windows build registers %d entities, want 3", got)
	}
}

// A test the app's author wrote for the notes entity has the name an older
// release gave the notes_test entity's file, and stays.
func TestHandWrittenTestIsNoOlderEntityFile(t *testing.T) {
	for name, source := range map[string]string{
		"in the package":          "package entities\n\nimport \"testing\"\n\nfunc TestNotes(t *testing.T) {}\n",
		"outside, same type name": "package entities_test\n\nimport \"testing\"\n\ntype NotesTest struct{ title string }\n\nfunc TestNotes(t *testing.T) { _ = NotesTest{} }\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir, spec := generateBaseProject(t, entitiesNamed("notes", "notes_test"))
			mine := filepath.Join(dir, "entities", "notes_test.go")
			clitest.WriteTestFile(t, mine, source)
			generationRun(t, GenerateOptions{Spec: spec, force: true})
			if !clitest.FileExists(dir, "entities/notes_test.go") {
				t.Error("--force deleted a hand-written test")
			}
			if err := os.Remove(filepath.Join(dir, "entities", "notes_test_.go")); err != nil {
				t.Fatal(err)
			}
			generationRun(t, GenerateOptions{Spec: spec, add: true})
			if !clitest.FileExists(dir, "entities/notes_test_.go") {
				t.Error("--add took a hand-written test for the entity's file")
			}
		})
	}
}
