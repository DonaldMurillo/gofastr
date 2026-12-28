package appgen

import (
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"go/format"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// renderClient emits a self-contained Go file for the "client" package.
// Verify the expected types and methods land in the output.
func TestRenderClient_StructsAndMethods(t *testing.T) {
	t.Parallel()
	crud := true
	tsOff := false
	out := renderClient([]framework.EntityDeclaration{{Scope: &framework.ScopeDeclaration{}, Pagination: &framework.PaginationDeclaration{}, Name: "posts",
		Table: "posts", Exposure: &framework.ExposureDeclaration{CRUD: &crud}, Timestamps: &tsOff,
		Fields: []framework.FieldDeclaration{
			{Name: "title", Type: "string", Required: true},
			{Name: "views", Type: "int"},
			{Name: "published", Type: "bool"},
		},
	}})
	wants := []string{
		"package client",
		"type Client struct",
		"func NewClient(baseURL string, httpClient *http.Client)",
		"type Posts struct",
		"type PostsInput struct",
		"func (c *Client) doSingleJSON(",
		"type PostsListResponse struct",
		"func (c *Client) ListPosts(",
		"func (c *Client) GetPosts(",
		"func (c *Client) CreatePosts(",
		"func (c *Client) UpdatePosts(",
		"func (c *Client) PatchPosts(",
		"func (c *Client) DeletePosts(",
		`Title string `,
		`Views *int `, // optional in the read shape
		`Published *bool `,
		`/posts`, // route path
	}
	for _, w := range wants {
		assertContains(t, out, w)
	}
}

// Custom table name must be used as the route, not the entity name.
func TestRenderClient_HonoursCustomTable(t *testing.T) {
	t.Parallel()
	tsOff := false
	out := renderClient([]framework.EntityDeclaration{{
		Name:       "user",
		Table:      "app_users", // intentionally != Name
		Timestamps: &tsOff,
		Fields:     []framework.FieldDeclaration{{Name: "email", Type: "string"}},
	}})
	if !strings.Contains(out, `"/app_users"`) {
		t.Fatalf("client should call /app_users, got:\n%s", out)
	}
	if strings.Contains(out, `"/user"`) {
		t.Fatalf("client should NOT call /user; got:\n%s", out)
	}
}

// PATCH must distinguish "field absent" from "field set to its zero value"
// (false, 0, ""). A value-typed Input with json:",omitempty" cannot: both
// cases marshal away. The generator must emit a dedicated <Entity>Patch
// struct whose fields are pointers: nil omits the field, a non-nil pointer
// sets it even when it points at a zero value. Patch<Entity> takes it.
func TestRenderClient_PatchStructUsesPointers(t *testing.T) {
	t.Parallel()
	crud := true
	tsOff := false
	out := renderClient([]framework.EntityDeclaration{{Scope: &framework.ScopeDeclaration{}, Pagination: &framework.PaginationDeclaration{}, Name: "posts",
		Table: "posts", Exposure: &framework.ExposureDeclaration{CRUD: &crud}, Timestamps: &tsOff,
		Fields: []framework.FieldDeclaration{
			{Name: "title", Type: "string", Required: true},
			{Name: "views", Type: "int"},
			{Name: "published", Type: "bool"},
		},
	}})
	wants := []string{
		"type PostsPatch struct",
		"Title *string ",
		"Views *int ",
		"Published *bool ",
		"func (c *Client) PatchPosts(ctx context.Context, id string, body PostsPatch)",
	}
	for _, w := range wants {
		assertContains(t, out, w)
	}
	// The create/update Input keeps the required field as a value; the
	// optional one is a pointer there too (omitted takes the default).
	assertContains(t, out, "Title string ", "Views *int ")
}

// A CLI or script authenticates with a scoped API token (battery/auth PAT),
// so the generated client must carry an optional bearer token: a Token field
// on Client, sent as "Authorization: Bearer <token>" on every request when
// set. NewClient's signature stays unchanged (struct-literal callers keep
// compiling; token is opt-in via c.Token = ...).
func TestRenderClient_TokenBearerHeader(t *testing.T) {
	t.Parallel()
	tsOff := false
	out := renderClient([]framework.EntityDeclaration{{
		Name:       "posts",
		Table:      "posts",
		Timestamps: &tsOff,
		Fields:     []framework.FieldDeclaration{{Name: "title", Type: "string"}},
	}})
	wants := []string{
		"Token   string", // gofmt-aligned struct field
		`req.Header.Set("Authorization", "Bearer "+c.Token)`,
	}
	for _, w := range wants {
		assertContains(t, out, w)
	}
	assertContains(t, out, "func NewClient(baseURL string, httpClient *http.Client)")
}

// Do is the exported raw escape hatch: custom endpoints and presence-faithful
// map bodies (a typed Input's omitempty drops explicit zero values) go
// through it with the same base URL, token, and error handling.
func TestRenderClient_ExportedDoEscapeHatch(t *testing.T) {
	t.Parallel()
	tsOff := false
	out := renderClient([]framework.EntityDeclaration{{
		Name:       "posts",
		Table:      "posts",
		Timestamps: &tsOff,
		Fields:     []framework.FieldDeclaration{{Name: "title", Type: "string"}},
	}})
	assertContains(t, out, "func (c *Client) Do(ctx context.Context, method, path string, body, out any) error")
}

// The _batch endpoints are part of the CRUD surface, so the generated client
// must cover them: BatchCreate (value inputs), BatchUpdate (id + pointer
// fields, mirroring the PATCH presence semantics), BatchDelete (ids), all
// returning the shared {committed, results[]} envelope.
func TestRenderClient_BatchMethods(t *testing.T) {
	t.Parallel()
	tsOff := false
	out := renderClient([]framework.EntityDeclaration{{
		Name:       "posts",
		Table:      "posts",
		Timestamps: &tsOff,
		Fields: []framework.FieldDeclaration{
			{Name: "title", Type: "string"},
			{Name: "published", Type: "bool"},
		},
	}})
	wants := []string{
		"type BatchResult struct",
		"type BatchResponse struct",
		"type PostsBatchPatch struct",
		"ID string `json:\"id\"`",
		"func (c *Client) BatchCreatePosts(ctx context.Context, items []PostsInput) (BatchResponse, error)",
		"func (c *Client) BatchUpdatePosts(ctx context.Context, items []PostsBatchPatch) (BatchResponse, error)",
		"func (c *Client) BatchDeletePosts(ctx context.Context, ids []string) (BatchResponse, error)",
		`"/posts/_batch"`,
	}
	for _, w := range wants {
		assertContains(t, out, w)
	}
}

// Every entity mounts a GET {path}/_events SSE feed; the generated client
// exposes it as Watch<Entity>: a blocking loop that parses event:/data:
// frames and hands each to the callback until ctx cancels, the stream ends,
// or the callback errors.
func TestRenderClient_WatchSSE(t *testing.T) {
	t.Parallel()
	tsOff := false
	out := renderClient([]framework.EntityDeclaration{{
		Name:       "posts",
		Table:      "posts",
		Timestamps: &tsOff,
		Fields:     []framework.FieldDeclaration{{Name: "title", Type: "string"}},
	}})
	wants := []string{
		"func (c *Client) WatchPosts(ctx context.Context, fn func(event string, data []byte) error) error",
		`"/posts/_events"`,
		"func (c *Client) watchSSE(",
		`"text/event-stream"`,
	}
	for _, w := range wants {
		assertContains(t, out, w)
	}
}

// integrationTestSource is the Go test that gets dropped into the temp module
// to drive the generated client against a real httptest server. Kept as a
// raw constant (with %s placeholders intentionally avoided, since the file is
// self-contained and references the generated package via the temp module's
// own import path "example.com/cli/gen/entities/client").
const integrationTestSource = `package integration_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"

	gen "example.com/cli/gen/entities/client"
)

// TestGeneratedClient_RoundTrip stands up the same entity the generator was
// run against, points the generated client at it, and exercises every CRUD
// method. Anything that drifts between server contract and generated
// client shows up here.
func TestGeneratedClient_RoundTrip(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	// One connection = one database: a pooled :memory: DSN hands each new
	// pool connection an empty schema, and this test runs an SSE watch
	// concurrently with creates.
	db.SetMaxOpenConns(1)
	defer db.Close()

	app := framework.NewApp(
		framework.WithDB(db),
		framework.WithoutDefaultMiddleware(),
	)
	app.Entity("posts", framework.EntityConfig{
		Table:    "posts",
		Exposure: &framework.ExposureConfig{Public: true},
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "views", Type: schema.Int},
			{Name: "published", Type: schema.Bool, Default: true},
		},
	}.WithTimestamps(false))
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("automigrate: %v", err)
	}

	srv := httptest.NewServer(app.Router())
	defer srv.Close()

	ctx := context.Background()
	c := gen.NewClient(srv.URL, nil)

	// published defaults to true: an Input naming false must store false.
	created, err := c.CreatePosts(ctx, gen.PostsInput{Title: "hello", Views: new(1), Published: new(false)})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.Title != "hello" || created.ID == "" || created.Published == nil || *created.Published {
		t.Fatalf("create round-trip lost data: %+v", created)
	}

	got, err := c.GetPosts(ctx, created.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.ID != created.ID {
		t.Fatalf("get returned wrong row: %+v", got)
	}

	updated, err := c.UpdatePosts(ctx, created.ID, gen.PostsInput{Title: "edited", Views: new(99)})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Title != "edited" || updated.Views == nil || *updated.Views != 99 {
		t.Fatalf("update did not persist: %+v", updated)
	}

	patched, err := c.PatchPosts(ctx, created.ID, gen.PostsPatch{
		Views:     new(0),   // was 99 → set to zero value
		Published: new(false), // set bool to its zero value
	})
	if err != nil {
		t.Fatalf("patch: %v", err)
	}
	// PATCH must set fields to their zero values (0, false). A value-typed
	// Input with json:",omitempty" cannot express this: both "absent" and
	// "set to zero" marshal away, so the server would see an empty body.
	// The pointer-based Patch keeps non-nil pointers even when they point at
	// a zero value, so the server applies the update. Title is left nil here
	// (untouched) and must stay "edited".
	if patched.Title != "edited" || patched.Views == nil || *patched.Views != 0 || patched.Published == nil || *patched.Published {
		t.Fatalf("patch did not set zero values / preserve untouched fields: %+v", patched)
	}

	list, err := c.ListPosts(ctx, nil)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if list.Total != 1 {
		t.Fatalf("expected total=1, got %d", list.Total)
	}
	if len(list.Data) != 1 || list.Data[0].Title != "edited" {
		t.Fatalf("list payload mismatch: %+v", list)
	}

	if err := c.DeletePosts(ctx, created.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	after, err := c.ListPosts(ctx, nil)
	if err != nil {
		t.Fatalf("list after delete: %v", err)
	}
	if after.Total != 0 {
		t.Fatalf("expected empty after delete, got %d", after.Total)
	}

	// _batch round-trip: create two atomically, patch one, verify a
	// validation failure rolls back (returned as Committed=false, not an
	// error), delete both.
	bc, err := c.BatchCreatePosts(ctx, []gen.PostsInput{{Title: "b1"}, {Title: "b2", Views: new(5)}})
	if err != nil {
		t.Fatalf("batch create: %v", err)
	}
	if !bc.Committed || len(bc.Results) != 2 {
		t.Fatalf("batch create: %+v", bc)
	}
	id1, _ := bc.Results[0].Data["id"].(string)
	id2, _ := bc.Results[1].Data["id"].(string)
	if id1 == "" || id2 == "" {
		t.Fatalf("batch create ids missing: %+v", bc.Results)
	}

	bu, err := c.BatchUpdatePosts(ctx, []gen.PostsBatchPatch{{ID: id1, Views: new(7)}})
	if err != nil {
		t.Fatalf("batch update: %v", err)
	}
	if !bu.Committed {
		t.Fatalf("batch update: %+v", bu)
	}

	rb, err := c.BatchCreatePosts(ctx, []gen.PostsInput{{Title: "ok"}, {}})
	if err != nil {
		t.Fatalf("batch rollback: %v", err)
	}
	if rb.Committed {
		t.Fatalf("expected rollback, got committed: %+v", rb)
	}

	bd, err := c.BatchDeletePosts(ctx, []string{id1, id2})
	if err != nil {
		t.Fatalf("batch delete: %v", err)
	}
	if !bd.Committed {
		t.Fatalf("batch delete: %+v", bd)
	}
	final, err := c.ListPosts(ctx, nil)
	if err != nil {
		t.Fatalf("final list: %v", err)
	}
	if final.Total != 0 {
		t.Fatalf("expected empty after batch delete, got %d", final.Total)
	}

	// Watch: subscribe to the SSE feed, then create until the event lands.
	// Creation retries paper over the subscription attach race without a
	// fixed sleep.
	wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	events := make(chan string, 1)
	go func() {
		_ = c.WatchPosts(wctx, func(event string, _ []byte) error {
			select {
			case events <- event:
			default:
			}
			return context.Canceled // one event is enough
		})
	}()
	var gotEvent string
poll:
	for i := 0; i < 50; i++ {
		if _, err := c.CreatePosts(ctx, gen.PostsInput{Title: "sse"}); err != nil {
			t.Fatalf("create for sse: %v", err)
		}
		select {
		case gotEvent = <-events:
			break poll
		case <-time.After(200 * time.Millisecond):
		case <-wctx.Done():
			break poll
		}
	}
	if gotEvent != "entity.created" {
		t.Fatalf("expected entity.created via watch, got %q", gotEvent)
	}
}

// TestGeneratedClient_JSONArray stores an array in a JSON field: the server
// keeps any JSON value there, so one such row must not fail the list.
func TestGeneratedClient_JSONArray(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	app.Entity("prefs", framework.EntityConfig{
		Table:    "prefs",
		Exposure: &framework.ExposureConfig{Public: true},
		Fields: []schema.Field{
			{Name: "label", Type: schema.String},
			{Name: "meta", Type: schema.JSON},
		},
	}.WithTimestamps(false))
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	srv := httptest.NewServer(app.Router())
	defer srv.Close()

	ctx := context.Background()
	c := gen.NewClient(srv.URL, nil)
	if err := c.Do(ctx, "POST", "/prefs", map[string]any{"label": "raw", "meta": []any{1, 2}}, nil); err != nil {
		t.Fatalf("raw create: %v", err)
	}
	if _, err := c.CreatePrefs(ctx, gen.PrefsInput{Label: new("typed"), Meta: new(any([]string{"a"}))}); err != nil {
		t.Fatalf("typed create: %v", err)
	}
	list, err := c.ListPrefs(ctx, url.Values{"sort": {"label"}})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list.Data) != 2 || fmt.Sprint(list.Data[0].Meta) != "[1 2]" || fmt.Sprint(list.Data[1].Meta) != "[a]" {
		t.Fatalf("list lost the arrays: %+v", list.Data)
	}
}

// TestGeneratedClient_IntID drives an entity keyed on a declared integer
// id the database assigns: the server answers it as a JSON number, so a
// string-typed ID fails the decode after the row is saved.
func TestGeneratedClient_IntID(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	app.Entity("counters", framework.EntityConfig{
		Table:    "counters",
		Exposure: &framework.ExposureConfig{Public: true},
		Fields: []schema.Field{
			{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement},
			{Name: "label", Type: schema.String, Required: true},
		},
	}.WithTimestamps(false))
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	srv := httptest.NewServer(app.Router())
	defer srv.Close()

	ctx := context.Background()
	c := gen.NewClient(srv.URL, nil)
	created, err := c.CreateCounters(ctx, gen.CountersInput{Label: "one"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.ID == 0 {
		t.Fatalf("create returned no id: %+v", created)
	}
	got, err := c.GetCounters(ctx, created.ID)
	if err != nil || got.ID != created.ID {
		t.Fatalf("get: %+v, %v", got, err)
	}
	patched, err := c.PatchCounters(ctx, created.ID, gen.CountersPatch{Label: new("two")})
	if err != nil || patched.Label != "two" {
		t.Fatalf("patch: %+v, %v", patched, err)
	}
	list, err := c.ListCounters(ctx, nil)
	if err != nil || len(list.Data) != 1 || list.Data[0].ID != created.ID {
		t.Fatalf("list: %+v, %v", list, err)
	}
	if bu, err := c.BatchUpdateCounters(ctx, []gen.CountersBatchPatch{{ID: created.ID, Label: new("three")}}); err != nil || !bu.Committed {
		t.Fatalf("batch update: %+v, %v", bu, err)
	}
	if bd, err := c.BatchDeleteCounters(ctx, []int{created.ID}); err != nil || !bd.Committed {
		t.Fatalf("batch delete: %+v, %v", bd, err)
	}
}

`

// TestGenerateClient_RoundTripAgainstLiveServer runs the full pipeline:
// generate the client against a fixture entity, drop a test file in the temp
// module that boots a framework server in-process and calls every CRUD
// method, then run `go test`. Anything that drifts between server contract
// and generated client surfaces here.
func TestGenerateClient_RoundTripAgainstLiveServer(t *testing.T) {
	// The source this test compiles reads the generated structs field by
	// field, so a change to what the emitters write breaks its build. Run
	// it when one of them or this file changes, not only on a full run:
	// v0.97's pointer read shapes left it red on main because the pull
	// request never built it.
	clitest.VariantBuild(t, "cmd/gofastr/internal/appgen/generate_client.go",
		"cmd/gofastr/internal/appgen/generate_client_test.go")
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	mustNoErr(t, err)
	dir := t.TempDir()
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	mustNoErr(t, err, "repoGoVersion")
	goMod := "module example.com/cli\n\ngo " + goVersion + "\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\n\nreplace github.com/DonaldMurillo/gofastr => " + repoRoot + "\n"
	mustNoErr(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644))
	mustNoErr(t, clitest.CopyGoSum(repoRoot, dir), "copy go.sum")
	if err := os.WriteFile(filepath.Join(dir, "gofastr.yml"), []byte(`app:
  name: cli
entities:
  - name: posts
    crud: true
    public: true
    fields:
      - name: title
        type: string
        required: true
      - name: views
        type: int
      - name: published
        type: bool
  - name: counters
    crud: true
    public: true
    fields:
      - name: id
        type: int
        auto_generate: increment
      - name: label
        type: string
        required: true
  - name: prefs
    crud: true
    public: true
    fields:
      - name: label
        type: string
      - name: meta
        type: json
`), 0o644); err != nil {
		t.Fatal(err)
	}
	oldWD, err := os.Getwd()
	mustNoErr(t, err)
	defer os.Chdir(oldWD)
	mustNoErr(t, os.Chdir(dir))
	RunGenerateApp([]string{"gofastr.yml", "--out=gen"})

	// Drop the integration test file into its own package directory.
	itDir := filepath.Join(dir, "integration")
	mustNoErr(t, os.MkdirAll(itDir, 0o755))
	if err := os.WriteFile(filepath.Join(itDir, "client_integration_test.go"),
		[]byte(integrationTestSource), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "test", "-mod=mod", "-count=1", "./integration/...")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated client integration failed: %v\n%s", err, out)
	}
}

