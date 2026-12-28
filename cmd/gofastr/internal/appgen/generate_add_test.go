package appgen

import (
	"encoding/json"
	"fmt"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// addTestAppSpec is a minimal valid app spec with 2 entities and a module,
// used as the base project for additive-generation tests.
func addTestAppSpec(module string) string {
	return fmt.Sprintf(`app:
  name: AddTest
  module: %s
  db:
    driver: sqlite
    url: file:test.db
entities:
  - name: posts
    fields:
      - name: title
        type: string
        required: true
  - name: tags
    fields:
      - name: label
        type: string
`, module)
}

// addFragmentAppSpec is a partial yml with one NEW entity not in the base.
func addFragmentAppSpec() string {
	return `entities:
  - name: comments
    fields:
      - name: body
        type: string
        required: true
`
}

// addRedeclareFragment re-declares an entity that the base already has.
func addRedeclareFragment() string {
	return `entities:
  - name: posts
    fields:
      - name: title
        type: string
        required: true
`
}

// ---- Test 1: flag parsing + validation ----

func TestParseAddFlag(t *testing.T) {
	t.Parallel()
	opts, err := parseAppGenerateArgs([]string{"--add", "f.yml"})
	if err != nil || !opts.add || opts.Spec != "f.yml" {
		t.Fatalf("--add not parsed: %#v", opts)
	}
}

func TestAddAndForceMutuallyExclusive(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	bp := filepath.Join(dir, "bp.yml")
	os.WriteFile(bp, []byte("entities:\n  - name: x\n    fields:\n      - name: a\n        type: string\n"), 0o644)
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() {
			RunGenerateApp([]string{bp, "--add", "--force"})
		})
	})
	if code != 2 {
		t.Fatalf("want exit 2 for --add --force, got %d", code)
	}
}

// --add extends an app; plain `gofastr generate` runs the codegen config
// and refuses it.
func TestAddOnlyOnGenerateApp(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() {
			GenerateProject([]string{"--add"})
		})
	})
	if code != 2 {
		t.Fatalf("want exit 2 for --add on plain generate, got %d", code)
	}
}

func TestAddChecksScreenInvalidation(t *testing.T) {
	dir, bp := clitest.AddSetup(t, clitest.AddScreenBaseAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	const register = "screens_register.go"
	current := clitest.ReadFile(t, dir, register)
	start := strings.Index(current, "func invalidateScreensOnWrite(")
	end := strings.Index(current, "// screenRegistrar pairs")
	if start < 0 || end <= start {
		t.Fatal("cannot locate invalidation helper in the current generated registrar")
	}
	legacy := strings.NewReplacer("\"net/http\"\n", "", "\"strings\"\n", "", "\"github.com/DonaldMurillo/gofastr/framework/ui\"\n", "").
		Replace(current[:start] + current[end:])
	mustWriteFile(t, filepath.Join(dir, register), legacy)
	for _, tc := range []struct {
		name, body, file string
		wantExit         int
	}{
		{"plain", "", "screen_plain.go", -1},
		{"stats", `    body:
      - kind: stat_card
        props:
          label: Posts
          source:
            entity: posts
            agg: count
`, "screen_stats.go", 1},
		{"crud", `    body:
      - kind: entity_list
        entity: posts
        fields: [title]
`, "screen_posts_crud.go", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frag := filepath.Join(dir, "fragment.yml")
			mustWriteFile(t, frag, "screens:\n  - name: "+tc.name+"\n    route: /"+tc.name+"\n    title: Probe\n"+tc.body)
			var code int
			out := clitest.CovT_capOutput(t, func() {
				code = clitest.CovT_capExit(t, func() {
					GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
				})
			})
			if code != tc.wantExit {
				t.Errorf("add with a legacy registrar exited %d, want %d:\n%s", code, tc.wantExit, out)
			}
			if tc.wantExit == 1 && (!strings.Contains(out, register) || !strings.Contains(out, "invalidateScreensOnWrite")) {
				t.Errorf("upgrade error must name the missing helper in %s:\n%s", register, out)
			}
			if clitest.FileExists(dir, tc.file) != (tc.wantExit == -1) {
				t.Errorf("%s existence disagrees with exit %d", tc.file, tc.wantExit)
			}
		})
	}
	if got := clitest.ReadFile(t, dir, register); got != legacy {
		t.Error("add rewrote the legacy registrar")
	}
}

// TestOverwriteErrorNamesAddPath pins issue #77 item 5: the refuse-to-
// overwrite conflict error must name `generate app --add` so a user who hits
// it at the moment of need discovers the additive path without reading docs.
func TestOverwriteErrorNamesAddPath(t *testing.T) {
	_, bp := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	// First generate succeeds (writes main.go, app.go, …).
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	// Second plain generate (no --add, no --force) must refuse and name --add:
	// the ✗ line goes to stderr, the hint lines to stdout.
	code, out := capExitOut(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	if code != 1 {
		t.Fatalf("want exit 1 on conflict, got %d", code)
	}
	assertContains(t, out, "one-shot", "generate app <spec.yml> --add", "--force")
}

func TestGenerateRefusesOverwritingSettingsEndpoints(t *testing.T) {
	spec := addTestAppSpec("example.com/addtest") + `endpoints:
  - name: publish_post
    entity: posts
    method: POST
    path: "{id}/publish"
    handler: entities/posts_endpoints.go#PublishPost
`
	dir, bp := clitest.AddSetup(t, spec)
	existing := `endpoints:
  - name: archive_post
    entity: posts
    method: POST
    path: "{id}/archive"
    handler: entities/posts_endpoints.go#ArchivePost
`
	mustWriteFile(t, filepath.Join(dir, "gofastr.settings.yml"), existing)
	code, out := capExitOut(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	if code != 1 {
		t.Fatalf("want exit 1 when the settings file holds other endpoints, got %d:\n%s", code, out)
	}
	assertContains(t, out, "gofastr.settings.yml (its endpoints section)")
	if got := clitest.ReadFile(t, dir, "gofastr.settings.yml"); got != existing {
		t.Errorf("settings file changed:\n%s", got)
	}
}

// ---- Test 2: --add into empty dir ≡ plain generate ----

func TestAddEmptyDirMatchesPlainGenerate(t *testing.T) {
	base := addTestAppSpec("example.com/addtest")
	// Plain generate into dir1.
	dir1, bp1 := clitest.AddSetup(t, base)
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp1}) })
	// Add into dir2 (same app spec, empty dir).
	dir2 := t.TempDir()
	clitest.CovT_chdir(t, dir2)
	clitest.WriteAddGoMod(t, dir2, "example.com/addtest")
	bp2 := filepath.Join(dir2, "gofastr.yml")
	os.WriteFile(bp2, []byte(base), 0o644)
	clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: bp2, add: true})
	})
	// Compare every file under both dirs.
	var files1, files2 []string
	filepath.Walk(dir1, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && !strings.HasSuffix(p, ".mod") && !strings.HasSuffix(p, ".sum") {
			rel, _ := filepath.Rel(dir1, p)
			files1 = append(files1, rel)
		}
		return nil
	})
	filepath.Walk(dir2, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && !strings.HasSuffix(p, ".mod") && !strings.HasSuffix(p, ".sum") {
			rel, _ := filepath.Rel(dir2, p)
			files2 = append(files2, rel)
		}
		return nil
	})
	if len(files1) != len(files2) {
		t.Fatalf("file count differs: plain=%d add=%d\nplain=%v\nadd=%v", len(files1), len(files2), files1, files2)
	}
	for _, rel := range files1 {
		a := clitest.ReadFile(t, dir1, rel)
		b := clitest.ReadFile(t, dir2, rel)
		if a != b {
			t.Errorf("file %s differs between plain and add generate", rel)
		}
	}
}

