package localfirst

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func tasksWith(fields ...schema.Field) variant { return variant{fields: fields} }

var color = schema.Field{Name: "color", Type: schema.String}

func (b *browser) beginUpdate(v variant) *half {
	b.t.Helper()
	b.copy.b.device.stop()
	cut := try(tasksApp(b.copy.db, true, v))(b.t)
	noErr(b.t, errors.Join(cut.b.BeforeMigrate(b.t.Context(), cut.app), framework.AutoMigrate(cut.app.DB, cut.app.Registry)))
	return cut
}

func (b *browser) refusedList() []refusedChange {
	b.t.Helper()
	list, err := b.copy.b.device.refusedChanges(b.t.Context())
	req(b.t, err == nil && len(list) == 1, "refused=%v err=%v", list, err)
	return list
}

func TestNewFieldArrivesAfterAnUpdate(t *testing.T) {
	s, old := pAnaPair(t, tasksWith(color), variant{})
	id, untouched := old.add("tasks", "title", "Milk"), old.add("tasks", "title", "Bread")
	old.sync()
	s.exec(t, `UPDATE tasks SET color = 'red'`)
	old.sync()
	old.offMod("tasks", id, "title", "Oat milk")
	b := old.upgrade(s, tasksWith(color))
	for _, h := range []*half{b.copy, s} {
		wantRows(t, h, "tasks", "color", sm(id, "red", untouched, "red"))
		wantRows(t, h, "tasks", "title", sm(id, "Oat milk", untouched, "Bread"))
	}
}

func TestNewFieldWithADefault(t *testing.T) {
	s, old := pAna(t)
	id := old.offAdd("tasks", "title", "Milk")
	red := tasksWith(schema.Field{Name: "color", Type: schema.String, Default: "red"})
	next := startServer(t, s.db, red)
	b := old.becomes(next, red)
	wantRows(t, b.copy, "tasks", "color", sm(id, "red"))
	b.onSync()
	wantRows(t, next, "tasks", "color", sm(id, "red"))
}

func TestChangeSentByTheOldBuildIsMadeByTheNewOne(t *testing.T) {
	s, old := pAna(t, tasksWith(schema.Field{Name: "shade", Type: schema.String}))
	id := old.addSync("tasks", "title", "Milk", "shade", "red")
	old.offMod("tasks", id, "shade", "blue")
	req(t, errors.Is(old.syncErr(), errOffline), "want errOffline")
	s.exec(t, `ALTER TABLE tasks RENAME COLUMN shade TO tone`)
	after := variant{fields: []schema.Field{{Name: "tone", Type: schema.String}}, renames: sm("shade", "tone")}
	next := startServer(t, s.db, after)
	old.upgradeOK(next, after)
	wantRows(t, next, "tasks", "tone", sm(id, "blue"))
}

func TestRefusedChangeIsSentAgainByANewBuild(t *testing.T) {
	s, early := pAnaPair(t, variant{}, tasksWith(color))
	id := early.add("tasks", "title", "Milk", "color", "blue")
	early.syncRefused(1)
	both := tasksWith(color, schema.Field{Name: "size", Type: schema.Int})
	next := startServer(t, s.db, both)
	b := early.becomes(next, both)
	b.wantUnsent(1, 0)
	b.onSync()
	wantRows(t, next, "tasks", "color", sm(id, "blue"))
}

func TestHiddenOwnerIsKeptByANewBuild(t *testing.T) {
	t.Parallel()
	memos := func(more ...schema.Field) variant {
		return variant{names: []string{"memos"}, more: func(app *framework.App, _ bool) {
			app.Entity("memos", framework.EntityConfig{
				Scope:  &entity.ScopeConfig{OwnerField: "author"},
				Fields: append([]schema.Field{{Name: "text", Type: schema.String}, {Name: "author", Type: schema.String, Hidden: true}}, more...),
			})
		}}
	}
	s, old := anaOn(t, memos())
	kept, changed := old.add("memos", "text", "kept"), old.add("memos", "text", "x")
	old.sync()
	old.offMod("memos", changed, "text", "changed")
	b := old.becomes(s, memos(color))
	wantRows(t, b.copy, "memos", "author", sm(kept, b.id(), changed, b.id()))
}