// End-to-end: write a tiny entity, run generateProject, and confirm the
// generated client/ subpackage compiles against the framework stdlib.
func TestGenerateClient_E2EBuildsCleanly(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	mustNoErr(t, err)
	dir := t.TempDir()
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	mustNoErr(t, err, "repoGoVersion")
	goMod := "module example.com/cli\n\ngo " + goVersion + "\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\n\nreplace github.com/DonaldMurillo/gofastr => " + repoRoot + "\n"
	mustNoErr(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644))
	mustNoErr(t, clitest.CopyGoSum(repoRoot, dir), "copy go.sum")
	if err := os.WriteFile(filepath.Join(dir, "gofastr.yml"), []byte(`app:
  name: cli
entities:
  - name: posts
    crud: true
    public: true
    fields:
      - name: title
        type: string
        required: true
      - name: views
        type: int
`), 0o644); err != nil {
		t.Fatal(err)
	}
	oldWD, err := os.Getwd()
	mustNoErr(t, err)
	defer os.Chdir(oldWD)
	mustNoErr(t, os.Chdir(dir))
	RunGenerateApp([]string{"gofastr.yml", "--out=gen"})
	clientPath := filepath.Join(dir, "gen", "entities", "client", "client.go")
	assertPathExists(t, clientPath)

	// Client only uses the stdlib so no go mod tidy needed, but the parent
	// module needs a clean go.sum for the build resolver.
	cmd := exec.Command("go", "build", "./gen/entities/client")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated client did not build: %v\n%s", err, out)
	}
}