// ---- Test 3: add fragment → order continuity + existing files untouched ----

func TestAddFragmentOrderContinuity(t *testing.T) {
	dir, bp := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	// Generate base project (2 entities: posts order=0, tags order=1).
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	// Snapshot existing files before add.
	mainBefore := clitest.ReadFile(t, dir, "main.go")
	appBefore := clitest.ReadFile(t, dir, "app.go")
	registerBefore := clitest.ReadFile(t, dir, "entities/register.go")
	clientBefore := clitest.ReadFile(t, dir, "entities/client/client.go")
	// Add a fragment yml (1 new entity: comments), NOT tied to the base yml.
	frag := filepath.Join(dir, "fragment.yml")
	os.WriteFile(frag, []byte(addFragmentAppSpec()), 0o644)
	clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
	})
	// New entity file must exist with order 2 (base had 0,1).
	commentsPath := filepath.Join(dir, "entities", "comments.go")
	comments, err := os.ReadFile(commentsPath)
	mustNoErr(t, err, "comments.go not written")
	assertContains(t, string(comments), "registrar{order: 2")
	// Existing files must be byte-identical.
	if clitest.ReadFile(t, dir, "main.go") != mainBefore {
		t.Error("main.go changed during --add")
	}
	if clitest.ReadFile(t, dir, "app.go") != appBefore {
		t.Error("app.go changed during --add")
	}
	if clitest.ReadFile(t, dir, "entities/register.go") != registerBefore {
		t.Error("register.go changed during --add")
	}
	// client.go is derived: --add rebuilds it over every entity
	// (TestAddRebuildsClient), so it is the one file that changes.
	if clitest.ReadFile(t, dir, "entities/client/client.go") == clientBefore {
		t.Error("client.go not rebuilt during --add")
	}
}

// ---- Test 4: fragment re-declares existing entity → skipped ----

func TestAddRedeclaredEntitySkipped(t *testing.T) {
	dir, bp := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	postsBefore := clitest.ReadFile(t, dir, "entities/posts.go")
	// Add a fragment that re-declares the existing "posts" entity.
	frag := filepath.Join(dir, "fragment.yml")
	os.WriteFile(frag, []byte(addRedeclareFragment()), 0o644)
	out := clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
	})
	// Existing file must be untouched.
	if clitest.ReadFile(t, dir, "entities/posts.go") != postsBefore {
		t.Error("posts.go was overwritten during --add (should be skipped)")
	}
	// Output should mention skipping.
	assertContains(t, out, "skipped")
}

// ---- Test 5: union compiles ----

func TestAddUnionCompiles(t *testing.T) {
	clitest.VariantBuild(t)
	dir, bp := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	frag := filepath.Join(dir, "fragment.yml")
	os.WriteFile(frag, []byte(addFragmentAppSpec()), 0o644)
	clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
	})
	// The generated union must compile.
	cmd := exec.Command("go", "build", "-mod=mod", "./...")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("union did not build: %v\n%s", err, out)
	}
}

// ---- Test 6: pack round-trip on the union ----

func TestAddUnionPackRoundTrip(t *testing.T) {
	dir, bp := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	frag := filepath.Join(dir, "fragment.yml")
	os.WriteFile(frag, []byte(addFragmentAppSpec()), 0o644)
	clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
	})
	got, err := PackReadEntities(dir)
	mustNoErr(t, err, "packReadEntities")
	want := []string{"posts", "tags", "comments"}
	if len(got) != len(want) {
		t.Fatalf("packed %d entities, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].Name != w {
			t.Errorf("packed entity[%d] = %q, want %q", i, got[i].Name, w)
		}
	}
}

// ---- Test 7: --add --dry-run --json includes skipped_existing ----

func TestAddDryRunJSONSkippedExisting(t *testing.T) {
	dir, bp := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	frag := filepath.Join(dir, "fragment.yml")
	os.WriteFile(frag, []byte(addFragmentAppSpec()), 0o644)
	// Add dry-run JSON: should include skipped_existing.
	addJSON := clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true, dryRun: true, json: true})
	})
	var addShape struct {
		Files []struct {
			Path string `json:"path"`
		} `json:"files"`
		SkippedExisting []string `json:"skipped_existing"`
	}
	if err := json.Unmarshal([]byte(addJSON), &addShape); err != nil {
		t.Fatalf("add JSON parse: %v\n%s", err, addJSON)
	}
	if len(addShape.SkippedExisting) == 0 {
		t.Errorf("expected skipped_existing in add JSON:\n%s", addJSON)
	}
	if len(addShape.Files) == 0 {
		t.Errorf("expected written files in add JSON:\n%s", addJSON)
	}
	// Non-add JSON: should NOT have skipped_existing key.
	plainJSON := clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: bp, dryRun: true, json: true, force: true})
	})
	assertNotContains(t, plainJSON, "skipped_existing")
}

// ---- Test 8: --add refuses the pre-0.15 aggregated entities layout ----

