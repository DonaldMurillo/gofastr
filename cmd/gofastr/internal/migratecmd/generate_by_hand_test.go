package migratecmd

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework"
	fwmigrate "github.com/DonaldMurillo/gofastr/framework/migrate"
)

// documentedRebuild is the migration of posts that migrations.md shows.
func documentedRebuild(t *testing.T) string {
	t.Helper()
	doc, err := os.ReadFile("../../../../framework/docs/content/migrations.md")
	if err != nil {
		t.Fatal(err)
	}
	_, text, found := strings.Cut(string(doc), "   -- +migrate Version 7\n")
	text, _, closed := strings.Cut(text, "   ```")
	if !found || !closed {
		t.Fatal("migrations.md shows no version 7")
	}
	return "-- +migrate Version 2\n" + strings.ReplaceAll("\n"+text, "\n   ", "\n")
}

// openWithPosts puts a post, a reply to it and a view of the posts in the database at path.
func openWithPosts(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, q := range []string{"INSERT INTO posts (id, title, views, created_at) VALUES ('p', 'a', '3', '2026-01-02')",
		"INSERT INTO replies (id, post_id) VALUES ('r', 'p')", "CREATE VIEW popular AS SELECT id FROM posts WHERE views > 2"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

// SQLite cannot retype a column of a table that others reference in one
// generated file. The app's own migration does it, and the next one is
// generated again.
//
//gofastr:test-reads /framework/docs/content/migrations.md
func TestGenerateGoesOnAfterAMigrationByHand(t *testing.T) {
	rebuild, dir := documentedRebuild(t), t.TempDir()
	clitest.CovT_chdir(t, dir)
	spec, path := filepath.Join(dir, "gofastr.yml"), filepath.Join(dir, "app.db")
	declare := func(views, more string) {
		clitest.WriteTestFile(t, spec, "app:\n  name: testapp\nentities:\n"+
			"  - name: posts\n    fields:\n      - name: title\n        type: string\n      - name: views\n        type: "+views+"\n"+more+
			"  - name: replies\n    fields:\n      - name: post_id\n        type: relation\n        to: posts\n")
	}
	up := func() {
		t.Helper()
		if out, code := migrateUp(t, "--db-url="+path); code != -1 {
			t.Fatalf("migrate up exited %d:\n%s", code, out)
		}
	}
	declare("string", "")
	runGenerate(t, "generate", "init", "--from="+spec)
	up()
	db := openWithPosts(t, path)

	declare("int", "")
	code, refusal := clitest.CovT_capUsage(t, func() { RunMigrate([]string{"generate", "views", "--from=" + spec}) })
	if code != 1 || !strings.Contains(refusal, "--by-hand=posts") {
		t.Fatalf("exit %d; want a refusal that names the flag:\n%s", code, refusal)
	}
	clitest.WriteTestFile(t, filepath.Join(dir, "migrations", "0002_views.sql"), rebuild)
	if out := runGenerate(t, "generate", "views", "--from="+spec, "--by-hand=posts"); !strings.Contains(out, "made by hand: posts") {
		t.Fatalf("the run does not say what it recorded:\n%s", out)
	}
	declare("int", "      - name: slug\n        type: string\n")
	runGenerate(t, "generate", "slug", "--from="+spec)
	up()
	if body, err := os.ReadFile(filepath.Join(dir, "migrations", "0003_slug.sql")); err != nil || !strings.Contains(string(body), "ADD COLUMN slug") || strings.Contains(string(body), "__rebuild") {
		t.Errorf("the file after it is not the new column alone (%v):\n%s", err, body)
	}

	reg, _, ok := loadGeneratePlan(migrateGenOptions{from: spec}, framework.DialectSQLite)
	if !ok {
		t.Fatal("no plan")
	}
	if left, err := fwmigrate.DiffSchema(t.Context(), db, reg); err != nil || len(left) != 0 {
		t.Errorf("the database still differs: %v, %v", left, err)
	}
	var kept string
	if err := db.QueryRow("SELECT title || views || date(created_at) || (SELECT id FROM popular) || (SELECT post_id FROM replies) FROM posts").Scan(&kept); err != nil || kept != "a32026-01-02pp" {
		t.Errorf("the rows after the rebuild = %q, %v", kept, err)
	}
}
