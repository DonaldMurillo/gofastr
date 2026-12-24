package migrate_test

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// postsLogged is a posts table with cols and the routines that write them to
// log.v after an UPDATE OF one of them.
func postsLogged(d migrate.Dialect, renames map[string]string, cols ...string) migrate.Plan {
	fields := make([]schema.Field, len(cols))
	for i, c := range cols {
		fields[i] = schema.Field{Name: c, Type: schema.String}
	}
	posts := keyedOn("posts", "id", fields...)
	posts.Renames = renames
	reg := fkReg{entity.Define("posts", posts), entity.Define("log", keyedOn("log", "v"))}
	value, of := strings.Join(cols, " || "), strings.Join(cols, ", ")
	if d == migrate.DialectSQLite {
		return migrate.Plan{Registry: reg, Routines: []migrate.Routine{{
			Name: "post_trg",
			Up: fmt.Sprintf("DROP TRIGGER IF EXISTS post_trg; CREATE TRIGGER post_trg AFTER UPDATE OF %s ON posts BEGIN INSERT INTO log (v) SELECT %s FROM posts; END",
				of, value),
			Down: "DROP TRIGGER IF EXISTS post_trg",
		}}}
	}
	return migrate.Plan{Registry: reg, Routines: []migrate.Routine{
		{
			Name: "a_names",
			Up:   fmt.Sprintf("CREATE OR REPLACE FUNCTION post_names() RETURNS text LANGUAGE sql AS $$ SELECT %s FROM posts $$", value),
			Down: "DROP FUNCTION IF EXISTS post_names()",
		},
		{
			Name: "b_log",
			Up: fmt.Sprintf("CREATE OR REPLACE FUNCTION log_post() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO log (v) SELECT post_names(); RETURN NULL; END $$; "+
				"DROP TRIGGER IF EXISTS post_trg ON posts; CREATE TRIGGER post_trg AFTER UPDATE OF %s ON posts FOR EACH ROW EXECUTE FUNCTION log_post()", of),
			Down: "DROP TRIGGER IF EXISTS post_trg ON posts; DROP FUNCTION IF EXISTS log_post()",
		},
	}}
}

// A changed routine reads the columns the same file changes. Its old body
// came back first in the Down, while they still had their new names, and in
// the Up its trigger still held a column the file drops.
func TestChangedRoutineFollowsItsColumns(t *testing.T) {
	cases := map[string]struct {
		renames map[string]string
		before  []string
		after   []string
	}{
		"renamed":           {map[string]string{"name": "label"}, []string{"name"}, []string{"label"}},
		"renamed and added": {map[string]string{"name": "label"}, []string{"name"}, []string{"label", "slug"}},
		"replaced":          {nil, []string{"name", "old"}, []string{"name", "slug"}},
		"added":             {nil, []string{"name"}, []string{"name", "slug"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				migs := genChain(t, db, d, postsLogged(d, nil, c.before...), postsLogged(d, c.renames, c.after...))
				wantLogged(t, db, "up", c.after)
				genDown(t, db, d, migs)
				wantLogged(t, db, "down", c.before)
			})
		})
	}
}

func wantLogged(t *testing.T, db *sql.DB, value string, cols []string) {
	t.Helper()
	fkExec(t, db, "DELETE FROM posts", "INSERT INTO posts (id) VALUES ('p')",
		fmt.Sprintf("UPDATE posts SET %s = '%s'", strings.Join(cols, " = '"+value+"', "), value))
	want := strings.Repeat(value, len(cols))
	var n int
	if err := db.QueryRow("SELECT count(*) FROM log WHERE v = '" + want + "'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("log rows holding %q = %d, %v; want 1", want, n, err)
	}
}

// A trigger moved off a table the plan drops names no column of it.
func TestMovedTriggerOutlivesItsOldTable(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		plan := func(on string, tables ...string) migrate.Plan {
			reg := fkReg{entity.Define("log", keyedOn("log", "v"))}
			for _, name := range tables {
				reg = append(reg, entity.Define(name, keyedOn(name, "id")))
			}
			r := migrate.Routine{Name: "trg",
				Up:   "DROP TRIGGER IF EXISTS trg; CREATE TRIGGER trg AFTER INSERT ON " + on + " BEGIN INSERT INTO log (v) VALUES ('" + on + "'); END",
				Down: "DROP TRIGGER IF EXISTS trg"}
			if d == migrate.DialectPostgres {
				r.Up = "CREATE OR REPLACE FUNCTION put_log() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO log (v) VALUES (TG_TABLE_NAME); RETURN NULL; END $$; " +
					"CREATE TRIGGER trg AFTER INSERT ON " + on + " FOR EACH ROW EXECUTE FUNCTION put_log()"
				r.Down = "DROP TRIGGER IF EXISTS trg ON " + on + "; DROP FUNCTION IF EXISTS put_log()"
			}
			return migrate.Plan{Registry: reg, Routines: []migrate.Routine{r}}
		}
		logged := func(table string) {
			t.Helper()
			fkExec(t, db, "DELETE FROM log", "INSERT INTO "+table+" (id) VALUES ('1')")
			var got string
			if err := db.QueryRow("SELECT v FROM log").Scan(&got); err != nil || got != table {
				t.Errorf("trigger on %s logged %q, %v", table, got, err)
			}
		}
		migs := genChain(t, db, d, plan("posts", "posts", "notes"), plan("notes", "notes"))
		logged("notes")
		genDown(t, db, d, migs)
		logged("posts")
	})
}