// legacyRegisterGo is the pre-0.15 aggregated entities/register.go: an
// inline RegisterAll holding the app.Entity calls directly. A per-entity
// file added next to it would reference the registrar seam that doesn't
// exist there, producing a project that no longer compiles.
const legacyRegisterGo = `package entities

import (
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
)

func RegisterAll(app *framework.App) {
	app.Entity("posts", framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
		},
	})
}
`

func TestAddRefusesLegacyLayout(t *testing.T) {
	for name, register := range map[string]string{
		"plain":            legacyRegisterGo,
		"unreadable-scope": strings.Replace(legacyRegisterGo, "\t\tFields:", "\t\tScope: &framework.ScopeConfig{OwnerField: ownerColumn},\n\t\tFields:", 1),
	} {
		t.Run(name, func(t *testing.T) {
			dir, _ := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
			mustNoErr(t, os.MkdirAll(filepath.Join(dir, "entities"), 0o755))
			regPath := filepath.Join(dir, "entities", "register.go")
			mustWriteFile(t, regPath, register)
			frag := filepath.Join(dir, "fragment.yml")
			os.WriteFile(frag, []byte(addFragmentAppSpec()), 0o644)
			var code int
			out := clitest.CovT_capOutput(t, func() {
				code = clitest.CovT_capExit(t, func() {
					GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
				})
			})
			assertNotContains(t, out, "gofastr pack", "--force")
			assertContains(t, out, "scratch")
			assertContains(t, out, "pre-0.15 aggregated layout")
			if code != 1 {
				t.Fatalf("want exit 1 for --add into legacy layout, got %d", code)
			}
			if clitest.FileExists(dir, "entities/comments.go") {
				t.Error("comments.go written into a legacy layout — output would not compile")
			}
		})
	}
}

// addScreenFragment is a partial yml with one NEW standalone screen.
func addScreenFragment() string {
	return `screens:
  - name: contact
    route: /contact
    title: Contact
`
}

func TestAddScreenFragmentWritesPerScreenFile(t *testing.T) {
	dir, bp := clitest.AddSetup(t, clitest.AddScreenBaseAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	appBefore := clitest.ReadFile(t, dir, "app.go")
	seamBefore := clitest.ReadFile(t, dir, "screens_register.go")
	aboutBefore := clitest.ReadFile(t, dir, "screen_about.go")
	frag := filepath.Join(dir, "fragment.yml")
	os.WriteFile(frag, []byte(addScreenFragment()), 0o644)
	clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
	})
	// New standalone screen file written, continuing after the base's order 0.
	contact := clitest.ReadFile(t, dir, "screen_contact.go")
	assertContains(t, contact, "screenRegistrar{order: 1, fn: mountContactScreen}")
	// Existing files byte-identical: additive never edits them.
	if clitest.ReadFile(t, dir, "app.go") != appBefore {
		t.Error("app.go changed during --add of a screen")
	}
	if clitest.ReadFile(t, dir, "screens_register.go") != seamBefore {
		t.Error("screens_register.go changed during --add of a screen")
	}
	if clitest.ReadFile(t, dir, "screen_about.go") != aboutBefore {
		t.Error("screen_about.go changed during --add of a screen")
	}
}

// ---- Test 11: --add an entity fragment emits its crud screen file ----

func addEntityWithScreenFragment() string {
	return `entities:
  - name: reviews
    fields:
      - name: body
        type: string
        required: true
screens:
  - name: reviews
    route: /reviews
    title: Reviews
    body:
      - kind: entity_list
        entity: reviews
        fields: [body]
        create: true
`
}

func TestAddEntityFragmentEmitsCrudScreenFile(t *testing.T) {
	dir, bp := clitest.AddSetup(t, clitest.AddScreenBaseAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	frag := filepath.Join(dir, "fragment.yml")
	os.WriteFile(frag, []byte(addEntityWithScreenFragment()), 0o644)
	clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
	})
	// The reviews entity + its per-entity crud screen file are both written.
	reviewsCrud := clitest.ReadFile(t, dir, "screen_reviews_crud.go")
	if !strings.Contains(reviewsCrud, `appUI.List("reviews")`) {
		t.Errorf("screen_reviews_crud.go must render the reviews list through appUI:\n%s", reviewsCrud)
	}
	assertContains(t, reviewsCrud, "type ReviewsScreen struct")
	if !clitest.FileExists(dir, "entities/reviews.go") {
		t.Error("entities/reviews.go not written")
	}
	clitest.VariantBuild(t)
	// The union compiles: the added crud file + entity self-register cleanly.
	cmd := exec.Command("go", "build", "-mod=mod", "./...")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("union did not build after --add entity+screen: %v\n%s", err, out)
	}
}

func TestAddEntityFragmentPreservesExtensionSeam(t *testing.T) {
	base := clitest.AddScreenBaseAppSpec("example.com/addtest") + `
  - name: posts
    route: /posts
    title: Posts
    body:
      - kind: entity_list
        entity: posts
        fields: [title]
`
	dir, bp := clitest.AddSetup(t, base)
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	extensionsPath := filepath.Join(dir, "extensions.go")
	extensionsBefore := clitest.ReadFile(t, dir, "extensions.go") + "\n// app-owned hook\n"
	mustWriteFile(t, extensionsPath, extensionsBefore)
	fragment := filepath.Join(dir, "fragment.yml")
	mustWriteFile(t, fragment, addEntityWithScreenFragment())
	clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: fragment, add: true})
	})
	if got := clitest.ReadFile(t, dir, "extensions.go"); got != extensionsBefore {
		t.Fatal("--add rewrote the app-owned extensions.go seam")
	}
	reviews := clitest.ReadFile(t, dir, "screen_reviews_crud.go")
	if !strings.Contains(reviews, `appUI.List("reviews")`) {
		t.Fatalf("added entity did not land its screens in its own file:\n%s", reviews)
	}
}

// ---- Test 12: screens-only fragment may reference EXISTING project entities ----

// addScreenOverExistingEntityFragment references the base project's "posts"
// entity without redeclaring it, the flagship additive use case.
func addScreenOverExistingEntityFragment() string {
	return `screens:
  - name: archive
    route: /archive
    title: Archive
    body:
      - kind: entity_list
        entity: posts
        fields: [title]
`
}