func TestNewFieldEditedBeforeTheFirstSync(t *testing.T) {
	s, old := pAnaPair(t, tasksWith(color), variant{})
	id := old.addSync("tasks", "title", "Milk")
	b := old.becomes(s, tasksWith(color))
	b.mod("tasks", id, "color", "blue")
	b.onSync()
	b.wantBoth(s, "tasks", "color", sm(id, "blue"))
}

func TestRequiredFieldIsGoneAfterAnUpdate(t *testing.T) {
	t.Parallel()
	v := tasksWith(schema.Field{Name: "color", Type: schema.String, Required: true}, schema.Field{Name: "size", Type: schema.String, Default: "small"})
	s, old := anaOn(t, v)
	kept, changed := old.add("tasks", "title", "Milk", "color", "red"), old.add("tasks", "title", "Bread", "color", "red")
	old.sync()
	old.offMod("tasks", changed, "title", "Rye", "color", "blue")
	made := old.add("tasks", "title", "Eggs", "color", "white")
	s.exec(t, `ALTER TABLE tasks DROP COLUMN color`)
	next := startServer(t, s.db, variant{})
	b := old.becomes(next, variant{})
	want := sm(kept, "Milk", changed, "Rye", made, "Eggs")
	wantRows(t, b.copy, "tasks", "title", want)
	body := b.changes()
	contains(t, body, "Task: Rye", "blue", "Task: Eggs", "white", "does not fit the new version of the app")
	chk(t, strings.Count(body, "<dt") == 2, "dt count=%d, want 2", strings.Count(body, "<dt"))
	want[b.add("tasks", "title", "Flour")] = "Flour"
	b.onSync()
	b.wantUnsent(0, 2)
	b.wantBoth(next, "tasks", "title", want)
}

func TestChangesSurviveARenameAndANewType(t *testing.T) {
	t.Parallel()
	common := []schema.Field{{Name: "extra", Type: schema.JSON}, {Name: "loud", Type: schema.Bool}, {Name: "at", Type: schema.Timestamp}}
	before := variant{fields: append([]schema.Field{{Name: "shade", Type: schema.String}, {Name: "size", Type: schema.Int}}, common...)}
	s, old := anaOn(t, before)
	all := kv("shade", "red", "size", 3, "extra", kv("a", 1), "loud", true, "at", "2026-01-02T03:04:05Z", "due_on", "2026-03-04")
	made := func(title, slug string) string {
		body := maps.Clone(all)
		body["title"], body["slug"] = title, slug
		return old.create("tasks", body)
	}
	kept, edited, removed, answered := made("kept", "a"), made("edited", "b"), made("removed", "c"), made("answered", "d")
	old.sync()
	old.offMod("tasks", answered, "shade", "sent")
	old.loseAnswer()
	old.mod("tasks", answered, "notes", "later")
	old.mod("tasks", edited, "shade", "blue", "loud", false, "slug", nil)
	old.transition("tasks", edited, "begin")
	old.mod("tasks", removed, "slug", "tmp")
	old.remove("tasks", removed)
	fresh := made("fresh", "b")
	for _, q := range []string{
		`ALTER TABLE tasks RENAME COLUMN shade TO tone`, `ALTER TABLE tasks DROP COLUMN size`,
		`ALTER TABLE tasks ADD COLUMN size TEXT`, `UPDATE tasks SET size = 'three'`,
		`UPDATE tasks SET tone = 'theirs' WHERE tone = 'sent'`,
	} {
		s.exec(t, q)
	}
	after := variant{fields: append([]schema.Field{{Name: "tone", Type: schema.String}, {Name: "size", Type: schema.String}}, common...), renames: sm("shade", "tone")}
	next := startServer(t, s.db, after)
	b := old.becomes(next, after)
	wantRows(t, b.copy, "tasks", "tone", sm(kept, "red", edited, "blue", answered, "sent", fresh, "red"))
	const stored = "2026-03-04 text, 2026-01-02T03:04:05.000000Z text, {\"a\":1} text"
	wantRows(t, b.copy, "tasks", "CAST(due_on AS TEXT)||' '||typeof(due_on)||', '||CAST(at AS TEXT)||' '||typeof(at)||', '||extra||' '||typeof(extra)",
		sm(kept, stored, edited, stored, answered, stored, fresh, stored))
	wantRows(t, b.copy, "tasks", "typeof(loud)", sm(kept, "integer", edited, "integer", answered, "integer", fresh, "integer"))
	b.onSyncOK()
	for _, h := range []*half{b.copy, next} {
		wantRows(t, h, "tasks", "tone", sm(kept, "red", edited, "blue", answered, "theirs", fresh, "red"))
		wantRows(t, h, "tasks", "slug", sm(kept, "a", edited, "<nil>", answered, "d", fresh, "b"))
		wantRows(t, h, "tasks", "notes", sm(kept, "<nil>", edited, "<nil>", answered, "later", fresh, "<nil>"))
		wantRows(t, h, "tasks", "status", sm(kept, "todo", edited, "doing", answered, "todo", fresh, "todo"))
	}
	for id, want := range sm(kept, "true", edited, "false", answered, "true", fresh, "true") {
		_, row := b.api("GET", "/tasks/"+id, nil)
		got, _ := json.Marshal([]any{row["extra"], row["at"], row["dueOn"], row["loud"]})
		chk(t, string(got) == `[{"a":1},"2026-01-02T03:04:05Z","2026-03-04",`+want+`]`, "%v=%s want loud %s", row["title"], got, want)
	}
}