// relationDecodeTest decodes the bodies a gofastr server sends for a
// relation field, recorded off GET /api/posts: the key, the record that
// ?include=author_id puts in its place (the derived BelongsTo shares the
// field's name), null, and the number Postgres sends for an int key.
const relationDecodeTest = `package client

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRelationDecode(t *testing.T) {
	t.Parallel()
	var list PostsListResponse
	body := ` + "`" + `{"data":[{"id":"n1","authorId":"o1","title":"a"},
		{"id":"n2","authorId":{"createdAt":null,"email":"a@example.com","id":"o1"},"title":"b"},
		{"id":"n3","authorId":null,"title":"c"},
		{"id":"n4","authorId":7,"title":"d"}],"total":4}` + "`" + `
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	deref := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	got := []string{deref(list.Data[0].AuthorId), deref(list.Data[1].AuthorId), deref(list.Data[2].AuthorId), deref(list.Data[3].AuthorId)}
	if strings.Join(got, ",") != "o1,o1,,7" || list.Data[2].AuthorId != nil || *list.Data[1].Title != "b" {
		t.Fatalf("authorId = %q, rows %+v", got, list.Data)
	}
	if rec := string(list.Data[1].Included["authorId"]); !strings.Contains(rec, "a@example.com") {
		t.Errorf("the included author is not kept: %q", rec)
	}
	if list.Data[0].Included != nil {
		t.Errorf("a plain key expanded to %v", list.Data[0].Included)
	}
	out, err := json.Marshal(list.Data[1])
	if err != nil || !strings.Contains(string(out), ` + "`" + `"authorId":"o1"` + "`" + `) {
		t.Errorf("re-encoded row = %s, %v", out, err)
	}
	// An explicit null into a reused struct clears what the previous
	// decode left: the row must not keep a relation the server removed.
	fresh := list.Data[1]
	if err := json.Unmarshal([]byte(` + "`" + `{"id":"n2","authorId":null,"title":"b"}` + "`" + `), &fresh); err != nil {
		t.Fatal(err)
	}
	if fresh.AuthorId != nil {
		t.Errorf("an explicit null kept the previous relation key: %v", *fresh.AuthorId)
	}
	if fresh.Included["authorId"] != nil {
		t.Errorf("an explicit null kept the previous included record: %s", fresh.Included["authorId"])
	}
	// A plain key into a struct an include filled drops the included
	// record too: it described the previous relation, not this one.
	var reused Posts
	if err := json.Unmarshal([]byte(` + "`" + `{"id":"n2","authorId":{"id":"o1","email":"a@example.com"},"title":"b"}` + "`" + `), &reused); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(` + "`" + `{"id":"n2","authorId":"o9","title":"b"}` + "`" + `), &reused); err != nil {
		t.Fatal(err)
	}
	if reused.AuthorId == nil || *reused.AuthorId != "o9" {
		t.Errorf("the plain key did not land: %v", reused.AuthorId)
	}
	if rec := reused.Included["authorId"]; rec != nil {
		t.Errorf("a plain key kept the previous included record: %s", rec)
	}
}
`