func TestAddScreenOverExistingEntity(t *testing.T) {
	dir, bp := clitest.AddSetup(t, clitest.AddScreenBaseAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	frag := filepath.Join(dir, "fragment.yml")
	os.WriteFile(frag, []byte(addScreenOverExistingEntityFragment()), 0o644)
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() {
			GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
		})
	})
	if code != -1 {
		t.Fatalf("screens fragment over an existing entity must validate against the project's entities, got exit %d", code)
	}
	if !clitest.FileExists(dir, "screen_archive.go") && !clitest.FileExists(dir, "screen_posts_crud.go") {
		t.Error("no screen file written for the archive screen")
	}
	clitest.VariantBuild(t)
	// The union compiles.
	cmd := exec.Command("go", "build", "-mod=mod", "./...")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("union did not build: %v\n%s", err, out)
	}
}

// ---- Test 13: screen order continuity without any entities ----

// addScreensOnlyBase has screens but ZERO entities; screen offsets must not
// depend on the entity offset being non-zero.
func addScreensOnlyBase(module string) string {
	return fmt.Sprintf(`app:
  name: AddTest
  module: %s
  db:
    driver: sqlite
    url: file:test.db
screens:
  - name: about
    route: /about
    title: About
`, module)
}

func TestAddScreenOrderNoEntities(t *testing.T) {
	dir, bp := clitest.AddSetup(t, addScreensOnlyBase("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	frag := filepath.Join(dir, "fragment.yml")
	os.WriteFile(frag, []byte(addScreenFragment()), 0o644)
	clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
	})
	contact := clitest.ReadFile(t, dir, "screen_contact.go")
	assertContains(t, contact, "screenRegistrar{order: 1")
}

// ---- Test 14: seams + call sites are ALWAYS emitted (additive-ready) ----

// A project generated without entities (or screens) must still carry the
// entity (or screen) seam AND its call site in the owned shell; otherwise a
// later `--add`/scaffold writes files that compile but never register/mount.

func TestEntitySeamAlwaysEmitted(t *testing.T) {
	dir, bp := clitest.AddSetup(t, addScreensOnlyBase("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	if !clitest.FileExists(dir, "entities/register.go") {
		t.Error("entities/register.go seam missing from an entity-less project")
	}
	if !strings.Contains(clitest.ReadFile(t, dir, "main.go"), "entities.RegisterAll(fwApp)") {
		t.Error("main.go must call entities.RegisterAll even with no entities yet")
	}
	clitest.VariantBuild(t)
	// The empty entities package + import must compile.
	cmd := exec.Command("go", "build", "-mod=mod", "./...")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("entity-less project did not build: %v\n%s", err, out)
	}
}

func TestScreenSeamAlwaysEmitted(t *testing.T) {
	dir, bp := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	if !clitest.FileExists(dir, "screens_register.go") {
		t.Error("screens_register.go seam missing from a screen-less project")
	}
	if !strings.Contains(clitest.ReadFile(t, dir, "app.go"), "mountGenerated(fwApp, site, db)") {
		t.Error("app.go must call mountGenerated even with no screens yet")
	}
}

// ---- Test 15: --add warns when the owned call site has been stripped ----

func stripLine(t *testing.T, dir, rel, needle string) {
	t.Helper()
	path := filepath.Join(dir, rel)
	data, err := os.ReadFile(path)
	mustNoErr(t, err)
	var kept []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, needle) {
			continue
		}
		kept = append(kept, line)
	}
	mustNoErr(t, os.WriteFile(path, []byte(strings.Join(kept, "\n")), 0o644))
}

// A --add run warns when the base app no longer makes the call that mounts
// what --add generates: the new code would compile and never run.
func TestAddWarnsMissingWiringCall(t *testing.T) {
	for _, tc := range []struct {
		name, base, file, call, fragment, warn string
	}{
		{"mountGenerated", addTestAppSpec("example.com/addtest"), "app.go",
			"mountGenerated(fwApp, site, db)", addScreenFragment(), "mountGenerated"},
		{"RegisterAll", addScreensOnlyBase("example.com/addtest"), "main.go",
			"entities.RegisterAll(fwApp)", addFragmentAppSpec(), "entities.RegisterAll"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, bp := clitest.AddSetup(t, tc.base)
			clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
			stripLine(t, dir, tc.file, tc.call)
			frag := filepath.Join(dir, "fragment.yml")
			os.WriteFile(frag, []byte(tc.fragment), 0o644)
			out := clitest.CovT_capStdout(t, func() {
				GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
			})
			assertContains(t, out, tc.warn)
		})
	}
}

// ---- Test 15b: --add screen whose route collides with an existing one ----

func addRouteCollisionFragment() string {
	// A different screen NAME but the SAME route as the base's "about".
	return `screens:
  - name: company
    route: /about
    title: Company
`
}

func TestAddScreenRouteCollisionRefused(t *testing.T) {
	dir, bp := clitest.AddSetup(t, clitest.AddScreenBaseAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	frag := filepath.Join(dir, "fragment.yml")
	os.WriteFile(frag, []byte(addRouteCollisionFragment()), 0o644)
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() {
			GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
		})
	})
	if code != 1 {
		t.Fatalf("want exit 1 for a colliding screen route, got %d", code)
	}
	if clitest.FileExists(dir, "screen_company.go") {
		t.Error("screen_company.go written despite a route collision (would shadow /about)")
	}
}

// A fragment screen colliding with a SYNTHESIZED CRUD form route (/new,
// /{id}/edit) must also be refused: those routes are mounted by the
// generated crud screen file but dropped by packReadScreens, so the guard
// must scan the real Register calls, not the recovered authored screens.
func addSynthRouteBase(module string) string {
	return fmt.Sprintf(`app:
  name: SynthBase
  module: %s
  db:
    driver: sqlite
    url: file:test.db
entities:
  - name: posts
    fields:
      - name: title
        type: string
        required: true
screens:
  - name: posts
    route: /posts
    title: Posts
    body:
      - kind: entity_list
        entity: posts
        fields: [title]
        create: true
`, module)
}

func TestAddScreenCollidesWithSynthesizedRoute(t *testing.T) {
	dir, bp := clitest.AddSetup(t, addSynthRouteBase("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	// The base's entity_list with create:true synthesizes a /posts/create
	// form route. A fragment authoring a DIFFERENT screen at /posts/create
	// collides.
	frag := filepath.Join(dir, "fragment.yml")
	os.WriteFile(frag, []byte(`screens:
  - name: custompostform
    route: /posts/create
    title: Custom
`), 0o644)
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() {
			GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
		})
	})
	if code != 1 {
		t.Fatalf("want exit 1 for collision with the synthesized /posts/create route, got %d", code)
	}
	if clitest.FileExists(dir, "screen_custompostform.go") {
		t.Error("screen written despite colliding with a synthesized form route")
	}
}