func TestChangeThatDoesNotFitANewBuildIsShown(t *testing.T) {
	t.Parallel()
	code := schema.Field{Name: "code", Type: schema.String}
	s, old := anaOn(t, tasksWith(code))
	kept := old.addSync("tasks", "title", "kept", "code", "1")
	changed := old.offAdd("tasks", "title", "changed", "code", "1")
	code.Unique = true
	next := startServer(t, s.db, tasksWith(code))
	b := old.becomes(next, tasksWith(code))
	b.wantUnsent(0, 1)
	contains(t, b.changes(), "Task: changed", "does not fit the new version of the app", "Dismiss")
	b.onSync()
	wantRows(t, b.copy, "tasks", "title", sm(kept, "kept"))
	b.decide("dismiss", "tasks", changed)
	b.wantUnsent(0, 0)
}

func TestConfirmedRowThatDoesNotFitANewBuildIsAskedForAgain(t *testing.T) {
	t.Parallel()
	code := schema.Field{Name: "code", Type: schema.String}
	s, old := anaOn(t, tasksWith(code))
	for _, title := range []string{"one", "two"} {
		old.add("tasks", "title", title, "code", "1")
	}
	old.sync()
	old.offline()
	code.Unique = true
	b := old.becomes(s, tasksWith(code))
	var here, named int
	err := b.copy.db.QueryRow(`SELECT (SELECT count(*) FROM tasks), (SELECT count(*) FROM _localfirst_base WHERE entity = 'tasks')`).Scan(&here, &named)
	chk(t, err == nil && here == 1 && named == 1, "here=%d named=%d err=%v", here, named, err)
}

func TestEntityThatIsNoLongerSynced(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string][]framework.AppOption{"tables made anew": nil, "tables kept": {framework.WithoutAutoMigrate()}} {
		t.Run(name, func(t *testing.T) {
			s, old := pAna(t)
			old.add("lists", "name", "synced")
			thrown := old.add("tasks", "title", "synced")
			gone := old.addSync("lists", "name", "gone")
			old.offAdd("lists", "name", "never sent")
			old.remove("lists", gone)
			old.remove("lists", old.add("lists", "name", "made and deleted here"))
			old.mod("tasks", thrown, "title", "edited, then deleted")
			old.remove("tasks", thrown)
			b := old.becomes(s, variant{names: []string{"tags"}, opts: opts})
			b.wantUnsent(0, 3)
			body := b.changes()
			contains(t, body, "never sent", "This kind of record is not synced.")
			chk(t, strings.Count(body, "You deleted this record.") == 2, "deleted count mismatch")
			for _, table := range []string{"lists", "tasks"} {
				chk(t, len(b.copy.rows(t, table, "id")) == 0, "rows left in %s", table)
			}
			b.online()
			a := b.logoutForGood()
			chk(t, len(b.copy.rows(t, "_localfirst_lost", "op")) == 0, "lost outlived logout: %d", a.status)
		})
	}
}