// ?include=<relation field> replaces the field's key with the related
// record under the same JSON key, so a client typing it string failed to
// decode the whole response.
func TestGoClientDecodesIncludedRelation(t *testing.T) {
	t.Parallel()
	decls := []framework.EntityDeclaration{
		{Name: "authors", Fields: []framework.FieldDeclaration{{Name: "email", Type: "string"}}},
		{Name: "posts", Fields: []framework.FieldDeclaration{
			{Name: "title", Type: "string"},
			{Name: "author_id", Type: "relation", To: "authors"},
		}},
	}
	runGeneratedClientTest(t, decls, "relation_test.go", relationDecodeTest)
}

// runGeneratedClientTest renders the Go client for decls into a fresh
// module beside src, saved as name, and runs its tests; env replaces the
// process environment when given.
func runGeneratedClientTest(t *testing.T, decls []framework.EntityDeclaration, name, src string, env ...string) {
	t.Helper()
	if env == nil {
		env = os.Environ()
	}
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "go.mod"), "module example.com/client\n\ngo 1.21\n")
	mustWriteFile(t, filepath.Join(dir, "client.go"), renderClient(decls))
	mustWriteFile(t, filepath.Join(dir, name), src)
	cmd := exec.Command("go", "test", "-count=1", ".")
	cmd.Dir = dir
	cmd.Env = append(env, "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated client: %v\n%s", err, out)
	}
}

