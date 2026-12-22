package localfirst

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func tasksWith(fields ...schema.Field) variant { return variant{fields: fields} }

var color = schema.Field{Name: "color", Type: schema.String}

// An older copy drops a field it does not know; the update has to fetch it.
func TestNewFieldArrivesAfterAnUpdate(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), tasksWith(color))
	register(t, s, "ana@example.com")
	old := signedIn(t, s, "ana@example.com", variant{})
	id, untouched := old.create("tasks", map[string]any{"title": "Milk"}), old.create("tasks", map[string]any{"title": "Bread"})
	old.sync()
	if _, err := s.db.Exec(`UPDATE tasks SET color = 'red'`); err != nil {
		t.Fatal(err)
	}
	old.sync()
	old.offline()
	old.patch("tasks", id, map[string]any{"title": "Oat milk"})

	b := old.becomes(s, tasksWith(color))
	b.online()
	b.sync()
	for _, h := range []*half{b.copy, s} {
		wantRows(t, h, "tasks", "color", map[string]string{id: "red", untouched: "red"})
		wantRows(t, h, "tasks", "title", map[string]string{id: "Oat milk", untouched: "Bread"})
	}
}

// A new row is as if this build had made it, and nobody typed the default.
func TestNewFieldWithADefault(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	register(t, s, "ana@example.com")
	old := signedIn(t, s, "ana@example.com", variant{})
	old.offline()
	id := old.create("tasks", map[string]any{"title": "Milk"})
	red := tasksWith(schema.Field{Name: "color", Type: schema.String, Default: "red"})
	next := startServer(t, s.db, red)
	b := old.becomes(next, red)
	wantRows(t, b.copy, "tasks", "color", map[string]string{id: "red"})
	b.online()
	b.sync()
	wantRows(t, next, "tasks", "color", map[string]string{id: "red"})
}