func TestNewRowWithNothingInItIsShownToo(t *testing.T) {
	s, old := pAna(t, owned("nodes", nil, nil))
	old.offAdd("nodes")
	old.becomes(s, variant{}).wantUnsent(0, 1)
}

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
	b.onSync()
	wantRows(t, s, "lists", "name", sm())
}

func TestUpdateThatIsCutShort(t *testing.T) {
	s, old := pAna(t)
	id, gone := old.add("tasks", "title", "Milk"), old.add("tasks", "title", "Flour")
	old.sync()
	old.offMod("tasks", id, "title", "Oat milk")
	made := old.add("tasks", "title", "Eggs")
	old.remove("tasks", gone)
	cut := old.beginUpdate(tasksWith(color))
	cut.exec(t, `INSERT INTO tasks (id, title, status) VALUES ($1, 'a seed', 'todo')`, gone)
	b := old.becomes(s, tasksWith(color))
	wantRows(t, b.copy, "tasks", "title", sm(id, "Oat milk", made, "Eggs"))
	b.wantUnsent(3, 0)
}

func TestUpdateOfAnAppThatMigratesItself(t *testing.T) {
	s, old := pAnaPair(t, tasksWith(color), variant{})
	kept, changed := old.add("tasks", "title", "kept"), old.add("tasks", "title", "changed")
	old.sync()
	old.offMod("tasks", changed, "notes", "mine")
	old.copy.exec(t, `ALTER TABLE tasks ADD COLUMN color TEXT DEFAULT 'grey'`)
	s.exec(t, `UPDATE tasks SET color = 'green'`)
	v := tasksWith(color)
	v.opts = []framework.AppOption{framework.WithoutAutoMigrate()}
	b := old.becomes(s, v)
	b.mod("tasks", kept, "color", "red")
	b.onSyncOK()
	wantRows(t, s, "tasks", "color", sm(kept, "red", changed, "green"))
	wantRows(t, s, "tasks", "notes", sm(kept, "<nil>", changed, "mine"))
}

func TestNewTypeInAnAppThatMigratesItselfIsNoEdit(t *testing.T) {
	t.Parallel()
	size := func(ft schema.FieldType) variant { return tasksWith(schema.Field{Name: "size", Type: ft}) }
	s, old := anaOn(t, size(schema.String))
	kept, changed, answered := old.add("tasks", "title", "a", "size", "3"), old.add("tasks", "title", "b", "size", "3"), old.add("tasks", "title", "c", "size", "3")
	old.sync()
	old.offMod("tasks", answered, "notes", "sent")
	old.loseAnswer()
	old.mod("tasks", changed, "notes", "mine")
	for _, q := range []string{`ALTER TABLE tasks ADD COLUMN size2 INTEGER`, `UPDATE tasks SET size2 = CAST(size AS INTEGER)`, `ALTER TABLE tasks DROP COLUMN size`, `ALTER TABLE tasks RENAME COLUMN size2 TO size`} {
		old.copy.exec(t, q)
		s.exec(t, q)
	}
	s.exec(t, `UPDATE tasks SET size = 7`)
	v := size(schema.Int)
	v.opts = []framework.AppOption{framework.WithoutAutoMigrate()}
	next := startServer(t, s.db, v)
	b := old.becomes(next, v)
	b.mod("tasks", kept, "notes", "later")
	b.onSyncOK()
	wantRows(t, next, "tasks", "size", sm(kept, "7", changed, "7", answered, "7"))
	wantRows(t, next, "tasks", "notes", sm(kept, "later", changed, "mine", answered, "sent"))
}

func TestNewFieldIsNoEditOfAChangeOnItsWay(t *testing.T) {
	t.Parallel()
	red := tasksWith(schema.Field{Name: "color", Type: schema.String, Default: "red"})
	inPlace := red
	inPlace.opts = []framework.AppOption{framework.WithoutAutoMigrate()}
	for name, after := range map[string]variant{"table made anew": red, "table kept": inPlace} {
		t.Run(name, func(t *testing.T) {
			s, old := pAna(t)
			id := old.addSync("tasks", "title", "Bread")
			old.offMod("tasks", id, "notes", "mine")
			made := old.add("tasks", "title", "Milk")
			old.loseAnswer()
			if after.opts != nil {
				old.copy.exec(t, `ALTER TABLE tasks ADD COLUMN color TEXT DEFAULT 'red'`)
			}
			next := startServer(t, s.db, red)
			next.exec(t, `UPDATE tasks SET color = 'blue'`)
			old.upgradeOK(next, after)
			wantRows(t, next, "tasks", "color", sm(id, "blue", made, "blue"))
		})
	}
}