func TestClientCoreDefaults(t *testing.T) {
	t.Parallel()
	sdk, cli := sdkClientCore.render(), cliSelfClientCore.render()
	assertNotContains(t, sdk, "Timeout:")
	assertContains(t, sdk, "//gofastr:allow(clienttimeout)")
	assertContains(t, cli, "Timeout: 30 * time.Second,")
	assertNotContains(t, cli, "gofastr:allow")
	for _, src := range map[string]string{"sdk": sdk, "cli": cli} {
		assertContains(t, src, "return http.ErrUseLastResponse")
	}
}

const clientNumberTest = `package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const big = "9007199254740993"

func TestClientKeepsBigIntegers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		row := ` + "`" + `{"id":"p1","authorId":"a1","meta":{"n":` + "`" + ` + big + ` + "`" + `}}` + "`" + `
		switch {
		case strings.HasSuffix(r.URL.Path, "/_batch"):
			w.Write([]byte(` + "`" + `{"committed":true,"results":[{"index":0,"data":` + "`" + ` + row + ` + "`" + `}]}` + "`" + `))
		case strings.HasSuffix(r.URL.Path, "/p1"):
			w.Write([]byte(` + "`" + `{"data":` + "`" + ` + row + ` + "`" + `}` + "`" + `))
		default:
			w.Write([]byte(` + "`" + `{"data":[` + "`" + ` + row + ` + "`" + `],"total":1}` + "`" + `))
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL, nil)
	ctx := context.Background()
	check := func(what string, v any) {
		t.Helper()
		out, err := json.Marshal(v)
		if err != nil || !strings.Contains(string(out), big) {
			t.Errorf("%s re-marshals to %s, %v; want %s kept", what, out, err, big)
		}
	}
	got, err := c.GetPosts(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	check("GetPosts", got)
	list, err := c.ListPosts(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	check("ListPosts", list)
	note, err := c.GetNotes(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	check("GetNotes", note)
	batch, err := c.BatchDeleteNotes(ctx, []string{"p1"})
	if err != nil {
		t.Fatal(err)
	}
	check("BatchDeleteNotes", batch)
}
`