// The change was on its way, spelled as only the older server knows it.
func TestChangeSentByTheOldBuildIsMadeByTheNewOne(t *testing.T) {
	t.Parallel()
	s, old := anaOn(t, tasksWith(schema.Field{Name: "shade", Type: schema.String}))
	id := old.create("tasks", map[string]any{"title": "Milk", "shade": "red"})
	old.sync()
	old.offline()
	old.patch("tasks", id, map[string]any{"shade": "blue"})
	if err := old.copy.b.Sync(t.Context()); !errors.Is(err, errOffline) {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE tasks RENAME COLUMN shade TO tone`); err != nil {
		t.Fatal(err)
	}
	after := variant{fields: []schema.Field{{Name: "tone", Type: schema.String}}, renames: map[string]string{"shade": "tone"}}
	next := startServer(t, s.db, after)
	b := old.becomes(next, after)
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, next, "tasks", "tone", map[string]string{id: "blue"})
}

func TestRefusedChangeIsSentAgainByANewBuild(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	register(t, s, "ana@example.com")
	early := signedIn(t, s, "ana@example.com", tasksWith(color))
	id := early.create("tasks", map[string]any{"title": "Milk", "color": "blue"})
	early.sync()
	early.wantUnsent(0, 1)
	both := tasksWith(color, schema.Field{Name: "size", Type: schema.Int})
	next := startServer(t, s.db, both)
	b := early.becomes(next, both)
	b.wantUnsent(1, 0)
	b.online()
	b.sync()
	wantRows(t, next, "tasks", "color", map[string]string{id: "blue"})
}

func TestHiddenOwnerIsKeptByANewBuild(t *testing.T) {
	t.Parallel()
	memos := func(more ...schema.Field) variant {
		return variant{names: []string{"memos"}, more: func(app *framework.App, _ bool) {
			app.Entity("memos", framework.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "author"},
				Fields: append([]schema.Field{{Name: "text", Type: schema.String}, {Name: "author", Type: schema.String, Hidden: true}}, more...)})
		}}
	}
	s, old := anaOn(t, memos())
	kept, changed := old.create("memos", map[string]any{"text": "kept"}), old.create("memos", map[string]any{"text": "x"})
	old.sync()
	old.offline()
	old.patch("memos", changed, map[string]any{"text": "changed"})
	b := old.becomes(s, memos(color))
	wantRows(t, b.copy, "memos", "author", map[string]string{kept: b.id(), changed: b.id()})
}

func TestNewFieldEditedBeforeTheFirstSync(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), tasksWith(color))
	register(t, s, "ana@example.com")
	old := signedIn(t, s, "ana@example.com", variant{})
	id := old.create("tasks", map[string]any{"title": "Milk"})
	old.sync()
	b := old.becomes(s, tasksWith(color))
	b.patch("tasks", id, map[string]any{"color": "blue"})
	b.online()
	b.sync()
	for _, h := range []*half{b.copy, s} {
		wantRows(t, h, "tasks", "color", map[string]string{id: "blue"})
	}
}

// AutoMigrate drops no column, and an insert would leave this one empty.
func TestRequiredFieldIsGoneAfterAnUpdate(t *testing.T) {
	t.Parallel()
	v := tasksWith(schema.Field{Name: "color", Type: schema.String, Required: true}, schema.Field{Name: "size", Type: schema.String, Default: "small"})
	s, old := anaOn(t, v)
	kept, changed := old.create("tasks", map[string]any{"title": "Milk", "color": "red"}), old.create("tasks", map[string]any{"title": "Bread", "color": "red"})
	old.sync()
	old.offline()
	old.patch("tasks", changed, map[string]any{"title": "Rye", "color": "blue"})
	made := old.create("tasks", map[string]any{"title": "Eggs", "color": "white"})
	if _, err := s.db.Exec(`ALTER TABLE tasks DROP COLUMN color`); err != nil { // the server's migration
		t.Fatal(err)
	}
	next := startServer(t, s.db, variant{})
	b := old.becomes(next, variant{})
	want := map[string]string{kept: "Milk", changed: "Rye", made: "Eggs"}
	wantRows(t, b.copy, "tasks", "title", want)
	body := b.do(ask{path: "/changes"}).body
	contains(t, body, "Task: Rye", "blue", "Task: Eggs", "white", "does not fit the new version of the app")
	if n := strings.Count(body, "<dt"); n != 2 {
		t.Errorf("%d fields are listed as not taken over, want the 2 that have no place", n)
	}
	want[b.create("tasks", map[string]any{"title": "Flour"})] = "Flour"
	b.online()
	b.sync()
	b.wantUnsent(0, 2)
	wantRows(t, b.copy, "tasks", "title", want)
	wantRows(t, next, "tasks", "title", want)
}

// The rows a new build finds, in every state a sync can leave them in.
func TestChangesSurviveARenameAndANewType(t *testing.T) {
	t.Parallel()
	before := variant{fields: []schema.Field{{Name: "shade", Type: schema.String}, {Name: "size", Type: schema.Int}, {Name: "extra", Type: schema.JSON},
		{Name: "loud", Type: schema.Bool}, {Name: "at", Type: schema.Timestamp}}}
	s, old := anaOn(t, before)
	all := map[string]any{"title": "x", "shade": "red", "size": 3, "extra": map[string]any{"a": 1}, "loud": true, "at": "2026-01-02T03:04:05Z", "due_on": "2026-03-04"}
	made := func(title, slug string) string {
		body := map[string]any{"slug": slug}
		for k, v := range all {
			body[k] = v
		}
		body["title"] = title
		return old.create("tasks", body)
	}
	kept, edited, removed, answered := made("kept", "a"), made("edited", "b"), made("removed", "c"), made("answered", "d")
	old.sync()
	old.offline()
	old.patch("tasks", answered, map[string]any{"shade": "sent"})
	old.loseAnswer()
	old.patch("tasks", answered, map[string]any{"notes": "later"})
	old.patch("tasks", edited, map[string]any{"shade": "blue", "loud": false, "slug": nil})
	old.transition("tasks", edited, "begin")
	old.patch("tasks", removed, map[string]any{"slug": "tmp"})
	old.remove("tasks", removed)
	fresh := made("fresh", "b")

	for _, q := range []string{`ALTER TABLE tasks RENAME COLUMN shade TO tone`, `ALTER TABLE tasks DROP COLUMN size`, `ALTER TABLE tasks ADD COLUMN size TEXT`,
		`UPDATE tasks SET size = 'three'`, `UPDATE tasks SET tone = 'theirs' WHERE tone = 'sent'`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	after := variant{fields: []schema.Field{{Name: "tone", Type: schema.String}, {Name: "size", Type: schema.String}, {Name: "extra", Type: schema.JSON},
		{Name: "loud", Type: schema.Bool}, {Name: "at", Type: schema.Timestamp}}, renames: map[string]string{"shade": "tone"}}
	next := startServer(t, s.db, after)
	b := old.becomes(next, after)
	wantRows(t, b.copy, "tasks", "tone", map[string]string{kept: "red", edited: "blue", answered: "sent", fresh: "red"})
	const stored = "2026-03-04 text, 2026-01-02T03:04:05.000000Z text, {\"a\":1} text"
	wantRows(t, b.copy, "tasks", "CAST(due_on AS TEXT)||' '||typeof(due_on)||', '||CAST(at AS TEXT)||' '||typeof(at)||', '||extra||' '||typeof(extra)",
		map[string]string{kept: stored, edited: stored, answered: stored, fresh: stored})
	wantRows(t, b.copy, "tasks", "typeof(loud)", map[string]string{kept: "integer", edited: "integer", answered: "integer", fresh: "integer"})
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	for _, h := range []*half{b.copy, next} {
		wantRows(t, h, "tasks", "tone", map[string]string{kept: "red", edited: "blue", answered: "theirs", fresh: "red"})
		wantRows(t, h, "tasks", "slug", map[string]string{kept: "a", edited: "<nil>", answered: "d", fresh: "b"})
		wantRows(t, h, "tasks", "notes", map[string]string{kept: "<nil>", edited: "<nil>", answered: "later", fresh: "<nil>"})
		wantRows(t, h, "tasks", "status", map[string]string{kept: "todo", edited: "doing", answered: "todo", fresh: "todo"})
	}
	for id, want := range map[string]string{kept: "true", edited: "false", answered: "true", fresh: "true"} {
		_, row := b.api("GET", "/tasks/"+id, nil)
		got, _ := json.Marshal([]any{row["extra"], row["at"], row["dueOn"], row["loud"]})
		if string(got) != `[{"a":1},"2026-01-02T03:04:05Z","2026-03-04",`+want+`]` {
			t.Errorf("%v reads %s, loud should be %s", row["title"], got, want)
		}
	}
}

// Two rows here hold a value that the new build lets only one have.
func TestChangeThatDoesNotFitANewBuildIsShown(t *testing.T) {
	t.Parallel()
	code := schema.Field{Name: "code", Type: schema.String}
	s, old := anaOn(t, tasksWith(code))
	kept := old.create("tasks", map[string]any{"title": "kept", "code": "1"})
	old.sync()
	old.offline()
	changed := old.create("tasks", map[string]any{"title": "changed", "code": "1"})
	code.Unique = true
	next := startServer(t, s.db, tasksWith(code))
	b := old.becomes(next, tasksWith(code))
	b.wantUnsent(0, 1)
	contains(t, b.do(ask{path: "/changes"}).body, "Task: changed", "does not fit the new version of the app", "Dismiss")
	b.online()
	b.sync()
	wantRows(t, b.copy, "tasks", "title", map[string]string{kept: "kept"})
	b.decide("dismiss", "tasks", changed)
	b.wantUnsent(0, 0)
}

func TestConfirmedRowThatDoesNotFitANewBuildIsAskedForAgain(t *testing.T) {
	t.Parallel()
	code := schema.Field{Name: "code", Type: schema.String}
	s, old := anaOn(t, tasksWith(code))
	for _, title := range []string{"one", "two"} {
		old.create("tasks", map[string]any{"title": title, "code": "1"})
	}
	old.sync()
	old.offline()
	code.Unique = true
	b := old.becomes(s, tasksWith(code))
	var here, named int
	err := b.copy.db.QueryRow(`SELECT (SELECT count(*) FROM tasks), (SELECT count(*) FROM _localfirst_base WHERE entity = 'tasks')`).Scan(&here, &named)
	if err != nil || here != 1 || named != 1 {
		t.Errorf("%d rows are here and the next sync names %d, want the 1 that fits: %v", here, named, err)
	}
}

func TestEntityThatIsNoLongerSynced(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string][]framework.AppOption{"tables made anew": nil, "tables kept": {framework.WithoutAutoMigrate()}} {
		t.Run(name, func(t *testing.T) { testNoLongerSynced(t, opts) })
	}
}

func testNoLongerSynced(t *testing.T, opts []framework.AppOption) {
	t.Parallel()
	s, old := anaOn(t, variant{})
	old.create("lists", map[string]any{"name": "synced"})
	thrown := old.create("tasks", map[string]any{"title": "synced"})
	gone := old.create("lists", map[string]any{"name": "gone"})
	old.sync()
	old.offline()
	old.create("lists", map[string]any{"name": "never sent"})
	old.remove("lists", gone)
	old.remove("lists", old.create("lists", map[string]any{"name": "made and deleted here"}))
	old.patch("tasks", thrown, map[string]any{"title": "edited, then deleted"})
	old.remove("tasks", thrown)
	b := old.becomes(s, variant{names: []string{"tags"}, opts: opts})
	b.wantUnsent(0, 3)
	body := b.do(ask{path: "/changes"}).body
	contains(t, body, "never sent", "This kind of record is not synced.")
	if n := strings.Count(body, "You deleted this record."); n != 2 {
		t.Errorf("%d of 2 deleted records are shown", n)
	}
	for _, table := range []string{"lists", "tasks"} {
		if n := len(b.copy.rows(t, table, "id")); n != 0 {
			t.Errorf("%d rows of %s are left, which nothing would delete at a sign-out", n, table)
		}
	}
	b.online()
	if a := b.logoutForGood(); len(b.copy.rows(t, "_localfirst_lost", "op")) != 0 {
		t.Errorf("the changes outlive the person: %d", a.status)
	}
}

func TestNewRowWithNothingInItIsShownToo(t *testing.T) {
	t.Parallel()
	s, old := anaOn(t, owned("nodes", nil, nil))
	old.offline()
	old.create("nodes", map[string]any{})
	old.becomes(s, variant{}).wantUnsent(0, 1)
}

// Rows the app puts in as it starts are no change of the person's.
func TestSeedsAreNotSent(t *testing.T) {
	t.Parallel()
	seeding := func(v variant) variant {
		v.more = func(app *framework.App, browser bool) {
			if browser {
				app.WithSeed(func(ctx context.Context) error {
					_, err := app.DB.ExecContext(ctx, `INSERT OR IGNORE INTO lists (id, user_id, name) VALUES ($1, 'nobody', 'seed')`, testID(1))
					return err
				})
			}
		}
		return v
	}
	s, old := anaOn(t, seeding(variant{}))
	b := old.becomes(s, seeding(tasksWith(color)))
	b.wantUnsent(0, 0)
	b.online()
	b.sync()
	wantRows(t, s, "lists", "name", map[string]string{})
}

// The worker can stop between dropping a table and filling it again.
func TestUpdateThatIsCutShort(t *testing.T) {
	t.Parallel()
	s, old := anaOn(t, variant{})
	id, gone := old.create("tasks", map[string]any{"title": "Milk"}), old.create("tasks", map[string]any{"title": "Flour"})
	old.sync()
	old.offline()
	old.patch("tasks", id, map[string]any{"title": "Oat milk"})
	made := old.create("tasks", map[string]any{"title": "Eggs"})
	old.remove("tasks", gone)
	cut := old.beginUpdate(tasksWith(color))
	if _, err := cut.app.DB.Exec(`INSERT INTO tasks (id, title, status) VALUES ($1, 'a seed', 'todo')`, gone); err != nil {
		t.Fatal(err)
	}
	b := old.becomes(s, tasksWith(color))
	want := map[string]string{id: "Oat milk", made: "Eggs"}
	wantRows(t, b.copy, "tasks", "title", want)
	b.wantUnsent(3, 0)
}

// An app that migrates its own tables keeps them.
func TestUpdateOfAnAppThatMigratesItself(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), tasksWith(color))
	register(t, s, "ana@example.com")
	old := signedIn(t, s, "ana@example.com", variant{})
	kept, changed := old.create("tasks", map[string]any{"title": "kept"}), old.create("tasks", map[string]any{"title": "changed"})
	old.sync()
	old.offline()
	old.patch("tasks", changed, map[string]any{"notes": "mine"})
	if _, err := old.copy.db.Exec(`ALTER TABLE tasks ADD COLUMN color TEXT DEFAULT 'grey'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE tasks SET color = 'green'`); err != nil {
		t.Fatal(err)
	}
	v := tasksWith(color)
	v.opts = []framework.AppOption{framework.WithoutAutoMigrate()}
	b := old.becomes(s, v)
	b.patch("tasks", kept, map[string]any{"color": "red"})
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "tasks", "color", map[string]string{kept: "red", changed: "green"})
	wantRows(t, s, "tasks", "notes", map[string]string{kept: "<nil>", changed: "mine"})
}

// The app's migration gave the rows here another type, and the server's.
func TestNewTypeInAnAppThatMigratesItselfIsNoEdit(t *testing.T) {
	t.Parallel()
	size := func(ft schema.FieldType) variant { return tasksWith(schema.Field{Name: "size", Type: ft}) }
	s, old := anaOn(t, size(schema.String))
	kept, changed, answered := old.create("tasks", map[string]any{"title": "a", "size": "3"}), old.create("tasks", map[string]any{"title": "b", "size": "3"}), old.create("tasks", map[string]any{"title": "c", "size": "3"})
	old.sync()
	old.offline()
	old.patch("tasks", answered, map[string]any{"notes": "sent"})
	old.loseAnswer()
	old.patch("tasks", changed, map[string]any{"notes": "mine"})
	for _, q := range []string{`ALTER TABLE tasks ADD COLUMN size2 INTEGER`, `UPDATE tasks SET size2 = CAST(size AS INTEGER)`, `ALTER TABLE tasks DROP COLUMN size`, `ALTER TABLE tasks RENAME COLUMN size2 TO size`} {
		for _, h := range []*half{old.copy, s} {
			if _, err := h.db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := s.db.Exec(`UPDATE tasks SET size = 7`); err != nil { // another device
		t.Fatal(err)
	}
	v := size(schema.Int)
	v.opts = []framework.AppOption{framework.WithoutAutoMigrate()}
	next := startServer(t, s.db, v)
	b := old.becomes(next, v)
	b.patch("tasks", kept, map[string]any{"notes": "later"})
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, next, "tasks", "size", map[string]string{kept: "7", changed: "7", answered: "7"})
	wantRows(t, next, "tasks", "notes", map[string]string{kept: "later", changed: "mine", answered: "sent"})
}

// Nobody typed what a new field holds, also in a change whose answer is lost.
func TestNewFieldIsNoEditOfAChangeOnItsWay(t *testing.T) {
	t.Parallel()
	red := tasksWith(schema.Field{Name: "color", Type: schema.String, Default: "red"})
	inPlace := red
	inPlace.opts = []framework.AppOption{framework.WithoutAutoMigrate()}
	for name, after := range map[string]variant{"table made anew": red, "table kept": inPlace} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, old := anaOn(t, variant{})
			id := old.create("tasks", map[string]any{"title": "Bread"})
			old.sync()
			old.offline()
			old.patch("tasks", id, map[string]any{"notes": "mine"})
			made := old.create("tasks", map[string]any{"title": "Milk"})
			old.loseAnswer()
			if after.opts != nil {
				if _, err := old.copy.db.Exec(`ALTER TABLE tasks ADD COLUMN color TEXT DEFAULT 'red'`); err != nil {
					t.Fatal(err)
				}
			}
			next := startServer(t, s.db, red)
			if _, err := next.db.Exec(`UPDATE tasks SET color = 'blue'`); err != nil { // another device, on the new build
				t.Fatal(err)
			}
			b := old.becomes(next, after)
			b.online()
			b.sync()
			b.wantUnsent(0, 0)
			wantRows(t, next, "tasks", "color", map[string]string{id: "blue", made: "blue"})
		})
	}
}

func TestDefaultOfANewFieldIsNoEditOfAnOldRow(t *testing.T) {
	t.Parallel()
	s, old := anaOn(t, variant{})
	red := tasksWith(schema.Field{Name: "color", Type: schema.String, Default: "red"})
	id := old.create("tasks", map[string]any{"title": "Milk"})
	old.sync()
	old.offline()
	old.patch("tasks", id, map[string]any{"title": "Oat milk"})
	next := startServer(t, s.db, red)
	if _, err := next.db.Exec(`UPDATE tasks SET color = 'blue'`); err != nil {
		t.Fatal(err)
	}
	b := old.becomes(next, red)
	b.online()
	b.sync()
	wantRows(t, next, "tasks", "color", map[string]string{id: "blue"})
}

// This browser slept through the release that had the field as tone. In
// another app the fields change names with each other.
func TestFieldRenamedMoreThanOnce(t *testing.T) {
	t.Parallel()
	text := func(names ...string) (out []schema.Field) {
		for _, name := range names {
			out = append(out, schema.Field{Name: name, Type: schema.String})
		}
		return out
	}
	for name, c := range map[string]struct {
		old, now []string
		renames  map[string]string
		sql      []string
	}{
		"in turn": {[]string{"shade"}, []string{"hue"}, map[string]string{"shade": "tone", "tone": "hue"}, []string{`ALTER TABLE tasks RENAME COLUMN shade TO hue`}},
		"in a circle": {[]string{"shade", "hue"}, []string{"shade", "hue"}, map[string]string{"shade": "hue", "hue": "shade", "color": "tone"},
			[]string{`ALTER TABLE tasks RENAME COLUMN shade TO x`, `ALTER TABLE tasks RENAME COLUMN hue TO shade`, `ALTER TABLE tasks RENAME COLUMN x TO hue`}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, old := anaOn(t, tasksWith(text(c.old...)...))
			id := old.create("tasks", map[string]any{"title": "Milk", "shade": "red"})
			old.sync()
			old.offline()
			old.patch("tasks", id, map[string]any{"shade": "typed offline"})
			for _, q := range c.sql {
				if _, err := s.db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			after := variant{fields: append(text(c.now...), schema.Field{Name: "size", Type: schema.Int}), renames: c.renames}
			next := startServer(t, s.db, after)
			b := old.becomes(next, after)
			b.online()
			b.sync()
			b.wantUnsent(0, 0)
			wantRows(t, next, "tasks", "hue", map[string]string{id: "typed offline"})
		})
	}
}

func TestEditOfAFieldThatOnlyTheServerSetsNowIsShown(t *testing.T) {
	t.Parallel()
	shade := schema.Field{Name: "shade", Type: schema.String}
	s, old := anaOn(t, tasksWith(shade))
	id := old.create("tasks", map[string]any{"title": "Milk", "shade": "red"})
	old.sync()
	old.offline()
	old.patch("tasks", id, map[string]any{"title": "Oat milk", "shade": "blue"})
	shade.ReadOnly = true
	next := startServer(t, s.db, tasksWith(shade))
	b := old.becomes(next, tasksWith(shade))
	b.online()
	b.sync()
	b.wantUnsent(0, 1)
	contains(t, b.do(ask{path: "/changes"}).body, "blue", "does not fit the new version of the app")
	wantRows(t, next, "tasks", "title", map[string]string{id: "Oat milk"})
	wantRows(t, b.copy, "tasks", "shade", map[string]string{id: "red"})
}

// The worker stops while it makes the table, and the release is taken back.
func TestUpdateThatIsCutShortAndTakenBack(t *testing.T) {
	t.Parallel()
	s, old := anaOn(t, variant{})
	id := old.create("tasks", map[string]any{"title": "Milk"})
	old.sync()
	old.offline()
	old.patch("tasks", id, map[string]any{"title": "Oat milk"})
	old.beginUpdate(tasksWith(schema.Field{Name: "color", Type: schema.String, Required: true}))
	b := old.becomes(s, variant{})
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	for _, h := range []*half{b.copy, s} {
		wantRows(t, h, "tasks", "title", map[string]string{id: "Oat milk"})
	}
	b.create("tasks", map[string]any{"title": "Bread"})
}

// beginUpdate starts v on this copy's database and stops before it takes over
// the rows.
func (b *browser) beginUpdate(v variant) *half {
	b.t.Helper()
	b.copy.b.device.stop()
	cut, err := tasksApp(b.copy.db, b.t.TempDir(), true, v)
	if err != nil {
		b.t.Fatal(err)
	}
	if err := errors.Join(cut.b.BeforeMigrate(b.t.Context(), cut.app), framework.AutoMigrate(cut.app.DB, cut.app.Registry)); err != nil {
		b.t.Fatal(err)
	}
	return cut
}

func TestTenantIsKeptByANewBuild(t *testing.T) {
	t.Parallel()
	acme := "acme"
	var current atomic.Pointer[string]
	current.Store(&acme)
	notes := func(more ...schema.Field) variant {
		v := withMemos(&current)
		inner := v.more
		v.names = []string{"notes"}
		v.more = func(app *framework.App, browser bool) {
			inner(app, browser)
			app.Entity("notes", framework.EntityConfig{Scope: &entity.ScopeConfig{MultiTenant: true, OwnerField: "user_id"},
				Fields: append([]schema.Field{{Name: "user_id", Type: schema.String}, {Name: "text", Type: schema.String}}, more...)})
		}
		return v
	}
	s, old := anaOn(t, notes())
	id := old.create("notes", map[string]any{"text": "one"})
	old.sync()
	old.offline()
	b := old.becomes(s, notes(color))
	b.offline()
	if status, row := b.api("GET", "/notes/"+id, nil); status != http.StatusOK {
		t.Errorf("offline after the update: %d %v", status, row)
	}
}

func TestFieldTheServerDoesNotKnowIsRefused(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	register(t, s, "ana@example.com")
	b := signedIn(t, s, "ana@example.com", tasksWith(color))
	id := b.create("tasks", map[string]any{"title": "Milk"})
	b.sync()
	b.patch("tasks", id, map[string]any{"color": "blue", "title": "Oat milk"})
	plain := b.create("tasks", map[string]any{"title": "Bread"})
	b.sync()
	b.sync()
	b.wantUnsent(0, 1)
	wantRows(t, s, "tasks", "title", map[string]string{id: "Milk", plain: "Bread"})
	wantRows(t, b.copy, "tasks", "color", map[string]string{id: "blue", plain: "<nil>"})
	contains(t, b.do(ask{path: "/changes"}).body, "another version of the app", "Color: The server does not take this field.")
}
