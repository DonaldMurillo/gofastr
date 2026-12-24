package migrate_test

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

const foreignKeyWarning = "a declared foreign key is not in the database"

func wantKeyWarnings(t *testing.T, db *sql.DB, step string, reg fkReg, want ...string) {
	t.Helper()
	got := bootLogged(t, db, step, foreignKeyWarning, reg...)
	if len(got) != len(want) {
		t.Fatalf("boot %q warns %d time(s): %q, want %d", step, len(got), got, len(want))
	}
	for i, words := range want {
		for word := range strings.FieldsSeq(words) {
			if !strings.Contains(got[i], word) {
				t.Errorf("boot %q warns %q, want %q in it", step, got[i], word)
			}
		}
	}
}

// Boot adds no foreign key to a table that is there, and a snapshot can record
// one no file ever wrote, so only DiffSchema knew that it was missing.
func TestBootWarnsOfAMissingForeignKey(t *testing.T) {
	posts := codeEntity("posts", "id")
	plain := fkReg{posts, linkEntity("notes", "post_id", false), linkEntity("stars", "post_id", false)}
	linked := fkReg{posts, linkEntity("notes", "post_id", true), linkEntity("stars", "post_id", true)}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		wantKeyWarnings(t, db, "no relation", plain)
		for _, step := range []string{"relation added", "and again"} {
			wantKeyWarnings(t, db, step, linked, "notes post_id posts(id) DiffSchema", "stars post_id posts(id) DiffSchema")
		}
		applyDiff(t, db, linked)
		wantKeyWarnings(t, db, "after the diff", linked)
	})
}

func TestBootWarnsOfAForeignKeyWithAnotherAction(t *testing.T) {
	posts, notes := codeEntity("posts", "id"), linkEntity("notes", "post_id", true)
	cascading := relatedTo(notes, onDelete(notes.Config.Relations[0], entity.OnDeleteCascade))
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		wantKeyWarnings(t, db, "created", fkReg{posts, notes})
		wantKeyWarnings(t, db, "cascade declared", fkReg{posts, cascading}, "notes post_id posts(id) CASCADE")
	})
}

func circleEntity(table, other string) *entity.Entity {
	ent := relatedTo(codeEntity(table, "id"), entity.BelongsTo("other", other, "other_id"))
	ent.Config.Fields = append(ent.Config.Fields, schema.Field{Name: "other_id", Type: schema.String})
	return ent
}

func TestBootAcceptsTheForeignKeysThereAre(t *testing.T) {
	posts, notes := codeEntity("posts", "id"), linkEntity("notes", "post_id", true)
	owned, own := linkEntity("notes", "post_id", true), linkEntity("notes", "post_id", true)
	owned.Config.Scope.OwnerField = "post_id"
	own.Config.Unmanaged = true
	const table = "CREATE TABLE notes (id TEXT PRIMARY KEY NOT NULL, post_id TEXT%s)"
	for name, c := range map[string]struct {
		reg fkReg
		key string
	}{
		"another name":      {fkReg{posts, notes}, ", CONSTRAINT mine FOREIGN KEY (post_id) REFERENCES posts(id)"},
		"owner column":      {fkReg{posts, owned}, ""},
		"unmanaged table":   {fkReg{posts, own}, ""},
		"no key of its own": {fkReg{relatedTo(posts, entity.HasMany("notes", "notes", "post_id")), relatedTo(notes)}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
				bootPlan(t, db, "parent", posts)
				fkExec(t, db, strings.Replace(table, "%s", c.key, 1))
				wantKeyWarnings(t, db, "second", c.reg)
			})
		})
	}
	for name, reg := range map[string]fkReg{
		"new tables": {posts, notes},
		"a circle":   {circleEntity("alphas", "betas"), circleEntity("betas", "alphas")},
		"itself":     {circleEntity("alphas", "alphas")},
	} {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
				wantKeyWarnings(t, db, "first", reg)
				wantKeyWarnings(t, db, "second", reg)
			})
		})
	}
}