func TestDefaultOfANewFieldIsNoEditOfAnOldRow(t *testing.T) {
	s, old := pAna(t)
	red := tasksWith(schema.Field{Name: "color", Type: schema.String, Default: "red"})
	id := old.addSync("tasks", "title", "Milk")
	old.offMod("tasks", id, "title", "Oat milk")
	next := startServer(t, s.db, red)
	next.exec(t, `UPDATE tasks SET color = 'blue'`)
	old.upgrade(next, red)
	wantRows(t, next, "tasks", "color", sm(id, "blue"))
}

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
		"in turn": {[]string{"shade"}, []string{"hue"}, sm("shade", "tone", "tone", "hue"), []string{`ALTER TABLE tasks RENAME COLUMN shade TO hue`}},
		"in a circle": {[]string{"shade", "hue"}, []string{"shade", "hue"}, sm("shade", "hue", "hue", "shade", "color", "tone"),
			[]string{`ALTER TABLE tasks RENAME COLUMN shade TO x`, `ALTER TABLE tasks RENAME COLUMN hue TO shade`, `ALTER TABLE tasks RENAME COLUMN x TO hue`}},
	} {
		t.Run(name, func(t *testing.T) {
			s, old := pAna(t, tasksWith(text(c.old...)...))
			id := old.addSync("tasks", "title", "Milk", "shade", "red")
			old.offMod("tasks", id, "shade", "typed offline")
			for _, q := range c.sql {
				s.exec(t, q)
			}
			after := variant{fields: append(text(c.now...), schema.Field{Name: "size", Type: schema.Int}), renames: c.renames}
			next := startServer(t, s.db, after)
			old.upgradeOK(next, after)
			wantRows(t, next, "tasks", "hue", sm(id, "typed offline"))
		})
	}
}

func TestEditOfAFieldThatOnlyTheServerSetsNowIsShown(t *testing.T) {
	t.Parallel()
	shade := schema.Field{Name: "shade", Type: schema.String}
	s, old := anaOn(t, tasksWith(shade))
	id := old.addSync("tasks", "title", "Milk", "shade", "red")
	old.offMod("tasks", id, "title", "Oat milk", "shade", "blue")
	shade.ReadOnly = true
	next := startServer(t, s.db, tasksWith(shade))
	b := old.upgrade(next, tasksWith(shade))
	b.wantUnsent(0, 1)
	contains(t, b.changes(), "blue", "does not fit the new version of the app")
	wantRows(t, next, "tasks", "title", sm(id, "Oat milk"))
	wantRows(t, b.copy, "tasks", "shade", sm(id, "red"))
}

func TestUpdateThatIsCutShortAndTakenBack(t *testing.T) {
	s, old := pAna(t)
	id := old.addSync("tasks", "title", "Milk")
	old.offMod("tasks", id, "title", "Oat milk")
	old.beginUpdate(tasksWith(schema.Field{Name: "color", Type: schema.String, Required: true}))
	b := old.upgradeOK(s, variant{})
	b.wantBoth(s, "tasks", "title", sm(id, "Oat milk"))
	b.add("tasks", "title", "Bread")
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
			app.Entity("notes", framework.EntityConfig{
				Scope:  &entity.ScopeConfig{MultiTenant: true, OwnerField: "user_id"},
				Fields: append([]schema.Field{{Name: "user_id", Type: schema.String}, {Name: "text", Type: schema.String}}, more...),
			})
		}
		return v
	}
	s, old := anaOn(t, notes())
	id := old.addSync("notes", "text", "one")
	old.offline()
	b := old.becomes(s, notes(color))
	b.offline()
	st, row := b.api("GET", "/notes/"+id, nil)
	chk(t, st == http.StatusOK, "offline after update: %d %v", st, row)
}