func TestClientKeepsBigIntegers(t *testing.T) {
	t.Parallel()
	decls := []framework.EntityDeclaration{
		{Name: "authors", Fields: []framework.FieldDeclaration{{Name: "email", Type: "string"}}},
		{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "meta", Type: "json"}}},
		{Name: "notes", Fields: []framework.FieldDeclaration{
			{Name: "meta", Type: "json"},
			{Name: "author_id", Type: "relation", To: "authors"},
		}},
	}
	runGeneratedClientTest(t, decls, "number_test.go", clientNumberTest)
}

func TestCommentSafeFlattensLineTerminators(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"a\nb", "a\rb", "a\u2028b", "a\u2029b", "a\x00b"} {
		if got := goCommentSafe(in); got != "a b" {
			t.Errorf("goCommentSafe(%q) = %q, want %q", in, got, "a b")
		}
	}
	if got := tsCommentSafe("a*/b\u2028"); strings.Contains(got, "*/") || strings.ContainsRune(got, '\u2028') {
		t.Errorf("tsCommentSafe left a comment end or line terminator: %q", got)
	}
}

func TestCreateInputSendsOnlyRequiredFieldsWithoutDefault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		f    framework.FieldDeclaration
		want bool
	}{
		{framework.FieldDeclaration{Name: "a", Type: "string", Required: true}, true},
		{framework.FieldDeclaration{Name: "b", Type: "string", Required: true, Default: "draft"}, false},
		{framework.FieldDeclaration{Name: "c", Type: "bool"}, false},
	} {
		if got := inputTakesValue(tc.f); got != tc.want {
			t.Errorf("inputTakesValue(%+v) = %v, want %v", tc.f, got, tc.want)
		}
	}
}