// Re-adding the SAME screen (same name + route) must be an idempotent skip,
// not a hard route-collision error, matching entity redeclaration semantics.
func TestAddSameScreenIsIdempotent(t *testing.T) {
	// The first add writes screen_contact.go; the second must not
	// hard-error, and the existing file is skipped.
	reAddIsNoOp(t, addScreenFragment(), "screen_contact.go")
}

// reAddIsNoOp adds fragment to a generated app twice. The first add
// must write file; the second must exit clean and leave it as written.
func reAddIsNoOp(t *testing.T, fragment, file string) {
	t.Helper()
	dir, bp := clitest.AddSetup(t, clitest.AddScreenBaseAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	frag := filepath.Join(dir, "fragment.yml")
	os.WriteFile(frag, []byte(fragment), 0o644)
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true}) })
	if !clitest.FileExists(dir, file) {
		t.Fatalf("first add did not write %s", file)
	}
	before := clitest.ReadFile(t, dir, file)
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() {
			GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
		})
	})
	if code != -1 {
		t.Fatalf("re-adding the same screen should be an idempotent skip (exit 0), got exit %d", code)
	}
	if clitest.ReadFile(t, dir, file) != before {
		t.Errorf("%s rewritten on idempotent re-add", file)
	}
}

// ---- Test 15c: --add entity whose name is a case variant of an existing one ----

func addCaseVariantEntityFragment() string {
	// The base declares "posts"; this fragment re-declares it as "Posts".
	// Same file (entities/posts.go), same Go type: a redeclaration, not a
	// new entity. It must be reported as skipped, never silently dropped.
	return `entities:
  - name: Posts
    fields:
      - name: title
        type: string
        required: true
`
}

func TestAddEntityCaseVariantIsRedeclaration(t *testing.T) {
	dir, bp := clitest.AddSetup(t, clitest.AddScreenBaseAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	postsBefore := clitest.ReadFile(t, dir, "entities/posts.go")
	frag := filepath.Join(dir, "fragment.yml")
	os.WriteFile(frag, []byte(addCaseVariantEntityFragment()), 0o644)
	out := clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
	})
	// The existing file is untouched (not rewritten as "Posts").
	if clitest.ReadFile(t, dir, "entities/posts.go") != postsBefore {
		t.Error("entities/posts.go was rewritten by a case-variant redeclaration")
	}
	// It is reported as skipped, not silently dropped.
	assertContains(t, out, "posts.go", "skipped")
	// The entities dir holds exactly one ENTITY .go file (posts.go); no
	// second file for the case variant. (Can't assert on "Posts.go" directly:
	// macOS's case-insensitive FS aliases it to posts.go.) register.go and
	// events.go are the fixed seams, not entity files.
	ents, _ := os.ReadDir(filepath.Join(dir, "entities"))
	goFiles := 0
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") && e.Name() != "register.go" && e.Name() != "events.go" {
			goFiles++
		}
	}
	if goFiles != 1 {
		t.Errorf("want exactly 1 entity file after case-variant add, got %d", goFiles)
	}
	clitest.VariantBuild(t)
	// The project must still compile; no second Posts type was emitted.
	cmd := exec.Command("go", "build", "-mod=mod", "./...")
	cmd.Dir = dir
	if o, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("union did not build: %v\n%s", err, o)
	}
}

// ---- Test 16: --add refuses the pre-per-screen aggregated screens.go ----

// legacyAggregatedScreensGo is the old layout: all screen structs in one
// screens.go. A per-screen file added next to it self-registers against a
// seam that doesn't exist there, so the project stops compiling; refuse.
const legacyAggregatedScreensGo = `package main

import (
	"context"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
)

type AboutScreen struct{}

func (s *AboutScreen) ScreenTitle(ctx context.Context) string        { return "About" }
func (s *AboutScreen) ScreenType() app.ScreenType { return app.ScreenPage }
func (s *AboutScreen) Render() render.HTML {
	return render.Tag("div", nil, nil)
}
`

func TestAddRefusesAggregatedScreensLayout(t *testing.T) {
	dir, bp := clitest.AddSetup(t, clitest.AddScreenBaseAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	// Simulate a legacy project: drop the per-screen files + seam, drop an
	// aggregated screens.go in their place.
	for _, rel := range []string{"screens_register.go", "screen_about.go"} {
		os.Remove(filepath.Join(dir, rel))
	}
	os.WriteFile(filepath.Join(dir, "screens.go"), []byte(legacyAggregatedScreensGo), 0o644)
	frag := filepath.Join(dir, "fragment.yml")
	os.WriteFile(frag, []byte(addScreenFragment()), 0o644)
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() {
			GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
		})
	})
	assertNotContains(t, out, "gofastr pack", "--force")
	assertContains(t, out, "scratch")
	if code != 1 {
		t.Fatalf("want exit 1 for --add into aggregated screens.go layout, got %d", code)
	}
	if clitest.FileExists(dir, "screen_contact.go") {
		t.Error("screen_contact.go written into a legacy layout — output would not compile")
	}
}