func TestFieldTheServerDoesNotKnowIsRefused(t *testing.T) {
	s, b := pAnaPair(t, variant{}, tasksWith(color))
	id := b.addSync("tasks", "title", "Milk")
	b.mod("tasks", id, "color", "blue", "title", "Oat milk")
	plain := b.addSync("tasks", "title", "Bread")
	b.syncRefused(1)
	wantRows(t, s, "tasks", "title", sm(id, "Milk", plain, "Bread"))
	wantRows(t, b.copy, "tasks", "color", sm(id, "blue", plain, "<nil>"))
	contains(t, b.changes(), "another version of the app", "Color: The server does not take this field.")
}

// --- Refused changes & Undo ---

func TestRefusedChangeIsKeptAndShown(t *testing.T) {
	s, b := pAna(t)
	other := signedIn(t, s, ana, variant{})
	taken := other.addSync("tasks", "title", "first", "slug", "milk")
	mine := b.offAdd("tasks", "title", "second", "slug", "milk")
	b.onSync()
	b.wantUnsent(0, 1)
	wantRows(t, s, "tasks", "title", sm(taken, "first"))
	chk(t, b.copy.rows(t, "tasks", "title")[mine] == "second", "refused task not kept")
	contains(t, b.home().body, "Changes the server refused: 1", `href="/changes"`)
	contains(t, b.changes(), "Task", "second", "milk", "Try again", "Undo my change")
	sent := b.net.changes.Load()
	b.sync()
	chk(t, b.net.changes.Load() == sent, "refused change resent unasked")
	b.mod("tasks", mine, "slug", "oat")
	b.syncOK()
	wantRows(t, b.copy, "tasks", "slug", sm(taken, "milk", mine, "oat"))
	b.offMod("tasks", mine, "slug", nil)
	other.patch("tasks", other.add("tasks", "title", "third"), kv("slug", "rye"))
	other.sync()
	b.mod("tasks", mine, "slug", "rye")
	b.onSync()
	b.wantUnsent(0, 1)
	b.decide("undo", "tasks", mine)
	b.wantUnsent(0, 0)
	chk(t, b.copy.rows(t, "tasks", "slug")[mine] == "oat", "slug after undo=%q", b.copy.rows(t, "tasks", "slug")[mine])
}

func TestEditToADeletedRowIsShown(t *testing.T) {
	s, b := pAna(t)
	id := b.addSync("tasks", "title", "Milk")
	b.offMod("tasks", id, "title", "Oat milk")
	s.exec(t, `DELETE FROM tasks`)
	b.onSync()
	wantRows(t, b.copy, "tasks", "title", sm())
	b.wantUnsent(0, 1)
	contains(t, b.changes(), "Oat milk", "deleted", "Dismiss")
	b.decide("dismiss", "tasks", id)
	b.wantUnsent(0, 0)
	b.sync()
	wantRows(t, s, "tasks", "title", sm())
}

func TestRefusedDeleteCanBeUndone(t *testing.T) {
	s := pServer(t)
	tag := testID(1)
	s.exec(t, `INSERT INTO tags (id, name) VALUES ($1, 'red')`, tag)
	b := signedUp(t, s, ana, "staff")
	b.offDel("tags", tag)
	s.setRoles(t, ana, "reader")
	b.onSync()
	b.wantUnsent(0, 1)
	contains(t, b.changes(), "You deleted this record.", "not allowed")
	b.decide("undo", "tags", tag)
	wantRows(t, b.copy, "tags", "name", sm(tag, "red"))
	b.wantUnsent(0, 0)
}

func TestUndoRemovesARowTheServerNeverHad(t *testing.T) {
	s := pServer(t)
	b := signedUp(t, s, ana, "staff")
	b.offAdd("tags", "name", "red")
	s.setRoles(t, ana, "reader")
	b.onSync()
	b.wantUnsent(0, 1)
	for id := range b.copy.rows(t, "tags", "name") {
		b.decide("undo", "tags", id)
	}
	wantRows(t, b.copy, "tags", "name", sm())
	b.wantUnsent(0, 0)
}

func failing(broken *atomic.Bool, tried *atomic.Int64) variant {
	return variant{more: func(app *framework.App, browser bool) {
		for _, at := range []hook.HookType{hook.AfterCreate, hook.AfterUpdate} {
			app.HookRegistry("lists").RegisterHook(at, func(context.Context, any) error {
				if !browser && broken.Load() {
					tried.Add(1)
					return errors.New("the warehouse is closed")
				}
				return nil
			})
		}
	}}
}

