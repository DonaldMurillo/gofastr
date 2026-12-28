package appgen

import (
	"context"
	"database/sql"
	"errors"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const unionCatalog = `{"union":{"screens":{"enrollments_crud":{"enrollment_record":"Ficha de matrícula"}}}}`

//gofastr:test-reads internal/analyzers/ cmd/vettool/
func TestUnionApp(t *testing.T) {
	if testing.Short() {
		t.Skip("generates, vets and boots the union app; skipped under -short")
	}
	dir := unionAppGenerate(t)
	unionAppHasFeatures(t, dir)
	if t.Failed() {
		return
	}
	unionAppAddProbes(t, dir)
	unionAppVets(t, dir)
	unionAppRunsTests(t, dir)
	unionMigrateApplies(t, dir)
}

func unionAppGenerate(t *testing.T) string {
	t.Helper()
	fixture, err := filepath.Abs(filepath.Join("testdata", "union"))
	mustNoErr(t, err)
	dir := t.TempDir()
	repoRoot := initLocalGoMod(t, dir, "example.com/union")
	mustNoErr(t, clitest.CopyGoSum(repoRoot, dir), "copy go.sum")
	mustNoErr(t, os.CopyFS(dir, os.DirFS(fixture)), "copy the union fixture")
	t.Chdir(dir)
	RunGenerateApp([]string{"gofastr.yml"})
	GenerateProject(nil)
	return dir
}

func unionAppHasFeatures(t *testing.T, dir string) {
	t.Helper()
	assertContains(t, unionAppRootSource(t, dir), compositeScreenWants("bookings")...)
	for _, f := range []string{"cmd/union/main.gen.go", "gen/js/client.js", "gen/go/repositories.go", "gen/go/local/repositories.go", "gen/apisdk/go/operations.go", "gen/apisdk/js/client.js", "gen/apisdk/dist/manifest.json"} {
		assertPathExists(t, filepath.Join(dir, f))
	}
	for f, want := range map[string]string{"cmd/union/blog-post.gen.go": `"/blog_post"`, "gen/js/client.js": `"blog_post"`} {
		src := mustReadFile(t, filepath.Join(dir, f))
		assertContains(t, src, want)
		assertNotContains(t, src, `"BlogPost"`)
	}
	ep := strings.Join(strings.Fields(mustReadFile(t, filepath.Join(dir, "entities", "endpoints.gen.go"))), " ")
	assertContains(t, ep, `Title: "Clear a post's cache", ReadOnlyHint: mcp.Bool(false), DestructiveHint: mcp.Bool(false), IdempotentHint: mcp.Bool(true), OpenWorldHint: mcp.Bool(false),`)
}

func unionAppRootSource(t *testing.T, dir string) string {
	t.Helper()
	var src strings.Builder
	matches, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	for _, m := range matches {
		src.WriteString(mustReadFile(t, m))
	}
	return src.String()
}

func unionAppAddProbes(t *testing.T, dir string) {
	t.Helper()
	mustWriteFile(t, filepath.Join(dir, "locales", "es.json"), unionCatalog)
	mustWriteFile(t, filepath.Join(dir, "owned_join_test.go"), ownedJoinProbe)
	mustWriteFile(t, filepath.Join(dir, "edit_save_test.go"), editSaveTest("bookings"))
	mustWriteFile(t, filepath.Join(dir, "int_id_test.go"), intIDProbe)
	mustWriteFile(t, filepath.Join(dir, "stat_check_test.go"), statCheckProbe)
}

func unionAppVets(t *testing.T, dir string) {
	t.Helper()
	vettool, err := clitest.RepoVettool()
	mustNoErr(t, err)
	for _, args := range [][]string{{"vet", "./..."}, {"vet", "-vettool=" + vettool, "./..."}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s over the union app: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	for _, sdkDir := range []string{filepath.Join("gen", "go"), filepath.Join("gen", "apisdk", "go")} {
		for _, args := range [][]string{{"test", "./..."}, {"vet", "-vettool=" + vettool, "./..."}} {
			command := exec.Command("go", args...)
			command.Dir = filepath.Join(dir, sdkDir)
			command.Env = append(os.Environ(), "GOPROXY=off", "GOFLAGS=-mod=mod")
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("generated SDK %s: go %s: %v\n%s", sdkDir, strings.Join(args, " "), err, output)
			}
		}
	}
}

func unionAppRunsTests(t *testing.T, dir string) {
	t.Helper()
	tests := []string{"TestE2E", "TestCatalogsMatchPhrases", "TestOwnedJoinRecord", "TestEditSavesToRecord", "TestIntIDRepo", "TestStatCardCheckedAtBoot", "TestChartCheckedAtBoot", "TestFrameworkColumnStatBoots"}
	cmd := exec.Command("go", "test", "-run", "^("+strings.Join(tests, "|")+")$", "-count=1", "-v", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	out, err := cmd.CombinedOutput()
	mustNoErr(t, err, "the union app's tests failed")
	for _, name := range tests {
		assertContains(t, string(out), "--- PASS: "+name+" ")
	}
}

func unionMigrateApplies(t *testing.T, dir string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "migrate.db")
	run := unionBinary(t, dir, dbPath)
	for i := range 2 {
		out, code := run("migrate")
		if code != 0 || !strings.Contains(out, "migrate: schema is up to date") || strings.Contains(out, "Server running at") {
			t.Fatalf("the generated app's migrate exited %d:\n%s", code, out)
		}
		if n := unionMigrateCount(t, dbPath, `SELECT count(*) FROM currencies`); n != 1 {
			t.Fatalf("after migrate run %d seeded currencies = %d, want 1", i+1, n)
		}
		if n := unionMigrateCount(t, dbPath, `SELECT count(*) FROM documents`); n != 1 {
			t.Fatalf("after migrate run %d seeded documents = %d, want 1 though it is soft-deleted", i+1, n)
		}
		unionExec(t, dbPath, `UPDATE documents SET deleted_at = CURRENT_TIMESTAMP`)
	}
	if out, code := run("migrate", "down"); code != 2 {
		t.Fatalf("migrate down exited %d, want 2:\n%s", code, out)
	}
	if n := unionMigrateCount(t, dbPath, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'authors'`); n != 1 {
		t.Fatalf("migrate did not create the authors table (count %d)", n)
	}
	unionSeedIsWholeOrAbsent(t, dbPath, run)
}

func unionBinary(t *testing.T, dir, dbPath string) func(args ...string) (string, int) {
	t.Helper()
	bin := clitest.TestExecutablePath(filepath.Join(t.TempDir(), "union"))
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the union app: %v\n%s", err, out)
	}
	return func(args ...string) (string, int) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "DATABASE_URL=file:"+dbPath, "PORT=127.0.0.1:0")
		out, err := cmd.CombinedOutput()
		if ctx.Err() != nil {
			t.Fatalf("%v ran for a minute:\n%s", args, out)
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return string(out), exit.ExitCode()
		}
		if err != nil {
			t.Fatalf("run %v: %v", args, err)
		}
		return string(out), 0
	}
}

func unionSeedIsWholeOrAbsent(t *testing.T, dbPath string, run func(args ...string) (string, int)) {
	t.Helper()
	whole := unionMigrateCount(t, dbPath, `SELECT count(*) FROM invoices`)
	unionExec(t, dbPath, `DELETE FROM invoices`, `DELETE FROM audit_log`,
		`CREATE TRIGGER fourth_refused BEFORE INSERT ON invoices WHEN (SELECT count(*) FROM invoices) = 3
			BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`)
	if out, code := run("migrate"); code != 1 || !strings.Contains(out, "seed invoices row 4") {
		t.Fatalf("a seed whose fourth row fails exited %d:\n%s", code, out)
	}
	for _, table := range []string{"invoices", "audit_log"} {
		if n := unionMigrateCount(t, dbPath, `SELECT count(*) FROM `+table); n != 0 {
			t.Errorf("failed seed left %d rows in %s", n, table)
		}
	}
	unionExec(t, dbPath, `DROP TRIGGER fourth_refused`)
	if out, code := run("migrate"); code != 0 {
		t.Fatalf("start after failed seed exited %d:\n%s", code, out)
	}
	if n := unionMigrateCount(t, dbPath, `SELECT count(*) FROM invoices`); n != whole || n < 4 {
		t.Errorf("start after failed seed left %d of %d invoices", n, whole)
	}
}

func unionExec(t *testing.T, dbPath string, statements ...string) {
	t.Helper()
	db, err := sql.Open("sqlite3", dbPath)
	mustNoErr(t, err)
	defer db.Close()
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func unionMigrateCount(t *testing.T, dbPath, query string) int {
	t.Helper()
	db, err := sql.Open("sqlite3", dbPath)
	mustNoErr(t, err)
	defer db.Close()
	var n int
	if err := db.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

const intIDProbe = `package main

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"example.com/union/entities"
	"example.com/union/entities/client"
	"github.com/DonaldMurillo/gofastr/framework"
)

func TestIntIDRepo(t *testing.T) {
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
	tickets := entities.NewTicketsRepo(app)
	deleted := make(chan int, 8)
	defer entities.OnTicketsDeleted(app, func(_ context.Context, id int) error {
		deleted <- id
		return nil
	})()

	row, err := tickets.Create(ctx, entities.TicketsInput{Subject: "a"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	var id int = row.ID
	if id == 0 {
		t.Fatalf("create returned no id: %+v", row)
	}
	if got, err := tickets.Get(ctx, row.ID); err != nil || got.Subject != "a" {
		t.Fatalf("get = %+v, %v", got, err)
	}
	if got, err := tickets.Query().Where(entities.TicketsID.Eq(row.ID)).First(ctx); err != nil || got.ID != row.ID {
		t.Fatalf("query by id = %+v, %v", got, err)
	}
	if ok, err := tickets.Exists(ctx, row.ID); err != nil || !ok {
		t.Fatalf("exists = %v, %v", ok, err)
	}
	if got, err := tickets.Update(ctx, row.ID, entities.TicketsPatch{Subject: new("b")}); err != nil || got.Subject != "b" {
		t.Fatalf("update = %+v, %v", got, err)
	}
	made, err := tickets.BatchCreate(ctx, []entities.TicketsInput{{Subject: "c"}, {Subject: "d"}})
	if err != nil || len(made) != 2 {
		t.Fatalf("batch create = %+v, %v", made, err)
	}
	if got, err := tickets.BatchUpdate(ctx, []int{made[0].ID}, []entities.TicketsPatch{{Subject: new("c2")}}); err != nil || got[0].Subject != "c2" {
		t.Fatalf("batch update = %+v, %v", got, err)
	}
	if err := tickets.BatchDelete(ctx, []int{made[0].ID, made[1].ID}); err != nil {
		t.Fatalf("batch delete: %v", err)
	}
	if err := tickets.Delete(ctx, row.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if ok, err := tickets.Exists(ctx, row.ID); err != nil || ok {
		t.Fatalf("exists after delete = %v, %v", ok, err)
	}
	select {
	case got := <-deleted:
		if got != made[0].ID && got != made[1].ID && got != row.ID {
			t.Errorf("deleted event id %d names no deleted ticket", got)
		}
	case <-time.After(5 * time.Second):
		t.Error("OnTicketsDeleted never fired")
	}

	parent, err := tickets.Create(ctx, entities.TicketsInput{Subject: "p",
		Replies: []entities.TicketRepliesInput{{Body: "r1"}}})
	if err != nil {
		t.Fatalf("cascade create: %v", err)
	}
	replies := entities.NewTicketRepliesRepo(app)
	kids, err := replies.Query().Where(entities.TicketRepliesTicketId.Eq(parent.ID)).Find(ctx)
	if err != nil || len(kids) != 1 {
		t.Fatalf("cascaded replies = %+v, %v", kids, err)
	}
	if _, err := tickets.Update(ctx, parent.ID, entities.TicketsPatch{Replies: []entities.TicketsRepliesNested{
		{ID: kids[0].ID, TicketRepliesPatch: entities.TicketRepliesPatch{Body: new("r1 edited")}},
	}}); err != nil {
		t.Fatalf("cascade update: %v", err)
	}
	if got, err := replies.Get(ctx, kids[0].ID); err != nil || got.Body != "r1 edited" {
		t.Fatalf("reply after cascade update = %+v, %v", got, err)
	}

	tagged, err := tickets.Create(ctx, entities.TicketsInput{Subject: "t",
		Tags: []entities.TicketTagsInput{{TagCode: "c1", Label: new("one")}}})
	if err != nil {
		t.Fatalf("cascade create tag: %v", err)
	}
	if _, err := tickets.Update(ctx, tagged.ID, entities.TicketsPatch{Tags: []entities.TicketsTagsNested{
		{TagCode: "c1", TicketTagsPatch: entities.TicketTagsPatch{Label: new("one edited")}},
	}}); err != nil {
		t.Fatalf("cascade update tag: %v", err)
	}
	tags := entities.NewTicketTagsRepo(app)
	if got, err := tags.Get(ctx, "c1"); err != nil || got.Label == nil || *got.Label != "one edited" {
		t.Fatalf("tag after cascade update = %+v, %v", got, err)
	}

	products := entities.NewProductsRepo(app)
	launch := time.Date(2025, 3, 4, 0, 0, 0, 0, time.UTC)
	if _, err := products.Create(ctx, entities.ProductsInput{Name: "lamp", LaunchedOn: new("2025-03-04")}); err != nil {
		t.Fatalf("create product: %v", err)
	}
	for want, cond := range map[int]framework.Condition{
		1: entities.ProductsLaunchedOn.Eq(launch),
		0: entities.ProductsLaunchedOn.Lt(launch),
	} {
		if n, err := products.Query().Where(cond).Count(ctx); err != nil || n != want {
			t.Errorf("%s matched %d products, %v, want %d", cond.SQL(), n, err, want)
		}
	}

	_ = func(c *client.Client) error {
		got, err := c.GetTickets(ctx, row.ID)
		if err != nil {
			return err
		}
		if err := c.DeleteTickets(ctx, got.ID); err != nil {
			return err
		}
		_, err = c.BatchDeleteTickets(ctx, []int{got.ID})
		return err
	}
}
`

const statCheckProbe = `package main

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"

	"example.com/union/entities"
)

func TestFrameworkColumnStatBoots(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	fwApp := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	entities.RegisterAll(fwApp)
	saved := appUI
	t.Cleanup(func() { appUI = saved })
	appUI = fwApp.EntityUI(withViewStubs(fwApp, appExtensions))
	if err := appUI.CheckStat("invoices", "count", "", ` + "`" + `created_at >= "2026-01-01T00:00:00Z"` + "`" + `, ""); err != nil {
		t.Fatalf("a filter on a column Define adds fails the boot check: %v", err)
	}
	if appUI.CheckStat("invoices", "count", "", ` + "`" + `dueOn = "2026-01-01"` + "`" + `, "") == nil {
		t.Fatal("the boot check took dueOn for due_on, which the generated entity does not alias")
	}
}

func TestStatCardCheckedAtBoot(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	fwApp := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	fwApp.Entity("invoices", entity.EntityConfig{
		Table:  "invoices",
		Fields: []schema.Field{{Name: "amount", Type: schema.Decimal}},
	})
	saved := appUI
	t.Cleanup(func() { appUI = saved })
	appUI = fwApp.EntityUI(appExtensions)

	got := func() (r any) {
		defer func() { r = recover() }()
		mountDashboardScreen(fwApp, nil, db)
		return nil
	}()
	if got == nil {
		t.Fatal("mountDashboardScreen mounted stat cards over a column the entity lacks")
	}
	msg := fmt.Sprint(got)
	for _, want := range []string{` + "`" + `screen "dashboard"` + "`" + `, ` + "`" + `stat_card "Billed"` + "`" + `, "status"} {
		if !strings.Contains(msg, want) {
			t.Errorf("boot refusal %q does not name %s", msg, want)
		}
	}
}

func TestChartCheckedAtBoot(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	fwApp := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	fwApp.Entity("cards", entity.EntityConfig{
		Table: "cards",
		Fields: []schema.Field{
			{Name: "label", Type: schema.String},
			{Name: "order", Type: schema.Int},
		},
	})
	saved := appUI
	t.Cleanup(func() { appUI = saved })
	appUI = fwApp.EntityUI(appExtensions)

	got := func() (r any) {
		defer func() { r = recover() }()
		mountCardsScreen(fwApp, nil, db)
		return nil
	}()
	if got == nil {
		t.Fatal("mountCardsScreen mounted a chart grouped on a column the entity lacks")
	}
	msg := fmt.Sprint(got)
	for _, want := range []string{` + "`" + `screen "cards"` + "`" + `, ` + "`" + `pie_chart "Cards by group"` + "`" + `, "group"} {
		if !strings.Contains(msg, want) {
			t.Errorf("boot refusal %q does not name %s", msg, want)
		}
	}
}
`