// A fragment endpoint whose handler file the project already has gets no
// stub there, since --add writes no existing file. Unless the file already
// declares the handler, --add refuses before writing anything; once it
// does, the endpoint joins the settings file and the registration.
func TestAddEndpointIntoExistingHandlerFile(t *testing.T) {
	base := addTestAppSpec("example.com/addtest") + `endpoints:
  - name: publish_post
    entity: posts
    method: POST
    path: "{id}/publish"
    handler: entities/posts_endpoints.go#PublishPost
`
	dir, bp := clitest.AddSetup(t, base)
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	settingsBefore := clitest.ReadFile(t, dir, "gofastr.settings.yml")
	frag := filepath.Join(dir, "fragment.yml")
	os.WriteFile(frag, []byte(`endpoints:
  - name: archive_post
    entity: posts
    method: POST
    path: "{id}/archive"
    handler: entities/posts_endpoints.go#ArchivePost
`), 0o644)
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true}) })
	})
	if code != 1 {
		t.Fatalf("exit = %d, want 1 for a handler the existing file lacks", code)
	}
	if clitest.ReadFile(t, dir, "gofastr.settings.yml") != settingsBefore {
		t.Fatal("the refused --add rewrote gofastr.settings.yml")
	}
	handlers := filepath.Join(dir, "entities", "posts_endpoints.go")
	src := clitest.ReadFile(t, dir, "entities/posts_endpoints.go") + "\nfunc ArchivePost(ctx context.Context, in PublishPostInput) (*Posts, error) {\n\treturn nil, nil\n}\n"
	mustWriteFile(t, handlers, src)
	out := clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true, json: true}) })
	if s := clitest.ReadFile(t, dir, "gofastr.settings.yml"); !strings.Contains(s, `name: "archive_post"`) || !strings.Contains(s, `name: "publish_post"`) {
		t.Fatalf("settings after --add:\n%s", s)
	}
	if !strings.Contains(clitest.ReadFile(t, dir, "entities/endpoints.gen.go"), "ArchivePost") {
		t.Fatal("endpoints.gen.go does not register ArchivePost")
	}
	// The report names what the run changed, and never calls a rebuilt
	// file skipped.
	var doc struct {
		Skipped []string `json:"skipped_existing"`
		Updated []string `json:"updated"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("--add --json is not JSON: %v\n%s", err, out)
	}
	for _, name := range []string{"gofastr.settings.yml", filepath.FromSlash(AppEndpointsPath), filepath.FromSlash(appClientPath)} {
		if !slices.Contains(doc.Updated, name) || slices.Contains(doc.Skipped, name) {
			t.Errorf("%s: updated = %v, skipped = %v", name, doc.Updated, doc.Skipped)
		}
	}
}

// ---- --add and the screens an entity's shared crud file holds ----

// addCrudScreensFragment adds one entity with a list screen. Its screens
// land in screen_comments_crud.go, the file every screen over comments
// shares.
func addCrudScreensFragment() string {
	return `entities:
  - name: comments
    fields:
      - name: body
        type: string
        required: true
screens:
  - name: comments
    route: /comments
    title: Comments
    body:
      - kind: entity_list
        entity: comments
        fields: [body]
        create: true
`
}

// Re-running a fragment is a no-op for a standalone screen
// (TestAddSameScreenIsIdempotent). A screen that draws an entity has no
// file named after it, its home is the entity's shared crud file, so the
// "is this the same screen" test never matched and the second run failed
// on the screen's own route.
func TestAddSameCrudScreenIsIdempotent(t *testing.T) {
	reAddIsNoOp(t, addCrudScreensFragment(), "screen_comments_crud.go")
}

// A second screen over an entity that already has screens would be
// written into the entity's shared crud file. That file exists, --add
// skips existing files, and the screen was left out with nothing said
// beyond the file's name in the skipped list: "Added 0 file(s)" for a
// fragment whose only content was the screen. It is refused, naming the
// screen and the file, and nothing is written.
func TestAddScreenIntoExistingCrudFileRefused(t *testing.T) {
	dir, bp := clitest.AddSetup(t, clitest.AddScreenBaseAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	frag := filepath.Join(dir, "fragment.yml")
	os.WriteFile(frag, []byte(addCrudScreensFragment()), 0o644)
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true}) })
	before := clitest.ReadFile(t, dir, "screen_comments_crud.go")
	second := filepath.Join(dir, "second.yml")
	os.WriteFile(second, []byte(`screens:
  - name: recent_comments
    route: /recent
    title: Recent comments
    body:
      - kind: entity_list
        entity: comments
        fields: [body]
  - name: credits
    route: /credits
    title: Credits
`), 0o644)
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() {
			GenerateFromAppSpec(GenerateOptions{Spec: second, add: true})
		})
	})
	if code != 1 {
		t.Fatalf("want exit 1 for a screen --add cannot write, got %d", code)
	}
	if clitest.ReadFile(t, dir, "screen_comments_crud.go") != before {
		t.Error("screen_comments_crud.go changed")
	}
	if clitest.FileExists(dir, "screen_credits.go") {
		t.Error("the fragment's other screen was written although the run was refused")
	}
}

// A fragment has no app: section, so --add rendered its screens' phrases
// under the fallback "app" namespace while every other file in the
// project used the app's own; pack -> regenerate then moved the keys
// and any locale entry for them stopped applying. A named project with
// no phrases yet reads its namespace from app.go's appName; a project
// with no app.name keys its phrases under "app" while app.go says
// "GoFastr", so its existing keys decide.
func TestAddPhrasesUseProjectAppName(t *testing.T) {
	nameless := strings.Replace(addTestAppSpec("example.com/addtest"), "  name: AddTest\n", "", 1) + `screens:
  - name: home
    route: /
    body:
      - type: heading
        text: Home
`
	for _, tc := range []struct{ name, spec, ns string }{
		{"named", addTestAppSpec("example.com/addtest"), "addtest"},
		{"nameless", nameless, "app"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, bp := clitest.AddSetup(t, tc.spec)
			clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
			frag := filepath.Join(dir, "fragment.yml")
			os.WriteFile(frag, []byte(`screens:
  - name: about
    route: /about
    body:
      - type: heading
        text: About us
  - name: tag_list
    route: /tags
    body:
      - kind: entity_list
        entity: tags
        fields: [label]
        create: true
`), 0o644)
			clitest.CovT_capStdout(t, func() {
				GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
			})
			for _, file := range []string{"screen_about.go", "screen_tags_crud.go"} {
				src := clitest.ReadFile(t, dir, file)
				if !strings.Contains(src, `i18n.Define("`+tc.ns+`.screens.`) || strings.Count(src, `i18n.Define("`) != strings.Count(src, `i18n.Define("`+tc.ns+`.`) {
					t.Errorf("%s phrases are not under %s.screens:\n%s", file, tc.ns, src)
				}
			}
		})
	}
}

func TestAddRefusesUnreadableExposure(t *testing.T) {
	dir, bp := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	posts := clitest.ReadFile(t, dir, "entities/posts.go")
	patched := strings.Replace(posts, "\t\tFields:", "\t\tExposure: &framework.ExposureConfig{CRUD: boolPtr(false), Reader: on},\n\t\tFields:", 1)
	if patched == posts {
		t.Fatal("posts.go has no Fields: to patch")
	}
	mustWriteFile(t, filepath.Join(dir, "entities", "posts.go"), patched)
	frag := filepath.Join(dir, "fragment.yml")
	os.WriteFile(frag, []byte(addFragmentAppSpec()), 0o644)
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() {
			GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true})
		})
	})
	if code != 1 || !strings.Contains(out, "Exposure.Reader") || !strings.Contains(out, "scratch") {
		t.Fatalf("want exit 1 naming Exposure.Reader and offering scratch generation, got %d:\n%s", code, out)
	}
	if clitest.FileExists(dir, "entities/comments.go") {
		t.Error("comments.go written after --add dropped an unreadable existing entity")
	}
}