func uploadDecl() framework.EntityDeclaration {
	tsOff := false
	return framework.EntityDeclaration{
		Name: "customers", Table: "customers", Timestamps: &tsOff,
		Fields: []framework.FieldDeclaration{
			{Name: "name", Type: "string", Required: true},
			{Name: "plan_tier", Type: "string"},
			{Name: "logo", Type: "image"},
			{Name: "contract", Type: "file", Required: true},
			{Name: "meta", Type: "json"},
			{Name: "preview", Type: "image", ReadOnly: true},
			{Name: "secret_scan", Type: "file", Hidden: true},
		},
	}
}

func TestClientUploadCalls(t *testing.T) {
	t.Parallel()
	src := renderClient([]framework.EntityDeclaration{uploadDecl()})
	formatted, err := format.Source([]byte(src))
	mustNoErr(t, err, "client does not parse")
	out := string(formatted)
	assertContains(t, out,
		"type FilePart struct",
		"func (c *Client) DoMultipart(",
		"type CustomersFiles struct",
		"\tLogo     *FilePart",
		"\tContract *FilePart",
		`"planTier": "plan_tier"`,
		"func (c *Client) CreateCustomersWithFiles(ctx context.Context, body CustomersInput, files CustomersFiles) (Customers, error)",
		"func (c *Client) UpdateCustomersWithFiles(ctx context.Context, id string, body CustomersInput, files CustomersFiles) (Customers, error)",
		"func (c *Client) PatchCustomersWithFiles(ctx context.Context, id string, body CustomersPatch, files CustomersFiles) (Customers, error)",
	)
	for _, slot := range []string{"SecretScan", "Preview"} {
		if regexp.MustCompile(`\b` + slot + `\s+\*FilePart`).MatchString(out) {
			t.Errorf("a hidden or read-only file field must not get an upload slot: %s", slot)
		}
	}
}

func TestClientWithoutUploadsHasNoMultipart(t *testing.T) {
	t.Parallel()
	decl := uploadDecl()
	decl.Fields = slices.DeleteFunc(decl.Fields, func(f framework.FieldDeclaration) bool { return f.Type == "image" || f.Type == "file" })
	assertNotContains(t, renderClient([]framework.EntityDeclaration{decl}), "mime/multipart", "FilePart", "WithFiles")
}

func TestClientUploadGuards(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("compiles the generated client")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	mustNoErr(t, err)
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	mustNoErr(t, err)
	dir := t.TempDir()
	pkg := filepath.Join(dir, "client")
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module example.com/up\n\ngo "+goVersion+"\n")
	clitest.WriteFileAll(t, filepath.Join(pkg, "client.go"), renderClient([]framework.EntityDeclaration{uploadDecl()}))
	clitest.WriteFileAll(t, filepath.Join(pkg, "guard_test.go"), uploadGuardSource)
	cmd := exec.Command("go", "test", "-count=1", "./client/")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated client guards: %v\n%s", err, out)
	}
}

