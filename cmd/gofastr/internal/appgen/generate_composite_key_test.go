package appgen

import (
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework"
	"go/format"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// compositeKeySpec declares an entity keyed on two columns, with a state
// move so the transition methods are generated too.
const compositeKeySpec = `app:
  name: keys
entities:
  - name: enrollments
    crud: true
    public: true
    timestamps: false
    primary_key: [student_id, course_id]
    fields:
      - name: student_id
        type: string
        required: true
      - name: course_id
        type: string
        required: true
      - name: grade
        type: string
      - name: status
        type: enum
        values: [enrolled, done]
        default: enrolled
    states:
      field: status
      initial: [enrolled]
      transitions:
        - key: finish
          from: [enrolled]
          to: done
`

// compositeKeyTestSource drives the generated typed repo, event helper
// and HTTP client for compositeKeySpec against a live app. The key values
// carry a space, a slash and the characters url.PathEscape and
// encodeURIComponent disagree on, so every path and record id is spelled
// the one way the server accepts.
const compositeKeyTestSource = `package integration_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"

	"github.com/DonaldMurillo/gofastr/framework"

	"example.com/keys/gen/entities"
	"example.com/keys/gen/entities/client"
)

func TestCompositeKeys(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	entities.RegisterAll(app)
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	ctx := context.Background()

	var mu sync.Mutex
	var deleted []string
	defer entities.OnEnrollmentsDeleted(app, func(_ context.Context, id string) error {
		mu.Lock()
		defer mu.Unlock()
		deleted = append(deleted, id)
		return nil
	})()

	s, c := "ann lee/1", "x@y!z"
	repo := entities.NewEnrollmentsRepo(app)
	if _, err := repo.Create(ctx, entities.EnrollmentsInput{StudentId: s, CourseId: c, Grade: new("A")}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if got, err := repo.Get(ctx, s, c); err != nil || got.StudentId != s || got.CourseId != c || got.Grade == nil || *got.Grade != "A" {
		t.Fatalf("get = %+v, %v", got, err)
	}
	if got, err := repo.Update(ctx, s, c, entities.EnrollmentsPatch{Grade: new("B")}); err != nil || got.Grade == nil || *got.Grade != "B" {
		t.Fatalf("update = %+v, %v", got, err)
	}
	if ok, err := repo.Exists(ctx, s, c); !ok || err != nil {
		t.Fatalf("exists = %v, %v", ok, err)
	}
	if ok, err := repo.Exists(ctx, s, "other"); ok || err != nil {
		t.Fatalf("exists on a missing key = %v, %v", ok, err)
	}
	if got, err := repo.Transition(ctx, s, c, entities.EnrollmentsMoveFinish); err != nil || got.Status == nil || *got.Status != entities.EnrollmentsStatusDone {
		t.Fatalf("transition = %+v, %v", got, err)
	}
	if _, err := repo.Create(ctx, entities.EnrollmentsInput{StudentId: "r2", CourseId: c}); err != nil {
		t.Fatalf("create r2: %v", err)
	}
	if got, err := repo.BatchUpdate(ctx, []string{entities.EnrollmentsID("r2", c)}, []entities.EnrollmentsPatch{{Grade: new("R")}}); err != nil || len(got) != 1 || got[0].Grade == nil || *got[0].Grade != "R" {
		t.Fatalf("repo batch update = %+v, %v", got, err)
	}
	if err := repo.BatchDelete(ctx, []string{entities.EnrollmentsID("r2", c)}); err != nil {
		t.Fatalf("repo batch delete: %v", err)
	}

	srv := httptest.NewServer(app.Router())
	defer srv.Close()
	api := client.NewClient(srv.URL, nil)
	if got, err := api.GetEnrollments(ctx, s, c); err != nil || got.StudentId != s || got.Grade == nil || *got.Grade != "B" {
		t.Fatalf("client get = %+v, %v", got, err)
	}
	if _, err := api.CreateEnrollments(ctx, client.EnrollmentsInput{StudentId: "s2", CourseId: c}); err != nil {
		t.Fatalf("client create: %v", err)
	}
	if got, err := api.PatchEnrollments(ctx, "s2", c, client.EnrollmentsPatch{Grade: new("C")}); err != nil || got.Grade == nil || *got.Grade != "C" {
		t.Fatalf("client patch = %+v, %v", got, err)
	}
	if got, err := api.UpdateEnrollments(ctx, "s2", c, client.EnrollmentsInput{StudentId: "s2", CourseId: c, Grade: new("D")}); err != nil || got.Grade == nil || *got.Grade != "D" {
		t.Fatalf("client update = %+v, %v", got, err)
	}
	if got, err := api.FinishEnrollments(ctx, "s2", c); err != nil || got.Status == nil || *got.Status != "done" {
		t.Fatalf("client transition = %+v, %v", got, err)
	}
	res, err := api.BatchUpdateEnrollments(ctx, []client.EnrollmentsBatchPatch{{StudentId: "s2", CourseId: c, Grade: new("E")}})
	if err != nil || !res.Committed {
		t.Fatalf("client batch update = %+v, %v", res, err)
	}
	if got, err := api.GetEnrollments(ctx, "s2", c); err != nil || got.Grade == nil || *got.Grade != "E" {
		t.Fatalf("after batch update = %+v, %v", got, err)
	}
	res, err = api.BatchDeleteEnrollments(ctx, []string{client.EnrollmentsID("s2", c)})
	if err != nil || !res.Committed {
		t.Fatalf("client batch delete = %+v, %v", res, err)
	}
	var apiErr *client.APIError
	if _, err := api.GetEnrollments(ctx, "s2", c); !errors.As(err, &apiErr) || apiErr.Status != 404 {
		t.Fatalf("get after batch delete: %v", err)
	}
	if err := api.DeleteEnrollments(ctx, s, c); err != nil {
		t.Fatalf("client delete: %v", err)
	}

	want := []string{entities.EnrollmentsID("r2", c), entities.EnrollmentsID("s2", c), entities.EnrollmentsID(s, c)}
	if want[2] != client.EnrollmentsID(s, c) || want[2] != framework.JoinKey([]string{s, c}) {
		t.Fatalf("record ids disagree: typed %q, client %q", want[2], client.EnrollmentsID(s, c))
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		got := slices.Clone(deleted)
		mu.Unlock()
		slices.Sort(got)
		slices.Sort(want)
		if slices.Equal(got, want) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("OnEnrollmentsDeleted ids = %q, want %q", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestCompositeKeyCLI drives the generated CLI's record verbs, which take
// one positional argument per key column, against a live app.
func TestCompositeKeyCLI(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware(), framework.WithAPIPrefix("/api"))
	entities.RegisterAll(app)
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	srv := httptest.NewServer(app.Router())
	defer srv.Close()

	bin := filepath.Join(t.TempDir(), "keys")
	if out, err := exec.Command("go", "build", "-o", bin, "example.com/keys/gen/cmd/keys").CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, out)
	}
	home := t.TempDir()
	run := func(args ...string) (map[string]any, error) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"), "KEYS_URL="+srv.URL)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return nil, errors.New(err.Error() + ": " + string(out))
		}
		var row map[string]any
		_ = json.Unmarshal(out, &row)
		return row, nil
	}
	must := func(args ...string) map[string]any {
		t.Helper()
		row, err := run(args...)
		if err != nil {
			t.Fatalf("keys %q: %v", args, err)
		}
		return row
	}

	s, c := "ann lee/1", "x@y!z"
	body, _ := json.Marshal(map[string]string{"student_id": s, "course_id": c, "grade": "A"})
	must("enrollments", "create", "--json", string(body))
	if row := must("enrollments", "get", s, c); row["studentId"] != s || row["grade"] != "A" {
		t.Fatalf("get = %v", row)
	}
	if row := must("enrollments", "patch", s, c, "--grade", "B"); row["grade"] != "B" {
		t.Fatalf("patch = %v", row)
	}
	// The path names the record: patch offers no flag for a key column.
	if _, err := run("enrollments", "patch", s, c, "--student-id", "x"); err == nil || !strings.Contains(err.Error(), "student-id") {
		t.Fatalf("patch --student-id = %v, want an unknown-flag refusal", err)
	}
	body, _ = json.Marshal(map[string]string{"student_id": s, "course_id": c, "grade": "C"})
	if row := must("enrollments", "update", s, c, "--json", string(body)); row["grade"] != "C" {
		t.Fatalf("update = %v", row)
	}
	if row := must("enrollments", "finish", s, c); row["status"] != "done" {
		t.Fatalf("finish = %v", row)
	}
	must("enrollments", "batch-delete", entities.EnrollmentsID(s, c))
	if _, err := run("enrollments", "get", s, c); err == nil {
		t.Fatalf("get after batch-delete succeeded")
	}
	must("enrollments", "create", "--student-id", "bo", "--course-id", "c/2")
	must("enrollments", "delete", "bo", "c/2")
	if _, err := run("enrollments", "get", "bo", "c/2"); err == nil {
		t.Fatalf("get after delete succeeded")
	}
	cmd := exec.Command(bin, "enrollments", "get", s)
	cmd.Env = append(os.Environ(), "HOME="+home, "KEYS_URL="+srv.URL)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(out), "usage: keys enrollments get <student_id> <course_id>") {
		t.Fatalf("get with one of two key values = %v: %s", err, out)
	}
}
`

// TestCompositeKeyRoundTrip generates an app whose entity has a composite
// primary key and runs compositeKeyTestSource against the emitted repo,
// event helper and HTTP client.
func TestCompositeKeyRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a generated module; skipped under -short")
	}
	clitest.VariantBuild(t, "cmd/gofastr/internal/appgen/generate.go", "cmd/gofastr/internal/appgen/generate_typed.go",
		"cmd/gofastr/internal/appgen/generate_repo.go", "cmd/gofastr/internal/appgen/generate_keys.go", "cmd/gofastr/internal/appgen/generate_client.go",
		"cmd/gofastr/internal/appgen/generate_composite_key_test.go")
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	mustNoErr(t, err)
	dir := t.TempDir()
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	mustNoErr(t, err, "repoGoVersion")
	goMod := "module example.com/keys\n\ngo " + goVersion + "\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\n\nreplace github.com/DonaldMurillo/gofastr => " + repoRoot + "\n"
	mustWriteFile(t, filepath.Join(dir, "go.mod"), goMod)
	mustNoErr(t, clitest.CopyGoSum(repoRoot, dir), "copy go.sum")
	mustWriteFile(t, filepath.Join(dir, "gofastr.yml"), compositeKeySpec)
	oldWD, err := os.Getwd()
	mustNoErr(t, err)
	defer os.Chdir(oldWD)
	mustNoErr(t, os.Chdir(dir))
	RunGenerateApp([]string{"gofastr.yml", "--out=gen"})
	mustNoErr(t, os.Chdir(filepath.Join(dir, "gen")))
	RunGenerateCLI([]string{"--binary=keys"})
	mustNoErr(t, os.Chdir(dir))
	mustWriteFile(t, filepath.Join(dir, "integration", "keys_integration_test.go"), compositeKeyTestSource)
	cmd := exec.Command("go", "test", "-mod=mod", "-count=1", "./integration/...")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated composite-key integration failed: %v\n%s", err, out)
	}
}