const addMountsBase = `app:
  name: Mounts
  module: example.com/addtest
  api_prefix: v1
  locale_prefixes: true
  llm_md: true
  pwa:
    enabled: true
  db:
    driver: sqlite
    url: file:test.db
  auth:
    enabled: true
    dev_mode: true
    base_path: /account
  admin:
    enabled: true
    path: /backoffice
    seed_email: admin@example.com
    seed_password: secret123
entities:
  - name: posts
    fields:
      - name: title
        type: string
        required: true
screens:
  - name: about
    route: /about
    title: About
`

func TestAddRefusesProjectMountRoutes(t *testing.T) {
	dir, bp := clitest.AddSetup(t, addMountsBase)
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	frag := filepath.Join(dir, "fragment.yml")
	add := func(route string) (int, string) {
		t.Helper()
		mustWriteFile(t, frag, "screens:\n  - name: probe\n    route: "+route+"\n    title: Probe\n")
		code, out := capExitOut(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true}) })
		return code, out
	}
	for _, tc := range []struct{ route, want string }{
		{"/backoffice", "admin back-office"},
		{"/backoffice/e/posts", "admin back-office"},
		{"/manifest.webmanifest", "PWA manifest"},
		{"/service-worker.js", "PWA service worker"},
		{"/llm-pages.md", "llm.md page index"},
		{"/guide/llm.md", "llm.md document"},
		{"/account/me", "auth battery"},
		{"/v1/posts", "CRUD API"},
	} {
		code, out := add(tc.route)
		if code != 1 {
			t.Errorf("route %s: want exit 1, got %d\n%s", tc.route, code, out)
			continue
		}
		assertContains(t, out, tc.want)
		if clitest.FileExists(dir, "screen_probe.go") {
			t.Fatalf("route %s: screen_probe.go written despite the refusal", tc.route)
		}
	}
	if code, out := add("/admin"); code != -1 || !clitest.FileExists(dir, "screen_probe.go") {
		t.Fatalf("/admin is free when admin sits at /backoffice; got exit %d:\n%s", code, out)
	}
}

func TestAddWarnsLocaleShapedRoute(t *testing.T) {
	dir, bp := clitest.AddSetup(t, addMountsBase)
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: bp}) })
	frag := filepath.Join(dir, "fragment.yml")
	mustWriteFile(t, frag, "screens:\n  - name: spanish\n    route: /es/hola\n    title: Hola\n")
	out := clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true}) })
	assertContains(t, out, `"/es/hola" starts with "es"`)
	assertNotContains(t, out, "app.api_prefix", "app.admin.path")
}

const starterWithMount = `package main
import "github.com/DonaldMurillo/gofastr/framework/uihost"
func main() {
	site.Register("/", &HomeScreen{}, nil)
	// An owner-edit: preserve the bytes and placement of this comment.
	fwApp.Mount(uihost.New(site))
}
`

func starterScreenTestDir(t *testing.T, main string) string {
	t.Helper()
	dir := clitest.ScaffoldEmptyDir(t)
	clitest.WriteFileAll(t, filepath.Join(dir, "main.go"), main)
	clitest.WriteFileAll(t, filepath.Join(dir, "screens.go"), "package main\n\ntype HomeScreen struct{}\n")
	return dir
}

func runStarterScreen(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out string
	status := clitest.CovT_capExit(t, func() {
		out = clitest.CovT_capStdout(t, func() { GenerateScaffoldScreen(args) })
	})
	return status, out
}

func TestStarterScreenGeneration(t *testing.T) {
	dir := starterScreenTestDir(t, starterWithMount)
	status, out := runStarterScreen(t, "about", "--dry-run", "--json")
	var dry struct{ Updated []string }
	if err := json.Unmarshal([]byte(out), &dry); status != -1 || err != nil || strings.Join(dry.Updated, "") != "main.go" {
		t.Fatalf("dry-run result: exit %d, err %v, output %s", status, err, out)
	}
	if clitest.FileExists(dir, starterScreenLock) || clitest.FileExists(dir, "screen_about.go") || clitest.ReadFile(t, dir, "main.go") != starterWithMount {
		t.Fatal("dry run changed files")
	}
	if status, output := runStarterScreen(t, "about"); status != -1 {
		t.Fatalf("generate: exit %d, output %s", status, output)
	}
	want := strings.Replace(starterWithMount, "\tfwApp.Mount(", "\tsite.Register(\"/about\", &AboutScreen{}, nil)\n\tfwApp.Mount(", 1)
	if got := clitest.ReadFile(t, dir, "main.go"); got != want {
		t.Fatalf("main.go changed beyond the inserted registration:\n%s", got)
	}
	got := clitest.ReadFile(t, dir, "screen_about.go")
	assertContains(t, got, "type AboutScreen")
	assertNotContains(t, got, "screenRegistrars")
}

func TestStarterScreenRefusesCollisions(t *testing.T) {
	for _, name := range []string{"route", "file", "type"} {
		t.Run(name, func(t *testing.T) {
			main := starterWithMount
			if name == "route" {
				main = strings.Replace(main, `Register("/"`, `Register("/about"`, 1)
			}
			dir := starterScreenTestDir(t, main)
			switch name {
			case "file":
				clitest.WriteFileAll(t, filepath.Join(dir, "screen_about.go"), "package main\n// Owner edits\n")
			case "type":
				clitest.WriteFileAll(t, filepath.Join(dir, "existing.go"), "package main\ntype AboutScreen struct{}\n")
			}
			if status, _ := runStarterScreen(t, "about"); status != 1 {
				t.Fatalf("expected conflict; exit %d", status)
			}
			if clitest.ReadFile(t, dir, "main.go") != main {
				t.Fatal("conflict altered main.go")
			}
			assertStarterCollisionFile(t, dir, name == "file")
		})
	}
}

func assertStarterCollisionFile(t *testing.T, dir string, existed bool) {
	t.Helper()
	if existed {
		if clitest.ReadFile(t, dir, "screen_about.go") != "package main\n// Owner edits\n" {
			t.Fatal("conflict replaced owned screen")
		}
	} else if clitest.FileExists(dir, "screen_about.go") {
		t.Fatal("conflict left a new screen file")
	}
}