func TestFailureForGoodIsShown(t *testing.T) {
	t.Parallel()
	var broken atomic.Bool
	var tried atomic.Int64
	broken.Store(true)
	s, b := anaOn(t, failing(&broken, &tried))
	id := b.offAdd("lists", "name", "Home")
	for i := range 2 {
		b.add("tasks", "title", pad(i, 600<<10))
	}
	b.online()
	for i := range 4 {
		err := b.syncErr()
		req(t, err != nil && tried.Load() == int64(i+2), "sync %d=%v tried=%d", i+1, err, tried.Load())
		waiting, refused := b.unsent()
		chk(t, waiting+refused == 1 && refused == i/2, "after %d: waiting=%d refused=%d", i+1, waiting, refused)
	}
	contains(t, b.changes(), "List: Home", "The server failed while saving this change")
	broken.Store(false)
	b.sync()
	wantRows(t, s, "lists", "name", sm(id, "Home"))
	b.wantUnsent(0, 0)
	broken.Store(true)
	b.mod("lists", id, "name", "Work")
	chk(t, b.syncErr() != nil, "sync passed when failing")
	b.wantUnsent(1, 0)
}

func TestFailedChangeWaitsForTheNextSync(t *testing.T) {
	t.Parallel()
	var broken atomic.Bool
	var tried atomic.Int64
	broken.Store(true)
	_, b := anaOn(t, failing(&broken, &tried))
	b.offline()
	for i := range 2 {
		b.add("lists", "name", pad(i, 600<<10))
	}
	b.online()
	err := b.syncErr()
	chk(t, err != nil && tried.Load() == 3, "sync=%v tried=%d, want err and 3", err, tried.Load())
}

func TestUndoTakesBackOnlyWhatWasShown(t *testing.T) {
	s, b := pAna(t)
	id := b.addSync("tasks", "title", "Water the plants")
	s.exec(t, `INSERT INTO tasks (id, user_id, title, slug, status) VALUES ($1, 'ben', 't', 'dup', 'todo')`, testID(9))
	b.offMod("tasks", id, "slug", "dup")
	b.onSync()
	contains(t, b.changes(), "Task: Water the plants", `aria-label="Undo my change: Task: Water the plants"`, "Slug: is already in use")
	list := b.refusedList()
	b.offMod("tasks", id, "notes", "written on the train")
	b.press("undo", "tasks", id, list[0].last)
	wantRows(t, b.copy, "tasks", "notes", sm(id, "written on the train"))
	b.wantUnsent(1, 0)
	b.onSync()
	b.wantUnsent(0, 1)
	contains(t, b.changes(), "written on the train", "dup")
	b.decide("undo", "tasks", id)
	wantRows(t, b.copy, "tasks", "notes", sm(id, "<nil>"))
	b.wantUnsent(0, 0)
}

func TestUndoOfASwap(t *testing.T) {
	s, b := pAna(t)
	x, y := b.add("tasks", "title", "x", "slug", "x"), b.add("tasks", "title", "y", "slug", "y")
	b.sync()
	b.offMod("tasks", x, "slug", "tmp")
	b.mod("tasks", y, "slug", "x")
	b.mod("tasks", x, "slug", "y")
	b.onSync()
	b.wantUnsent(0, 2)
	b.decide("retry", "tasks", x)
	b.wantUnsent(0, 2)
	b.decide("undo", "tasks", x)
	b.decide("undo", "tasks", y)
	b.syncOK()
	b.wantBoth(s, "tasks", "slug", sm(x, "x", y, "y"))
}

func TestUndoDuringASync(t *testing.T) {
	s, b := pAna(t)
	s.exec(t, `INSERT INTO tasks (id, user_id, title, slug, status) VALUES ($1, 'ben', 't', 'dup', 'todo')`, testID(9))
	id := b.addSync("tasks", "title", "one")
	b.modSync("tasks", id, "slug", "dup")
	list := b.refusedList()
	s.exec(t, `DELETE FROM tasks WHERE id = $1`, testID(9))
	b.copy.exec(t, `UPDATE _localfirst_refused SET tries = 3`)
	b.net.onPost = func([]byte) {
		b.net.onPost = nil
		wantRows(t, s, "tasks", "slug", sm(id, "dup"))
		chk(t, b.copy.b.device.undo(t.Context(), key{"tasks", id}, list[0].last) == nil, "undo during sync failed")
	}
	b.syncOK()
	b.wantBoth(s, "tasks", "slug", sm(id, "<nil>"))
}