func stageDecls() []framework.EntityDeclaration {
	return []framework.EntityDeclaration{{
		Name:  "visits",
		Table: "visits",
		Fields: []framework.FieldDeclaration{
			{Name: "stage", Type: "string"},
			{Name: "stage_in", Type: "string"},
			{Name: "title", Type: "string"},
		},
	}}
}

func TestRenderCLI_CollidingInFlagRefused(t *testing.T) {
	t.Parallel()
	_, err := buildCLISpec(stageDecls(), CliOptions{OutDir: "cli", Binary: "myapp", verbs: "list"}, "example.com/app/entities/client")
	assertErrContains(t, err, "buildCLISpec", `fields "stage" and "stage_in" both derive CLI flag --stage-in`)
}

func TestSDKReadmesNameCollidingKeys(t *testing.T) {
	t.Parallel()
	spec, err := buildSDKSpec(stageDecls(), &SdkOptions{name: "app"})
	mustNoErr(t, err)
	for _, md := range []string{renderSDKGoReadme(spec), renderSDKJSReadme(spec)} {
		assertContains(t, md, "`stage_in` on `visits`: send `stage_in[eq]`", "or `stage[in]`")
	}
	plain, err := buildSDKSpec([]framework.EntityDeclaration{{
		Name: "posts", Table: "posts",
		Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}},
	}}, &SdkOptions{name: "app"})
	mustNoErr(t, err)
	for _, md := range []string{renderSDKGoReadme(plain), renderSDKJSReadme(plain)} {
		assertNotContains(t, md, "operator word in")
	}
}