const uploadGuardSource = `package client

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func png(n int64) *FilePart {
	return &FilePart{Name: "logo.png", Body: io.LimitReader(zeros{}, n)}
}

func TestGuards(t *testing.T) {
	var hits atomic.Int32
	parts := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		mr, err := r.MultipartReader()
		if err != nil {
			t.Errorf("not multipart: %v", err)
			return
		}
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			body, _ := io.ReadAll(p)
			parts[p.FormName()] = string(body)
			if len(body) > 64 {
				parts[p.FormName()] = fmt.Sprintf("<%d bytes>", len(body))
			}
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, ` + "`" + `{"data":{"id":"c1","name":"Acme"}}` + "`" + `)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, nil)
	ctx := context.Background()

	for name, tc := range map[string]struct {
		body  CustomersInput
		files CustomersFiles
		want  string
	}{
		"set and sent": {CustomersInput{Name: "a", Logo: new("old.png")}, CustomersFiles{Logo: png(3)}, "not both"},
		"file too big": {CustomersInput{Name: "a"}, CustomersFiles{Logo: png(maxFileBytes + 1)}, "per file"},
		"body too big": {CustomersInput{Name: "a"}, CustomersFiles{Logo: png(maxFileBytes), Contract: png(maxFileBytes)}, "request is over"},
		"control name": {CustomersInput{Name: "a"}, CustomersFiles{Logo: &FilePart{Name: "a\r\nb.png", Body: strings.NewReader("x")}}, "control character"},
		"no body":      {CustomersInput{Name: "a"}, CustomersFiles{Logo: &FilePart{Name: "a.png"}}, "has no Body"},
	} {
		_, err := c.CreateCustomersWithFiles(ctx, tc.body, tc.files)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
	if err := c.DoMultipart(ctx, "POST", "/customers", map[string]any{"na\nme": "x"}, nil, nil); err == nil || !strings.Contains(err.Error(), "control character") {
		t.Errorf("control key: err = %v", err)
	}
	if err := c.DoMultipart(ctx, "PATCH", "/customers/c1", map[string]any{"meta": nil}, map[string]FilePart{"logo": *png(3)}, nil); err == nil || !strings.Contains(err.Error(), "null") {
		t.Errorf("null value: err = %v", err)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("%d refused writes reached the server", n)
	}

	got, err := c.CreateCustomersWithFiles(ctx, CustomersInput{Name: "Acme", PlanTier: new("pro")}, CustomersFiles{
		Logo:     &FilePart{Name: "a.png", Body: strings.NewReader("PNG")},
		Contract: &FilePart{Name: "c.pdf", Body: strings.NewReader("PDF")},
	})
	if err != nil || got.ID != "c1" {
		t.Fatalf("create = %+v, %v", got, err)
	}
	want := map[string]string{"name": "Acme", "plan_tier": "pro", "logo": "PNG", "contract": "PDF"}
	if len(parts) != len(want) {
		t.Errorf("parts = %v, want %v", parts, want)
	}
	for k, v := range want {
		if parts[k] != v {
			t.Errorf("part %s = %q, want %q", k, parts[k], v)
		}
	}
}
`

const clientZeroTest = `package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFailedDecodeReturnsZero(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/feature"):
			w.Write([]byte(` + "`" + `{"id":"p1","title":5}` + "`" + `))
		case r.Method == http.MethodGet && r.URL.Path == "/posts":
			w.Write([]byte(` + "`" + `{"data":[{"id":"p1"}],"total":"x"}` + "`" + `))
		default:
			w.Write([]byte(` + "`" + `{"data":{"id":"p1","title":5}}` + "`" + `))
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL, nil)
	ctx := context.Background()
	records := map[string]func() (Posts, error){
		"GetPosts":     func() (Posts, error) { return c.GetPosts(ctx, "p1") },
		"PublishPosts": func() (Posts, error) { return c.PublishPosts(ctx, "p1") },
		"CreatePostsWithFiles": func() (Posts, error) {
			return c.CreatePostsWithFiles(ctx, PostsInput{Title: "t"}, PostsFiles{Cover: &FilePart{Name: "a.txt", Body: strings.NewReader("a")}})
		},
		"Feature": func() (Posts, error) { return c.Feature(ctx, "p1") },
	}
	for name, call := range records {
		if got, err := call(); err == nil || got != (Posts{}) {
			t.Errorf("%s = %+v, %v; want the zero Posts and a decode error", name, got, err)
		}
	}
	list, err := c.ListPosts(ctx, nil)
	if err == nil || list.Data != nil || list.Total != 0 {
		t.Errorf("ListPosts = %+v, %v; want the zero page and a decode error", list, err)
	}
}
`

func TestClientFailedDecodeReturnsZero(t *testing.T) {
	t.Parallel()
	runGeneratedClientTest(t, clientZeroDecls(), "zero_test.go", clientZeroTest)
}

func clientZeroDecls() []framework.EntityDeclaration {
	return []framework.EntityDeclaration{{
		Name: "posts", Table: "posts",
		Fields: []framework.FieldDeclaration{
			{Name: "title", Type: "string", Required: true},
			{Name: "cover", Type: "file"},
			{Name: "status", Type: "enum", Values: []string{"draft", "live"}, Default: "draft"},
		},
		States: &framework.StatesConfig{Field: "status", Initial: []string{"draft"}, Transitions: []framework.Transition{{Key: "publish", From: []string{"draft"}, To: "live"}}},
		Endpoints: []framework.Endpoint{{Name: "feature", Method: "POST", Path: "{id}/feature", SDK: true, Returns: "posts",
			InputSchema: []schema.Field{{Name: "id", Type: schema.String, Required: true}}}},
	}}
}