func TestStarterScreenUnknownMountStillScaffolds(t *testing.T) {
	main := strings.Replace(starterWithMount, "uihost.New(site)", "uihost.New(customSite)", 1)
	dir := starterScreenTestDir(t, main)
	if status, _ := runStarterScreen(t, "about", "--json"); status != -1 {
		t.Fatalf("exit %d", status)
	}
	if !clitest.FileExists(dir, "screen_about.go") || clitest.ReadFile(t, dir, "main.go") != main {
		t.Fatal("custom mount must receive the new file without altering main.go")
	}
}

func TestStarterScreenPreservesLayoutGuard(t *testing.T) {
	dir := starterScreenTestDir(t, starterWithMount)
	if status, output := runStarterScreen(t, "about"); status != -1 {
		t.Fatalf("generate screen: %d %s", status, output)
	}
	frag := filepath.Join(dir, "fragment.yml")
	clitest.WriteFileAll(t, frag, addScreenFragment())
	for _, tc := range []struct {
		name string
		run  func()
	}{
		{"entity", func() { GenerateScaffoldEntity([]string{"invoices", "--json"}) }},
		{"app --add", func() { GenerateFromAppSpec(GenerateOptions{Spec: frag, add: true, json: true}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status := clitest.CovT_capExit(t, tc.run); status != 1 {
				t.Fatalf("expected init layout refusal, got %d", status)
			}
			if clitest.FileExists(dir, "entities/invoices.go") || clitest.FileExists(dir, "entities/register.go") || clitest.FileExists(dir, "screen_contact.go") {
				t.Fatal("unsupported generator wrote files")
			}
		})
	}
}

func TestStarterScreenRequiresManualRegistrationForNonliteralRoute(t *testing.T) {
	main := strings.Replace(starterWithMount, "func main() {", "const existing = \"/about\"\nfunc main() {", 1)
	main = strings.Replace(main, `Register("/"`, `Register(existing`, 1)
	dir := starterScreenTestDir(t, main)
	status, output := runStarterScreen(t, "about", "--json")
	if status != -1 || !strings.Contains(output, "manual_registration") {
		t.Fatalf("expected a manual registration warning, got %d %s", status, output)
	}
	if !clitest.FileExists(dir, "screen_about.go") || clitest.ReadFile(t, dir, "main.go") != main {
		t.Fatal("must scaffold without shadowing the existing route")
	}
}

func TestStarterScreenRequiresManualRegistrationForRegisterScreen(t *testing.T) {
	main := strings.Replace(starterWithMount, `site.Register("/", &HomeScreen{}, nil)`, `site.RegisterScreen(&app.Screen{Path: "/about", Component: &HomeScreen{}}, nil)`, 1)
	dir := starterScreenTestDir(t, main)
	status, output := runStarterScreen(t, "about", "--json")
	var result struct {
		Manual  string   `json:"manual_registration"`
		Updated []string `json:"updated"`
	}
	err := json.Unmarshal([]byte(output), &result)
	if status != -1 || err != nil || result.Manual != `site.Register("/about", &AboutScreen{}, nil)` || len(result.Updated) != 0 {
		t.Fatalf("expected manual wiring without updates, got %d %s (%v)", status, output, err)
	}
	if !clitest.FileExists(dir, "screen_about.go") || clitest.ReadFile(t, dir, "main.go") != main {
		t.Fatal("scaffolding changed an existing RegisterScreen route")
	}
}

func TestStarterScreenRollsBackWhenMainChanges(t *testing.T) {
	dir := starterScreenTestDir(t, starterWithMount)
	root, err := os.OpenRoot(dir)
	mustNoErr(t, err)
	defer root.Close()
	bp := appspec.AppSpec{Screens: []appspec.AppSpecScreen{{Name: "about", Route: "/about", Type: "page"}}}
	plan, err := planStarterScreen(root, dir, bp)
	if err != nil || plan.mainAfter == nil {
		t.Fatalf("plan not ready: %v", err)
	}
	want := starterWithMount + "\n// An intervening edit.\n"
	clitest.WriteFileAll(t, filepath.Join(dir, "main.go"), want)
	assertErrContains(t, writeStarterScreen(root, ".", plan), "stale plan", "changed while generating")
	if clitest.ReadFile(t, dir, "main.go") != want || clitest.FileExists(dir, "screen_about.go") {
		t.Fatal("failed generation did not roll back cleanly")
	}
}

func TestStarterScreenLockPreventsOverlappingWrites(t *testing.T) {
	switch runtime.GOOS {
	case "darwin", "linux", "freebsd", "netbsd", "openbsd", "dragonfly", "windows":
	default:
		t.Skip("filelock has no backend on this OS")
	}
	dir := starterScreenTestDir(t, starterWithMount)
	root, err := os.OpenRoot(dir)
	mustNoErr(t, err)
	defer root.Close()
	lock, err := lockStarterScreens(root, ".")
	mustNoErr(t, err)
	defer lock.Close()
	if status, _ := runStarterScreen(t, "about"); status != 1 {
		t.Fatalf("overlapping generator was not refused: %d", status)
	}
	if clitest.FileExists(dir, "screen_about.go") || clitest.ReadFile(t, dir, "main.go") != starterWithMount {
		t.Fatal("overlapping generator wrote source files")
	}
	mustNoErr(t, lock.Close())
	for _, name := range []string{"about", "contact"} {
		if status, output := runStarterScreen(t, name); status != -1 {
			t.Fatalf("retry failed: %d %s", status, output)
		}
		if !clitest.FileExists(dir, "screen_"+name+".go") {
			t.Fatalf("missing screen file for %s", name)
		}
	}
	assertContains(t, clitest.ReadFile(t, dir, "main.go"), `Register("/about"`, `Register("/contact"`)
}

func TestStarterScreenDryRunRefusesReadOnlyMain(t *testing.T) {
	dir := starterScreenTestDir(t, starterWithMount)
	mustNoErr(t, os.Chmod(filepath.Join(dir, "main.go"), 0o444))
	if status, _ := runStarterScreen(t, "about", "--dry-run"); status != 1 {
		t.Fatalf("dry run accepted a read-only registration target: %d", status)
	}
	if clitest.FileExists(dir, starterScreenLock) || clitest.FileExists(dir, "screen_about.go") {
		t.Fatal("dry run wrote files")
	}
}