func TestOAKebabSplitsBracketOperator(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"x[in]": "x-in", "x_in[eq]": "x-in-eq", "created_at[gte]": "created-at-gte"} {
		if got := oaKebab(in); got != want || !oaValidFlag(got) {
			t.Errorf("oaKebab(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSDKReadmesNameControlNamedFields(t *testing.T) {
	t.Parallel()
	spec, err := buildSDKSpec([]framework.EntityDeclaration{{
		Name: "transfers", Table: "transfers",
		Fields: []framework.FieldDeclaration{{Name: "direction", Type: "string"}, {Name: "title", Type: "string"}},
	}}, &SdkOptions{name: "app"})
	mustNoErr(t, err)
	for _, md := range []string{renderSDKGoReadme(spec), renderSDKJSReadme(spec)} {
		assertContains(t, md, "- `direction` on `transfers`: send `direction[eq]`")
	}
	live, err := buildSDKSpec([]framework.EntityDeclaration{{
		Name: "feeds", Table: "feeds",
		Fields: []framework.FieldDeclaration{{Name: "stream", Type: "bool"}},
	}}, &SdkOptions{name: "app"})
	mustNoErr(t, err)
	assertContains(t, renderSDKJSReadme(live), `[feedsFields.stream + "[eq]"]`)
}

func TestSDKReadmesSkipNoQueryControlField(t *testing.T) {
	t.Parallel()
	spec, err := buildSDKSpec([]framework.EntityDeclaration{{
		Name: "transfers", Table: "transfers",
		Fields: []framework.FieldDeclaration{{Name: "direction", Type: "string", NoQuery: true}},
	}}, &SdkOptions{name: "app"})
	mustNoErr(t, err)
	assertNotContains(t, renderSDKGoReadme(spec), "direction[eq]")
}

func counterDecl() framework.EntityDeclaration {
	return framework.EntityDeclaration{
		Name:  "counters",
		Table: "counters",
		Fields: []framework.FieldDeclaration{
			{Name: "id", Type: "int", AutoGenerate: "increment"},
			{Name: "label", Type: "string", Required: true},
		},
	}
}

func TestClientTypesIntID(t *testing.T) {
	t.Parallel()
	src, err := format.Source([]byte(renderClient([]framework.EntityDeclaration{counterDecl()})))
	mustNoErr(t, err)
	if !regexp.MustCompile("\tID +int +`json:\"id\"`").Match(src) {
		t.Errorf("client does not type the id int:\n%s", src)
	}
	assertContains(t, string(src),
		"func (c *Client) GetCounters(ctx context.Context, id int) (Counters, error)",
		"func (c *Client) DeleteCounters(ctx context.Context, id int) error",
		`"/counters/"+strconv.Itoa(id)`,
		"func (c *Client) BatchDeleteCounters(ctx context.Context, ids []int)",
		"\t\"strconv\"\n",
	)
	assertContains(t, renderEntityModel(counterDecl()), "ID int `json:\"id\"`")

	opts := SdkOptions{name: "myapp", sdkVersion: "1.0.0"}
	spec, err := buildSDKSpec([]framework.EntityDeclaration{counterDecl()}, &opts)
	mustNoErr(t, err)
	assertFileContains(t, filesByName(renderSDKJSFiles(spec)), "client.d.ts",
		"  id: number | string;\n",
		"Resource<Counters, CountersInput, CountersPatch, number | string, { id: number | string }>",
	)
}

// goStructBody returns the field lines of `type name struct { ... }` in
// src, or "" when src declares no such struct.
func goStructBody(src, name string) string {
	_, rest, ok := strings.Cut(src, "type "+name+" struct {\n")
	if !ok {
		return ""
	}
	body, _, _ := strings.Cut(rest, "\n}")
	return body
}

func TestCompositeKeyWriteShapes(t *testing.T) {
	t.Parallel()
	decl := framework.EntityDeclaration{
		Name:       "enrollments",
		PrimaryKey: []string{"student_id", "course_id"},
		Fields: []framework.FieldDeclaration{
			{Name: "student_id", Type: "string", Required: true},
			{Name: "course_id", Type: "string", Required: true},
			{Name: "grade", Type: "string"},
		},
	}
	client := renderClient([]framework.EntityDeclaration{decl})
	typed := renderEntityWriteShapes(decl, nil)
	for _, c := range []struct{ src, name, want string }{
		{client, "EnrollmentsPatch", "\tGrade *string `json:\"grade,omitempty\"`"},
		{typed, "EnrollmentsPatch", "\tGrade *string `json:\"grade,omitempty\"`"},
		{client, "EnrollmentsInput", "\tStudentId string `json:\"studentId\"`\n\tCourseId string `json:\"courseId\"`\n\tGrade *string `json:\"grade,omitempty\"`"},
		{typed, "EnrollmentsInput", "\tStudentId string `json:\"studentId\"`\n\tCourseId string `json:\"courseId\"`\n\tGrade *string `json:\"grade,omitempty\"`"},
		{client, "EnrollmentsBatchPatch", "\tStudentId string `json:\"studentId\"`\n\tCourseId string `json:\"courseId\"`\n\tGrade *string `json:\"grade,omitempty\"`"},
	} {
		if got := goStructBody(c.src, c.name); got != c.want {
			t.Errorf("%s =\n%s\nwant\n%s", c.name, got, c.want)
		}
	}
	spec := sdkSpec{
		App: "app", SDKVersion: "0.0.0", GofastrVersion: "dev", Module: "local/app-sdk",
		Decls:    []framework.EntityDeclaration{decl},
		Entities: []cliEntity{buildEntityModel(decl, cliVerbs)},
	}
	assertFileContains(t, filesByName(renderSDKJSFiles(spec)), "client.d.ts",
		`export type EnrollmentsPatch = Partial<Omit<EnrollmentsInput, "studentId" | "courseId">>;`,
		`Resource<Enrollments, EnrollmentsInput, EnrollmentsPatch, readonly [studentId: string, courseId: string], { studentId: string; courseId: string }>`,
	)
}

func TestKeyParamsDistinct(t *testing.T) {
	t.Parallel()
	for key, want := range map[string]string{
		"framework,slug": "frameworkKey string, slug string",
		"ctx,ctx_key":    "ctxKey string, ctxKeyKey string",
		"a_b,aB":         "aB string, aBKey string",
	} {
		decl := framework.EntityDeclaration{Name: "things", PrimaryKey: strings.Split(key, ",")}
		if got := goKeyParams(decl); got != want {
			t.Errorf("key %s: params %q, want %q", key, got, want)
		}
	}
}