func TestUndoAfterALostAnswer(t *testing.T) {
	s, b := pAna(t)
	id := b.addSync("tasks", "title", "one")
	s.exec(t, `INSERT INTO tasks (id, user_id, title, slug, status) VALUES ($1, 'ben', 't', 'dup', 'todo')`, testID(9))
	b.offMod("tasks", id, "slug", "dup")
	b.transition("tasks", id, "begin")
	b.onSync()
	b.wantUnsent(0, 1)
	list := b.refusedList()
	s.exec(t, `DELETE FROM tasks WHERE id = $1`, testID(9))
	b.copy.exec(t, `UPDATE _localfirst_refused SET tries = 3`)
	b.loseAnswer()
	wantRows(t, s, "tasks", "slug", sm(id, "dup"))
	b.press("undo", "tasks", id, list[0].last)
	wantRows(t, b.copy, "tasks", "slug", sm(id, "<nil>"))
	b.wantUnsent(1, 0)
	b.transition("tasks", id, "begin")
	b.transition("tasks", id, "finish")
	b.onSync()
	wantRows(t, s, "tasks", "slug", sm(id, "<nil>"))
	wantRows(t, s, "tasks", "status", sm(id, "done"))
	b.wantUnsent(0, 0)
}

func TestRecordIsNamedByItsWords(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"lists", "cards"}, more: func(app *framework.App, _ bool) {
		app.Entity("cards", framework.EntityConfig{
			Scope:   &entity.ScopeConfig{OwnerField: "user_id"},
			Display: &entity.DisplayConfig{TitleFields: []string{"list", "front", "back"}},
			Fields: []schema.Field{
				{Name: "user_id", Type: schema.String}, {Name: "list", Type: schema.Relation, To: "lists"},
				{Name: "front", Type: schema.String}, {Name: "back", Type: schema.String},
			},
		})
	}}
	_, b := anaOn(t, v)
	id := b.add("cards", "list", b.add("lists", "name", "Home"), "front", "Q", "back", "A")
	e := b.copy.b.device.entity("cards")
	row, err := e.local(t.Context(), id)
	chk(t, err == nil && e.title(row) == "Q · A", "title=%q err=%v", e.title(row), err)
}

func TestChangesThatCannotBeReadAreNotCalledNone(t *testing.T) {
	_, b := pAna(t)
	contains(t, b.changes(), "No refused changes")
	b.copy.exec(t, `INSERT INTO _localfirst_lost (entity, id, refusal, op) VALUES ('tasks', '1', 'no JSON', '{}')`)
	body := b.changes()
	contains(t, body, "The list could not be read")
	chk(t, !strings.Contains(body, "No refused changes"), "unreadable list called empty")
}

func TestSecurity_ChangesPageTakesOnlyItsOwnForms(t *testing.T) {
	_, b := pAna(t)
	for name, form := range map[string]url.Values{
		"no number":     {"entity": {"tasks"}, "id": {"1"}, "do": {"undo"}},
		"NUL in the id": {"entity": {"tasks"}, "id": {"\x00"}, "do": {"undo"}, "n": {"1"}},
	} {
		a := b.do(ask{method: "POST", path: Path + "/changes", form: form})
		chk(t, a.status == http.StatusBadRequest, "%s: %d, want 400", name, a.status)
	}
}

func TestRowFromTheServerThatDoesNotFitIsShown(t *testing.T) {
	s, b := pAna(t)
	x, y := b.add("tasks", "title", "x"), b.add("tasks", "title", "y")
	b.sync()
	b.offMod("tasks", x, "slug", "one")
	b.mod("tasks", y, "notes", "mine")
	s.exec(t, `UPDATE tasks SET slug = 'one' WHERE id = $1`, y)
	b.online()
	_ = b.syncErr()
	body := b.changes()
	contains(t, body, "Task: x", "is already in use")
	chk(t, !strings.Contains(body, "deleted"), "row called deleted")
	b.decide("undo", "tasks", x)
	b.sync()
	b.wantBoth(s, "tasks", "slug", sm(x, "<nil>", y, "one"))
}
