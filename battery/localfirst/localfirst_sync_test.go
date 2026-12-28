package localfirst

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/sqlite/guard"
	"github.com/lib/pq"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// --- Sync tests ---

func TestChangesReachTheServerAndAnotherBrowser(t *testing.T) {
	pOnBoth(t, func(t *testing.T, s *half) {
		one := signedUp(t, s, ana)
		two := signedIn(t, s, ana, variant{})
		list := one.offAdd("lists", "name", "Home")
		milk := one.add("tasks", "title", "Milk", "listId", list, "price", "12.30", "dueOn", "2026-01-02", "rank", 3)
		bread := one.add("tasks", "title", "Bread")
		one.mod("tasks", milk, "title", "Oat milk")
		one.remove("tasks", bread)
		req(t, len(s.rows(t, "tasks", "title")) == 0, "reached server offline")
		one.onSync()
		two.sync()
		two.wantBoth(s, "tasks", "title", sm(milk, "Oat milk"))
		wantRows(t, two.copy, "tasks", "list_id", sm(milk, list))
		wantRows(t, two.copy, "lists", "name", sm(list, "Home"))
		one.wantUnsent(0, 0)
		two.mod("tasks", milk, "rank", 9)
		two.remove("lists", two.add("lists", "name", "Gone"))
		two.sync()
		one.sync()
		wantRows(t, one.copy, "tasks", "rank", sm(milk, "9"))
		two.remove("tasks", milk)
		two.sync()
		one.sync()
		wantRows(t, one.copy, "tasks", "title", sm())
		one.wantUnsent(0, 0)
	})
}

func TestEditsToDifferentFieldsBothSurvive(t *testing.T) {
	s, one := pAna(t)
	two := signedIn(t, s, ana, variant{})
	id := one.addSync("tasks", "title", "Milk", "notes", "two")
	two.sync()
	one.offline()
	two.offline()
	one.mod("tasks", id, "title", "Oat milk")
	two.mod("tasks", id, "notes", "three", "rank", 4)
	one.online()
	two.online()
	one.sync()
	two.sync()
	one.sync()
	for _, h := range []*half{s, one.copy, two.copy} {
		wantRows(t, h, "tasks", "title", sm(id, "Oat milk"))
		wantRows(t, h, "tasks", "notes", sm(id, "three"))
	}
}

func TestLostAnswerIsAskedForAgain(t *testing.T) {
	pOnBoth(t, func(t *testing.T, s *half) {
		b := signedUp(t, s, ana)
		id := b.offAdd("tasks", "title", "Milk")
		b.transition("tasks", id, "begin")
		b.online()
		b.net.lost.Store(true)
		sent := b.net.changes.Load()
		for range 2 {
			req(t, b.syncErr() != nil, "lost answer passed")
		}
		req(t, b.net.changes.Load()-sent == 2, "sent=%d", b.net.changes.Load()-sent)
		b.net.lost.Store(false)
		b.sync()
		wantRows(t, s, "tasks", "title", sm(id, "Milk"))
		wantRows(t, s, "tasks", "status", sm(id, "doing"))
		b.wantUnsent(0, 0)
	})
}

func TestEditWhileSyncingIsKept(t *testing.T) {
	s, b := pAna(t)
	kept, gone := b.add("tasks", "title", "one", "notes", "n"), b.add("tasks", "title", "two")
	b.sync()
	b.mod("tasks", kept, "title", "sent")
	b.mod("tasks", gone, "title", "sent")
	again := false
	b.net.onPost = func([]byte) {
		if !again {
			again = true
			b.mod("tasks", kept, "title", "later")
			b.remove("tasks", gone)
		}
	}
	b.sync()
	wantRows(t, b.copy, "tasks", "title", sm(kept, "later"))
	b.sync()
	wantRows(t, s, "tasks", "title", sm(kept, "later"))
	b.wantUnsent(0, 0)
}

func TestChangedBackSendsNothing(t *testing.T) {
	_, b := pAna(t)
	id := b.addSync("tasks", "title", "one")
	b.offMod("tasks", id, "title", "two")
	b.mod("tasks", id, "title", "one")
	out, err := b.copy.b.device.collect(t.Context(), newPass())
	req(t, err == nil && len(out.req.Ops) == 0, "ops=%v err=%v", out.req.Ops, err)
	b.onSyncOK()
}

func TestFailedLocalReadIsNotADelete(t *testing.T) {
	s, b := pAna(t)
	id := b.addSync("tasks", "title", "one")
	b.offMod("tasks", id, "title", "two")
	b.online()
	b.copy.exec(t, `ALTER TABLE tasks RENAME COLUMN notes TO notes_hidden`)
	req(t, b.syncErr() != nil, "passed with missing col")
	wantRows(t, s, "tasks", "title", sm(id, "one"))
	b.copy.exec(t, `ALTER TABLE tasks RENAME COLUMN notes_hidden TO notes`)
	b.sync()
	wantRows(t, s, "tasks", "title", sm(id, "two"))
}

func TestRawSQLWriteIsSent(t *testing.T) {
	s, b := pAna(t)
	id := b.addSync("tasks", "title", "one")
	b.copy.exec(t, `UPDATE tasks SET title = 'by hand' WHERE id = $1`, id)
	b.sync()
	wantRows(t, s, "tasks", "title", sm(id, "by hand"))
}

func TestStateGoesThroughTheMoves(t *testing.T) {
	pOnBoth(t, func(t *testing.T, s *half) {
		b := signedUp(t, s, ana)
		id := b.addSync("tasks", "title", "one")
		b.offMove("tasks", id, "begin", "finish")
		b.onSync()
		wantRows(t, s, "tasks", "status", sm(id, "done"))
		chk(t, s.rows(t, "tasks", "done_at")[id] != "<nil>", "missing done_at")
		b.wantUnsent(0, 0)
	})
}

func TestManyRowsArriveOverSeveralAnswers(t *testing.T) {
	pOnBoth(t, func(t *testing.T, s *half) {
		b := signedUp(t, s, ana)
		owner, want := b.id(), map[string]string{}
		for i := range 700 {
			id, title := testID(i), pad(i, 16<<10)
			s.exec(t, `INSERT INTO tasks (id, user_id, title, status) VALUES ($1, $2, $3, 'todo')`, id, owner, title)
			want[id] = title
		}
		before := b.net.posts.Load()
		b.sync()
		chk(t, b.net.posts.Load()-before >= 2, "posts=%d", b.net.posts.Load()-before)
		req(t, maps.Equal(b.copy.rows(t, "tasks", "title"), want), "row mismatch")
		before = b.net.posts.Load()
		out := try(b.copy.b.device.collect(t.Context(), newPass()))(t)
		b.sync()
		chk(t, b.net.posts.Load()-before == 1 && len(out.req.Have["tasks"].Digests) >= 8, "posts=%d digests=%d", b.net.posts.Load()-before, len(out.req.Have["tasks"].Digests))
	})
}

func TestManyChangesGoOutInSeveralRequests(t *testing.T) {
	s, b := pAna(t)
	b.offline()
	want := map[string]string{}
	for i := range 40 {
		title := pad(i, 100<<10)
		want[b.add("tasks", "title", title)] = title
	}
	half := pad(0, 600<<10)
	tooBig := b.add("tasks", "title", "Big", "notes", half)
	b.mod("tasks", tooBig, "title", half)
	want[b.add("tasks", "title", "Milk")] = "Milk"
	var most atomic.Int64
	b.net.onPost = func(sent []byte) { most.Store(max(most.Load(), int64(len(sent)))) }
	b.onSync()
	chk(t, most.Load() <= 1<<20 && most.Load() >= 900<<10, "most=%d", most.Load())
	wantRows(t, s, "tasks", "title", want)
	b.wantUnsent(0, 1)
	contains(t, b.changes(), "This change is too large to send.")
	b.modSync("tasks", tooBig, "title", "Big")
	want[tooBig] = "Big"
	wantRows(t, s, "tasks", "title", want)
	b.wantUnsent(0, 0)
}

func TestValueTheServerCannotReadHoldsUpNoOther(t *testing.T) {
	s, b := pAna(t, tasksWith(schema.Field{Name: "extra", Type: schema.JSON}))
	id := b.addSync("tasks", "title", "Milk")
	b.offline()
	b.copy.exec(t, `UPDATE tasks SET extra = '{"a":1,"A":2}' WHERE id = $1`, id)
	bread := b.add("tasks", "title", "Bread")
	b.onSync()
	wantRows(t, s, "tasks", "title", sm(id, "Milk", bread, "Bread"))
	b.wantUnsent(0, 1)
}

func TestChangeThatFillsARequest(t *testing.T) {
	s, b := pAna(t)
	for i := range 40 {
		b.add("tasks", "title", pad(i, 10))
	}
	b.sync()
	b.sync()
	d := b.copy.b.device
	bits := d.now().Bits["tasks"]
	id := b.offAdd("tasks", "title", pad(0, 10))
	out := try(d.collect(t.Context(), newPass()))(t)
	b.copy.exec(t, `DELETE FROM _localfirst_sent`)
	title := pad(0, 10+maxOpBytes-out.size)
	b.mod("tasks", id, "title", title)
	b.online()
	noErr(t, d.change(t.Context(), func(s *session) { s.Ready = false }))
	more, err := d.round(t.Context(), newPass())
	req(t, err == nil && more, "more=%v err=%v", more, err)
	chk(t, bits != 0 && d.now().Bits["tasks"] == bits && !d.now().Ready, "bits=%d/%d ready=%v", d.now().Bits["tasks"], bits, d.now().Ready)
	var got string
	noErr(t, s.db.QueryRow(`SELECT title FROM tasks WHERE id = $1`, id).Scan(&got))
	chk(t, got == title, "len %d != %d", len(got), len(title))
	more, err = d.round(t.Context(), newPass())
	chk(t, err == nil && !more && d.now().Ready, "next round: more=%v ready=%v err=%v", more, d.now().Ready, err)
	b.wantUnsent(0, 0)
}

func TestSwappedUniqueValuesArrive(t *testing.T) {
	s, b := pAna(t)
	x, y := b.add("tasks", "title", "x", "slug", "x"), b.add("tasks", "title", "y", "slug", "y")
	b.sync()
	for _, q := range []string{`UPDATE tasks SET slug = 'tmp' WHERE slug = 'x'`, `UPDATE tasks SET slug = 'x' WHERE slug = 'y'`, `UPDATE tasks SET slug = 'y' WHERE slug = 'tmp'`} {
		s.exec(t, q)
	}
	b.sync()
	wantRows(t, b.copy, "tasks", "slug", sm(x, "y", y, "x"))
}

func (b *browser) waitForCalls(n int64) {
	b.t.Helper()
	for start := time.Now(); b.net.calls.Load() < n; time.Sleep(settleDelay / 10) {
		req(b.t, time.Since(start) <= 10*time.Second, "change started no sync")
	}
}

func (b *browser) wantNoSync() {
	b.t.Helper()
	before := b.net.calls.Load()
	status, _ := b.api("POST", "/tasks", kv())
	req(b.t, status >= 400, "status=%d", status)
	time.Sleep(4 * settleDelay)
	chk(b.t, b.net.calls.Load() == before, "called server %d times", b.net.calls.Load()-before)
}

func TestARequestThatChangesNothingStartsNoSync(t *testing.T) {
	_, b := pAna(t, variant{prompt: true})
	b.wantNoSync()
	b.offline()
	before := b.net.calls.Load()
	b.add("tasks", "title", "Milk")
	b.waitForCalls(before + 1)
	b.wantNoSync()
}

func TestChangesAfterALostAnswer(t *testing.T) {
	s, b := pAna(t)
	changed := b.addSync("tasks", "title", "one")
	gone := b.offAdd("lists", "name", "Milk")
	b.mod("tasks", changed, "title", "two")
	b.loseAnswer()
	b.remove("lists", gone)
	b.mod("tasks", changed, "title", "one")
	b.onSync()
	for _, h := range []*half{b.copy, s} {
		wantRows(t, h, "lists", "name", sm())
		wantRows(t, h, "tasks", "title", sm(changed, "one"))
	}
	b.wantUnsent(0, 0)
}

func TestChangeSentAgainIsNotAppliedAgain(t *testing.T) {
	pOnBoth(t, func(t *testing.T, s *half) {
		one := signedUp(t, s, ana)
		moved := one.addSync("tasks", "title", "started")
		two := signedIn(t, s, ana, variant{})
		one.offline()
		edited, gone := one.add("tasks", "title", "Milk"), one.add("lists", "name", "gone")
		one.transition("tasks", moved, "begin")
		one.loseAnswer()
		two.sync()
		two.mod("tasks", edited, "title", "Oat milk")
		two.remove("lists", gone)
		two.moveSync("tasks", moved, "finish")
		one.onSync()
		for _, h := range []*half{s, one.copy} {
			wantRows(t, h, "tasks", "title", sm(edited, "Oat milk", moved, "started"))
			wantRows(t, h, "tasks", "status", sm(edited, "todo", moved, "done"))
			wantRows(t, h, "lists", "name", sm())
		}
		one.wantUnsent(0, 0)
	})
}

func TestReceiptsAreOfOneCopy(t *testing.T) {
	s, b := pAna(t)
	id := b.addSync("tasks", "title", "one")
	send := func(name string, n int64, title string) {
		status, out, body := b.raw(syncRequest{User: b.id(), Copy: name, Have: map[string]held{}, Ops: []op{{N: n, Entity: "tasks", ID: id, Set: set("title", title)}}})
		req(t, status == http.StatusOK && len(out.Refused) == 0, "%s: %d %s", name, status, body)
	}
	send("phone", 1, `"from the phone"`)
	send("laptop", 9, `"from the laptop"`)
	send("phone", 1, `"from the phone"`)
	wantRows(t, s, "tasks", "title", sm(id, "from the laptop"))
}

func TestRowIsSentAfterTheOneItPointsAt(t *testing.T) {
	s, b := pAna(t)
	id := b.offAdd("tasks", "title", "first")
	tx := try(b.copy.db.Begin())(t)
	for i := range maxOps + 20 {
		_ = try(tx.Exec(`INSERT INTO lists (id, user_id, name) VALUES ($1, $2, 'x')`, testID(i), b.id()))(t)
	}
	noErr(t, tx.Commit())
	list := b.add("lists", "name", "Home")
	b.mod("tasks", id, "listId", list)
	b.onSyncOK()
	wantRows(t, s, "tasks", "list_id", sm(id, list))
	b.copy.exec(t, `DELETE FROM lists WHERE name = 'x'`)
	b.syncOK()
	wantRows(t, s, "lists", "name", sm(list, "Home"))
}

func TestRowWaitsForAParentThatDoesNotFit(t *testing.T) {
	s, b := pAna(t)
	b.offAdd("tasks", "title", pad(1, 600<<10))
	id := b.add("tasks", "title", "small")
	list := b.add("lists", "name", pad(2, 600<<10))
	b.mod("tasks", id, "listId", list)
	b.onSyncOK()
	chk(t, s.rows(t, "tasks", "list_id")[id] == list, "list_id=%q want %q", s.rows(t, "tasks", "list_id")[id], list)
}

func TestRowWithMoreMovesThanARequestHoldsIsRefused(t *testing.T) {
	s, b := pAna(t)
	id := b.offAdd("tasks", "title", "Milk")
	b.copy.exec(t, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < $1)
		INSERT INTO _localfirst_moves (entity, id, move, state, seq) SELECT 'tasks', $2, 'begin', 'todo', 1 FROM n`, maxOps, id)
	other := b.add("tasks", "title", "Bread")
	b.onSync()
	b.wantUnsent(0, 1)
	wantRows(t, s, "tasks", "title", sm(id, "Milk", other, "Bread"))
	wantRows(t, s, "tasks", "status", sm(id, "todo", other, "todo"))
}

func TestRowWaitsForAParentTheServerFailedOn(t *testing.T) {
	t.Parallel()
	var failed atomic.Bool
	s, b := anaOn(t, variant{more: func(app *framework.App, browser bool) {
		app.HookRegistry("lists").RegisterHook(hook.AfterCreate, func(context.Context, any) error {
			if !browser && failed.CompareAndSwap(false, true) {
				return errors.New("busy")
			}
			return nil
		})
	}})
	list := b.offAdd("lists", "name", "Home")
	id := b.add("tasks", "title", "Milk", "listId", list)
	b.online()
	chk(t, b.syncErr() != nil, "expected error")
	b.wantUnsent(2, 0)
	b.syncOK()
	wantRows(t, s, "tasks", "list_id", sm(id, list))
}

func TestRowWaitsForAParentTheServerRefused(t *testing.T) {
	t.Parallel()
	v := owned("nodes", nil, nil, schema.Field{Name: "next_id", Type: schema.Relation, To: "nodes"}, schema.Field{Name: "code", Type: schema.String, Unique: true})
	s, b := anaOn(t, v)
	s.exec(t, `INSERT INTO nodes (id, user_id, title, code) VALUES ($1, 'ben', 't', 'dup')`, testID(9))
	parent := b.offAdd("nodes", "title", "parent", "code", "dup")
	child := b.add("nodes", "title", "child", "nextId", parent)
	b.online()
	for range 2 {
		b.sync()
		b.wantUnsent(1, 1)
	}
	b.mod("nodes", parent, "code", "free")
	b.syncOK()
	chk(t, s.rows(t, "nodes", "next_id")[child] == parent, "next_id=%q", s.rows(t, "nodes", "next_id")[child])
}

func TestRefusedRowsThatPointAtEachOtherAreShown(t *testing.T) {
	t.Parallel()
	v := owned("nodes", nil, nil, schema.Field{Name: "next_id", Type: schema.Relation, To: "nodes"}, schema.Field{Name: "code", Type: schema.String, Unique: true})
	s, b := anaOn(t, v)
	s.exec(t, `INSERT INTO nodes (id, user_id, title, code) VALUES ($1, 'ben', 't', 'a'), ($2, 'ben', 't', 'b')`, testID(8), testID(9))
	x, y := b.add("nodes", "title", "x"), b.add("nodes", "title", "y")
	b.sync()
	b.offMod("nodes", x, "nextId", y, "code", "a")
	b.mod("nodes", y, "nextId", x, "code", "b")
	b.onSync()
	b.wantUnsent(0, 2)
}

func TestRowsThatPointAtEachOtherAreSent(t *testing.T) {
	s, b := pAna(t, owned("nodes", nil, nil, schema.Field{Name: "next_id", Type: schema.Relation, To: "nodes"}))
	b.offline()
	x, y := b.add("nodes", "title", "x"), b.add("nodes", "title", "y")
	b.onSync()
	b.offMod("nodes", x, "nextId", y)
	b.mod("nodes", y, "nextId", x)
	last := b.add("nodes", "title", "3")
	before := b.add("nodes", "title", "2", "nextId", last)
	first := b.add("nodes", "title", "1", "nextId", before)
	b.onSyncOK()
	wantRows(t, s, "nodes", "next_id", sm(x, y, y, x, last, "<nil>", before, last, first, before))
}

func TestNewRowsThatPointAtEachOtherAreSent(t *testing.T) {
	t.Parallel()
	link := func(name, to string, required bool) schema.Field {
		return schema.Field{Name: name, Type: schema.Relation, To: to, Required: required}
	}
	v := variant{names: []string{"projects", "steps"}, more: func(app *framework.App, _ bool) {
		for n, f := range map[string]schema.Field{"projects": link("first_id", "steps", false), "steps": link("project_id", "projects", true)} {
			app.Entity(n, framework.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "user_id"},
				Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "title", Type: schema.String}, f, link("next_id", n, false)}})
		}
	}}
	s, b := anaOn(t, v)
	b.offline()
	first, itself := map[string]string{}, map[string]string{}
	for range 2 {
		p := b.add("projects", "title", "Trip")
		st := b.add("steps", "title", "Pack", "projectId", p)
		b.mod("projects", p, "firstId", st, "nextId", p)
		first[p], itself[p] = st, p
	}
	b.onSyncOK()
	for _, h := range []*half{s, b.copy} {
		wantRows(t, h, "projects", "first_id", first)
		wantRows(t, h, "projects", "next_id", itself)
	}
}

func TestTooManyRowsStillSendsChanges(t *testing.T) {
	s, b := pAna(t, variant{maxRows: 5})
	id := b.addSync("tasks", "title", "one")
	for i := range 6 {
		s.exec(t, `INSERT INTO tasks (id, user_id, title, status) VALUES ($1, $2, 't', 'todo')`, testID(i), b.id())
	}
	s.exec(t, `INSERT INTO lists (id, user_id, name) VALUES ($1, $2, 'Home')`, testID(1), b.id())
	b.offMod("tasks", id, "title", "ana's")
	b.online()
	err := b.syncErr()
	chk(t, err != nil && !errors.Is(err, errOffline), "sync=%v", err)
	b.wantUnsent(0, 0)
	wantRows(t, b.copy, "lists", "name", sm(testID(1), "Home"))
	chk(t, s.rows(t, "tasks", "title")[id] == "ana's", "title=%q", s.rows(t, "tasks", "title")[id])
	s.exec(t, `UPDATE tasks SET title = 'newer' WHERE id = $1`, id)
	_ = b.syncErr()
	chk(t, s.rows(t, "tasks", "title")[id] == "newer", "overwrote newer")
}

func TestRestoreAndPurgeOfASyncedRowAreRefused(t *testing.T) {
	s, b := pAna(t)
	ch, err := b.copy.app.CrudHandler("tasks")
	noErr(t, err)
	ctx := handler.SetUser(t.Context(), b.copy.b.device.now().User)
	id := b.addSync("tasks", "title", "Milk")
	b.offDel("tasks", id)
	err = ch.PurgeOne(ctx, id)
	chk(t, err != nil && strings.Contains(err.Error(), "Config.Online"), "purge=%v", err)
	chk(t, ch.RestoreOne(ctx, id) == nil, "restore unsent delete")
	b.remove("tasks", id)
	b.loseAnswer()
	err = ch.RestoreOne(ctx, id)
	chk(t, err != nil && strings.Contains(err.Error(), "Config.Online"), "restore lost=%v", err)
	b.onSync()
	chk(t, crud.IsNotFound(errors.Join(ch.RestoreOne(ctx, id), ch.PurgeOne(ctx, id))), "expected not found")
	chk(t, b.copy.app.HookRegistry("tasks").ExecuteHooks(ctx, hook.BeforeDelete, 7) != nil, "unnamed delete passed")
	mine := b.offAdd("tasks", "title", "never sent")
	b.remove("tasks", mine)
	chk(t, ch.PurgeOne(ctx, mine) == nil, "purge unsent")
	b.onSyncOK()
	wantRows(t, s, "tasks", "title", sm())
}

func TestRowWhoseKeyChanges(t *testing.T) {
	s, b := pAna(t)
	id := b.addSync("lists", "name", "Home")
	b.copy.exec(t, `UPDATE lists SET id = $1 WHERE id = $2`, testID(7), id)
	b.sync()
	b.wantBoth(s, "lists", "name", sm(testID(7), "Home"))
	b.offline()
	id = b.add("tasks", "title", "Milk")
	b.transition("tasks", id, "begin")
	b.copy.exec(t, `UPDATE tasks SET id = $1 WHERE id = $2`, testID(8), id)
	b.onSync()
	wantRows(t, s, "tasks", "status", sm(testID(8), "doing"))
}

func TestChangedBackIsTheServersRowAgain(t *testing.T) {
	s, b := pAna(t)
	id := b.addSync("tasks", "title", "one")
	b.offMod("tasks", id, "title", "two")
	b.mod("tasks", id, "title", "one")
	b.onSync()
	chk(t, b.copy.rows(t, "tasks", "updated_at")[id] == s.rows(t, "tasks", "updated_at")[id], "updated_at diverged")
}

func TestRowSetAsideKeepsWhatWasTyped(t *testing.T) {
	s, b := pAna(t)
	x, y := b.add("tasks", "title", "x"), b.add("tasks", "title", "y")
	b.sync()
	b.offMod("tasks", x, "slug", "one")
	b.online()
	s.exec(t, `UPDATE tasks SET slug = 'one' WHERE id = $1`, y)
	typed := false
	b.net.onPost = func([]byte) {
		if !typed {
			typed = true
			b.mod("tasks", y, "notes", "typed")
		}
	}
	_ = b.syncErr()
	contains(t, b.changes(), "Another record holds the same value.", "typed", "Dismiss")
}

func TestEmptiedFieldStaysEmpty(t *testing.T) {
	s, b := pAna(t, tasksWith(schema.Field{Name: "color", Type: schema.String, Default: "red"}))
	b.offline()
	emptied, left := b.add("tasks", "title", "x"), b.add("tasks", "title", "y")
	b.mod("tasks", emptied, "color", nil)
	b.onSyncOK()
	wantRows(t, s, "tasks", "color", sm(emptied, "<nil>", left, "red"))
}

func TestNewRowsArriveInTheirOrder(t *testing.T) {
	s, b := pAna(t)
	b.offline()
	for i := range 12 {
		b.add("tasks", "title", pad(i, 6))
	}
	b.onSync()
	rs, err := s.db.Query(`SELECT title FROM tasks ORDER BY created_at`)
	noErr(t, err)
	defer rs.Close()
	n := 0
	for ; rs.Next(); n++ {
		var title string
		chk(t, rs.Scan(&title) == nil && title == pad(n, 6), "row %d=%q", n, title)
	}
	chk(t, rs.Err() == nil && n == 12, "n=%d err=%v", n, rs.Err())
}

func TestAnswerWithABucketThereIsNot(t *testing.T) {
	_, b := pAna(t)
	id := b.addSync("tasks", "title", "Milk")
	for _, bad := range []bucket{{N: 1}, {N: -1}, {Bits: -1}, {Bits: maxBits + 1}} {
		b.net.saw = func(res *http.Response) {
			raw, _ := io.ReadAll(res.Body)
			var in syncResponse
			if json.Unmarshal(raw, &in) == nil && in.User != nil {
				in.Buckets = map[string][]bucket{"tasks": {bad}}
				raw, _ = json.Marshal(in)
			}
			res.Body = io.NopCloser(bytes.NewReader(raw))
		}
		chk(t, b.syncErr() != nil, "accepted %+v", bad)
	}
	wantRows(t, b.copy, "tasks", "title", sm(id, "Milk"))
}

// --- Comparison & pagination tests ---

func (h *half) addTask(t *testing.T, b *browser, id, notes string) {
	t.Helper()
	h.exec(t, `INSERT INTO tasks (id, user_id, title, notes, status) VALUES ($1, $2, 't', $3, 'todo')`, id, b.id(), notes)
}

func (b *browser) answers(have map[string]held) (sizes []int, ids map[string]bool) {
	b.t.Helper()
	ids = map[string]bool{}
	for req0 := (syncRequest{User: b.id(), Have: have}); ; {
		status, out, body := b.raw(req0)
		req(b.t, status == http.StatusOK && out.Problem == "", "%d %.300s", status, body)
		sizes = append(sizes, len(body))
		for _, k := range out.Buckets["tasks"] {
			for _, r := range k.Rows {
				ids[r.ID] = true
			}
		}
		if req0.From = out.Next; req0.From == nil {
			return sizes, ids
		}
	}
}

func TestLongRowsComeInParts(t *testing.T) {
	pOnBoth(t, func(t *testing.T, s *half) {
		b := signedUp(t, s, ana)
		const n, size = 60, 200 << 10
		want := map[string]string{}
		for i := range n {
			s.addTask(t, b, testID(i), pad(i, size))
			want[testID(i)] = pad(i, size)
		}
		sizes, ids := b.answers(map[string]held{"tasks": empty()})
		chk(t, len(ids) == n, "ids=%d want %d", len(ids), n)
		for _, got := range sizes {
			chk(t, got <= answerBytes+2*bucketBytes+pageBytes, "answer=%d", got)
		}
		b.sync()
		wantRows(t, b.copy, "tasks", "notes", want)
		s.exec(t, `UPDATE tasks SET title = 'new' WHERE id = $1`, testID(1))
		sizes, _ = b.answers(b.held())
		chk(t, len(sizes) == 1 && sizes[0] <= answerBytes/2, "sizes=%v", sizes)
	})
}

func (h *half) thirty(t *testing.T, b *browser) {
	t.Helper()
	for i := range 30 {
		h.addTask(t, b, testID(i), pad(i, 200<<10))
	}
	h.exec(t, `UPDATE tasks SET slug = 's' || substr(notes, 5, 2)`)
	b.sync()
}

func TestValueThatALaterAnswerFrees(t *testing.T) {
	s, b := pAna(t)
	s.thirty(t, b)
	s.exec(t, `UPDATE tasks SET slug = 'n' || slug`)
	s.exec(t, `UPDATE tasks SET slug = 's' || substr('0' || ((substr(slug, 3) + 1) % 30), -2)`)
	b.sync()
	wantRows(t, b.copy, "tasks", "slug", s.rows(t, "tasks", "slug"))
}

func TestRowThatAChangeWritesAfterItWasCompared(t *testing.T) {
	s := pServer(t, variant{more: func(app *framework.App, browser bool) {
		app.HookRegistry("tags").RegisterHook(hook.AfterCreate, func(ctx context.Context, _ any) error {
			if browser {
				return nil
			}
			return inWrite(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `UPDATE lists SET name = 'has a tag'`)
				return err
			})
		})
	}})
	b := signedUp(t, s, ana, "staff")
	list := b.add("lists", "name", "L")
	s.thirty(t, b)
	s.exec(t, `UPDATE tasks SET title = 'new'`)
	b.offAdd("tasks", "title", pad(1, 600<<10))
	b.add("tags", "name", pad(2, 600<<10))
	b.onSync()
	wantRows(t, b.copy, "lists", "name", sm(list, "has a tag"))
}

func (b *browser) held() map[string]held {
	b.t.Helper()
	out := try(b.copy.b.device.collect(b.t.Context(), newPass()))(b.t)
	return out.req.Have
}

func (b *browser) wantNoCopy() {
	b.t.Helper()
	chk(b.t, b.syncErr() != nil, "incomplete copy passed")
	chk(b.t, b.home().fromNetwork, "page came from incomplete copy")
}

func TestMoreThanABrowserHoldsIsRefused(t *testing.T) {
	t.Parallel()
	for name, v := range map[string]variant{"rows": {maxRows: 3}, "bytes": {maxSize: 3 << 20}} {
		t.Run(name, func(t *testing.T) {
			s, b := pAna(t, v)
			for i := range 4 {
				s.addTask(t, b, testID(i), pad(i, 800<<10))
			}
			_, out, body := b.raw(syncRequest{User: b.id(), Have: map[string]held{"tasks": empty()}})
			req(t, out.Buckets["tasks"] == nil && strings.Contains(out.Problem, "tasks") && strings.Contains(out.Problem, "3"), "%.300s", body)
			err := b.syncErr()
			req(t, err != nil && !errors.Is(err, errOffline), "sync=%v", err)
			late := openBrowserWith(t, s, sqliteDB(t), v)
			late.signIn(ana)
			late.wantNoCopy()
		})
	}
}

func TestRowTooDeepToSendIsLeftOut(t *testing.T) {
	s, b := pAna(t, tasksWith(schema.Field{Name: "extra", Type: schema.JSON}))
	s.addTask(t, b, testID(1), "deep")
	s.addTask(t, b, testID(2), "flat")
	s.exec(t, `UPDATE tasks SET extra = $1 WHERE id = $2`, strings.Repeat("[", 9996)+strings.Repeat("]", 9996), testID(1))
	err := b.syncErr()
	chk(t, err != nil && strings.Contains(err.Error(), "tasks"), "sync=%v", err)
	wantRows(t, b.copy, "tasks", "notes", sm(testID(2), "flat"))
}

func idsIn(buckets []bucket) (ids []string) {
	for _, part := range buckets {
		for _, r := range part.Rows {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

func testSecondRead(t *testing.T, second func(map[string]any) error, left int) {
	reads := 0
	v := tasksWith(schema.Field{Name: "extra", Type: schema.JSON})
	v.more = func(app *framework.App, browser bool) {
		if !browser {
			framework.OnAfterList(app, "tasks", func(_ context.Context, p *hook.ListPayload) error {
				i := slices.IndexFunc(p.Results, func(r map[string]any) bool { return r["id"] == testID(1) })
				if i >= 0 && func() bool { reads++; return reads == 2 }() {
					return second(p.Results[i])
				}
				return nil
			})
		}
	}
	s, b := anaOn(t, v)
	for i := range 6 {
		s.addTask(t, b, testID(i), pad(i, answerBytes/6+1))
	}
	status, out, body := b.raw(syncRequest{User: b.id(), Have: map[string]held{"tasks": empty()}})
	ids := idsIn(out.Buckets["tasks"])
	chk(t, status == http.StatusOK && reads == 2 && len(ids) == left && !slices.Contains(ids, testID(1)), "reads=%d status=%d ids=%d %.80s", reads, status, len(ids), body)
	chk(t, (out.Problem != "") == (left == 0), "problem=%q left=%d", out.Problem, left)
}

func TestSecondReadOfLongRows(t *testing.T) {
	t.Parallel()
	deep := json.RawMessage(strings.Repeat("[", 9996) + strings.Repeat("]", 9996))
	for name, c := range map[string]struct {
		second func(map[string]any) error
		left   int
	}{
		"a row is too deep now": {func(r map[string]any) error { r["extra"] = deep; return nil }, 5},
		"a hook fails now":      {func(map[string]any) error { return errors.New("the holidays did not load") }, 0},
	} {
		t.Run(name, func(t *testing.T) { t.Parallel(); testSecondRead(t, c.second, c.left) })
	}
}

func onTags(f func() error) variant {
	return variant{more: func(app *framework.App, browser bool) {
		if !browser {
			framework.OnBeforeList(app, "tags", func(context.Context, *hook.ListPayload) error { return f() })
		}
	}}
}

func TestReadHookThatFailsHoldsUpNoOtherEntity(t *testing.T) {
	t.Parallel()
	var fails error
	s := startServer(t, sqliteDB(t), onTags(func() error { return fails }))
	b := signedUp(t, s, ana, "staff")
	tag := b.addSync("tags", "name", "red")
	fails = errors.New("the list of holidays did not load")
	id := b.offAdd("lists", "name", "Home")
	b.mod("tags", tag, "name", "blue")
	b.online()
	err := b.syncErr()
	chk(t, err != nil && strings.Contains(err.Error(), "tags") && !strings.Contains(err.Error(), "holidays"), "sync=%v", err)
	b.wantUnsent(0, 0)
	wantRows(t, s, "lists", "name", sm(id, "Home"))
	wantRows(t, b.copy, "tags", "name", sm(tag, "blue"))
}

func TestReadHookMayRefuseAPersonAnEntity(t *testing.T) {
	t.Parallel()
	var refuses error
	s := startServer(t, sqliteDB(t), onTags(func() error { return refuses }))
	b := signedUp(t, s, ana, "staff")
	tag := b.addSync("tags", "name", "red")
	wantRows(t, b.copy, "tags", "name", sm(tag, "red"))
	for _, refuses = range []error{handler.Fail(http.StatusForbidden, i18n.StatusPhrase(http.StatusForbidden)), fmt.Errorf("not on a Sunday: %w", crud.ErrForbidden)} {
		b.sync()
		wantRows(t, b.copy, "tags", "name", sm())
		refuses = nil
		b.sync()
		wantRows(t, b.copy, "tags", "name", sm(tag, "red"))
	}
}

func TestComparisonGoesOnAfterAnEntityIsGone(t *testing.T) {
	s, b := pAna(t)
	for i := range 8 {
		s.addTask(t, b, testID(i), "")
	}
	_, out, _ := b.raw(syncRequest{User: b.id(), From: &cursor{Entity: "gone", Bits: 1, N: 1}, Have: map[string]held{"lists": empty(), "tasks": empty()}})
	chk(t, len(idsIn(out.Buckets["tasks"])) == 8, "got %d", len(idsIn(out.Buckets["tasks"])))
}

func TestReorderedPagesAreReadOnce(t *testing.T) {
	s, b := pAna(t, variant{more: func(app *framework.App, browser bool) {
		if !browser {
			framework.OnAfterList(app, "tasks", func(_ context.Context, p *hook.ListPayload) error { slices.Reverse(p.Results); return nil })
		}
	}})
	var want []string
	for i := range 3 * firstPage {
		s.addTask(t, b, testID(i), "")
		want = append(want, testID(i))
	}
	_, out, _ := b.raw(syncRequest{User: b.id(), Have: map[string]held{"tasks": empty()}})
	ids := slices.Sorted(slices.Values(idsIn(out.Buckets["tasks"])))
	chk(t, slices.Equal(ids, want) && out.Problem == "", "%d/%d problem=%q", len(ids), len(want), out.Problem)
}

func TestLongRowsAreReadAFewAtATime(t *testing.T) {
	t.Parallel()
	const size = 200 << 10
	var pages []int
	s, b := anaOn(t, variant{more: func(app *framework.App, browser bool) {
		if !browser {
			framework.OnAfterList(app, "tasks", func(_ context.Context, p *hook.ListPayload) error { pages = append(pages, len(p.Results)); return nil })
		}
	}})
	for i := range firstPage + 20 {
		s.addTask(t, b, testID(i), pad(i, size))
	}
	pages = nil
	b.raw(syncRequest{User: b.id(), Have: map[string]held{"tasks": empty()}})
	chk(t, len(pages) >= 2 && slices.Max(pages[1:]) <= 1+pageBytes/size, "pages=%v", pages)
}

func TestLongRowsAreNotAllInMemory(t *testing.T) {
	t.Parallel()
	l := listing{whole: true}
	for i := range 12 {
		raw := json.RawMessage(`"` + pad(i, 1<<20) + `"`)
		l.add(row{ID: testID(i), Row: raw, size: len(raw)})
		held := 0
		for _, r := range l.rows {
			held += len(r.Row)
		}
		req(t, held <= answerBytes, "%d bytes after %d rows", held, i+1)
	}
}

// --- State machine transition tests ---

func states(values ...string) schema.Field {
	return schema.Field{Name: "status", Type: schema.Enum, Values: values, Default: values[0]}
}

func TestServerMakesTheMoveThePersonMade(t *testing.T) {
	t.Parallel()
	v := owned("tickets", &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{
		{Key: "resolve", From: []string{"open"}, To: "closed", Stamp: "resolved_at"},
		{Key: "reject", From: []string{"open"}, To: "closed", Stamp: "rejected_at"},
		{Key: "reopen", From: []string{"closed"}, To: "open", Stamp: "reopened_at"},
	}}, nil, states("open", "closed"),
		schema.Field{Name: "resolved_at", Type: schema.Timestamp}, schema.Field{Name: "rejected_at", Type: schema.Timestamp}, schema.Field{Name: "reopened_at", Type: schema.Timestamp})
	onBothWith(t, v, func(t *testing.T, s *half) {
		register(t, s, ana)
		b := signedIn(t, s, ana, v)
		fresh := b.offAdd("tickets", "title", "x")
		b.transition("tickets", fresh, "reject")
		b.onSync()
		b.offMove("tickets", fresh, "reopen", "reject")
		there := b.add("tickets", "title", "y")
		b.transition("tickets", there, "resolve", "reopen")
		b.onSyncOK()
		wantRows(t, s, "tickets", "status", sm(fresh, "closed", there, "open"))
		for id, want := range map[string][3]bool{fresh: {false, true, true}, there: {true, false, true}} {
			for i, stamp := range []string{"resolved_at", "rejected_at", "reopened_at"} {
				chk(t, (s.rows(t, "tickets", stamp)[id] != "<nil>") == want[i], "%s %s", id, stamp)
			}
		}
	})
}

func TestServerTakesNoShortcut(t *testing.T) {
	t.Parallel()
	v := owned("jobs", &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{
		{Key: "force_close", From: []string{"open", "doing"}, To: "closed", Permission: "jobs:force"},
		{Key: "begin", From: []string{"open"}, To: "doing"},
		{Key: "finish", From: []string{"doing"}, To: "closed"},
	}}, nil, states("open", "doing", "closed"))
	s, b := anaOn(t, v)
	id := b.offAdd("jobs", "title", "x")
	b.transition("jobs", id, "begin", "finish")
	b.onSyncOK()
	wantRows(t, s, "jobs", "status", sm(id, "closed"))
}

func TestMovesTheServerIsPastAreSkipped(t *testing.T) {
	s, one := pAna(t)
	id := one.addSync("tasks", "title", "x")
	two := signedIn(t, s, ana, variant{})
	one.offMove("tasks", id, "begin", "finish")
	two.moveSync("tasks", id, "begin")
	one.onSyncOK()
	wantRows(t, s, "tasks", "status", sm(id, "done"))
	one.offMove("tasks", id, "reopen", "begin")
	two.sync()
	two.moveSync("tasks", id, "reopen")
	s.exec(t, `UPDATE tasks SET status = 'done' WHERE id = $1`, id)
	one.onSync()
	wantRows(t, s, "tasks", "status", sm(id, "doing"))
}

func TestStateThatIsNotReachedIsRefused(t *testing.T) {
	t.Parallel()
	v := owned("posts", &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{
		{Key: "submit", From: []string{"draft"}, To: "review"},
		{Key: "publish", From: []string{"review"}, To: "published", System: true},
	}}, nil, states("draft", "review", "published"))
	onBothWith(t, v, func(t *testing.T, s *half) {
		register(t, s, ana)
		b := signedIn(t, s, ana, v)
		kept := op{Entity: "posts", ID: testID(9), New: true, Set: set("title", `"x"`)}
		req(t, len(b.send(kept)) == 0, "plain create")
		submit, publish := move{Key: "submit", From: "draft"}, move{Key: "publish", From: "review"}
		for name, o := range map[string]op{
			"a new row past its first state": {ID: testID(1), New: true, Set: set("title", `"x"`, "status", `"published"`)},
			"a state there is not":           {ID: testID(2), New: true, Set: set("title", `"x"`, "status", `"nonsense"`)},
			"moves that end elsewhere":       {ID: testID(3), New: true, Set: set("title", `"x"`, "status", `"published"`), Moves: []move{submit}},
			"a move only the app makes":      {ID: testID(4), New: true, Set: set("title", `"x"`, "status", `"published"`), Moves: []move{submit, publish}},
			"a move there is not":            {ID: testID(5), New: true, Set: set("title", `"x"`, "status", `"review"`), Moves: []move{{Key: "jump", From: "draft"}}},
			"a state with no move":           {ID: kept.ID, Set: set("status", `"review"`)},
			"the app's move on its own":      {ID: kept.ID, Set: set("status", `"published"`), Moves: []move{publish}},
		} {
			o.Entity = "posts"
			no := b.send(o)
			chk(t, len(no) == 1 && no[0].Status >= 400 && no[0].Status < 500, "%s: %v", name, no)
		}
		wantRows(t, s, "posts", "status", sm(kept.ID, "draft"))
	})
}

func TestUndoOfTheMovesOfANewRow(t *testing.T) {
	_, b := pAna(t, variant{maxRows: 1, more: func(app *framework.App, browser bool) {
		app.HookRegistry("tasks").RegisterHook(hook.BeforeUpdate, func(ctx context.Context, _ any) error {
			if !browser && crud.TransitionFromContext(ctx) == "finish" {
				return errors.New("not yet")
			}
			return nil
		})
	}})
	b.addSync("tasks", "title", "one")
	id := b.offAdd("tasks", "title", "two")
	b.transition("tasks", id, "begin", "finish")
	b.online()
	chk(t, b.syncErr() != nil, "expected error")
	b.wantUnsent(0, 1)
	b.decide("undo", "tasks", id)
	chk(t, b.copy.rows(t, "tasks", "status")[id] == "todo" && b.copy.rows(t, "tasks", "done_at")[id] == "<nil>", "undo state")
}

func TestMovesAreMadeOnce(t *testing.T) {
	s, b := pAna(t)
	id := b.add("tasks", "title", "Milk")
	b.moveSync("tasks", id, "begin", "finish", "reopen")
	before := s.rows(t, "tasks", "done_at")
	b.modSync("tasks", id, "title", "Bread")
	wantRows(t, s, "tasks", "title", sm(id, "Bread"))
	wantRows(t, s, "tasks", "done_at", before)
}

func TestNewRowStartsWhereThePersonStartedIt(t *testing.T) {
	t.Parallel()
	v := owned("posts", &entity.StatesConfig{Field: "status", Initial: []string{"draft", "review"}, Transitions: []entity.Transition{
		{Key: "submit", From: []string{"draft"}, To: "review"}, {Key: "publish", From: []string{"review"}, To: "published"},
	}}, nil, states("draft", "review", "published"))
	s, b := anaOn(t, v)
	id := b.offAdd("posts", "title", "x", "status", "review")
	b.transition("posts", id, "publish")
	b.onSyncOK()
	wantRows(t, s, "posts", "status", sm(id, "published"))
}

func TestMovesOfADeletedRowAreNotTheNextOnes(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"things"}, more: func(app *framework.App, _ bool) {
		things := ownRows(schema.Field{Name: "code", Type: schema.String, Required: true}, states("todo", "doing", "done"))
		things.PrimaryKey = []string{"code"}
		things.States = &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{
			{Key: "begin", From: []string{"todo"}, To: "doing"}, {Key: "finish", From: []string{"doing"}, To: "done"}}}
		app.Entity("things", things)
	}}
	for name, between := range map[string]func(*browser){"synced since": (*browser).sync, "not synced since": func(*browser) {}} {
		t.Run(name, func(t *testing.T) {
			s, b := pAna(t, v)
			fresh := func() {
				status, row := b.api("POST", "/things", kv("code", "K1", "title", "x"))
				req(t, status == http.StatusCreated, "%d %v", status, row)
			}
			fresh()
			b.transition("things", "K1", "begin")
			between(b)
			b.transition("things", "K1", "finish")
			b.remove("things", "K1")
			between(b)
			fresh()
			b.syncOK()
			var state string
			chk(t, s.db.QueryRow(`SELECT status FROM things WHERE code = 'K1'`).Scan(&state) == nil && state == "todo", "state=%q", state)
		})
	}
}

// --- Commit ambiguity & brittle connection tests ---

var errLine = errors.New("the connection broke")

type line struct {
	breaks, down, unmarked atomic.Bool
	committed, stays       bool
	hangUp                 atomic.Pointer[context.CancelFunc]
}

type lineConnector struct {
	driver.Connector
	l *line
}
type lineConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}
type brittle struct {
	lineConn
	l *line
}
type lastWord struct {
	driver.Tx
	l *line
}

func (c lineConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if c.l.down.Load() {
		return nil, errLine
	}
	in, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return brittle{in.(lineConn), c.l}, nil
}
func (c brittle) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.lineConn.BeginTx(ctx, opts)
	return lastWord{tx, c.l}, err
}
func (c brittle) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(query, "INSERT INTO "+receiptTable) && c.l.unmarked.CompareAndSwap(true, false) {
		return nil, errLine
	}
	return c.lineConn.ExecContext(ctx, query, args)
}
func (c brittle) ResetSession(ctx context.Context) error {
	if c.l.down.Load() {
		return driver.ErrBadConn
	}
	return c.lineConn.ResetSession(ctx)
}
func (t lastWord) Commit() error {
	if !t.l.breaks.CompareAndSwap(true, false) {
		return t.Tx.Commit()
	}
	t.l.down.Store(t.l.stays)
	end := t.Tx.Rollback
	if t.l.committed {
		end = t.Tx.Commit
	}
	err := errors.Join(errLine, end())
	if hangUp := t.l.hangUp.Load(); hangUp != nil {
		(*hangUp)()
		time.Sleep(20 * time.Millisecond)
	}
	return err
}

func overLine(t *testing.T, conn *sql.DB, l *line) *sql.DB {
	t.Helper()
	var at string
	var c driver.Connector
	var err error
	if conn.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&at) == nil {
		c, err = conn.Driver().(driver.DriverContext).OpenConnector("file:" + at)
	} else {
		noErr(t, conn.QueryRow(`SELECT current_schema()`).Scan(&at))
		dsn, derr := pgtest.DSNWithSearchPath(pgtest.BaseDSN(t), at)
		noErr(t, derr)
		c, err = pq.NewConnector(dsn)
	}
	noErr(t, err)
	over := sql.OpenDB(lineConnector{c, l})
	t.Cleanup(func() { over.Close() })
	return over
}

func (l *line) held(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		if l.breaks.Load() && r.Method == http.MethodPost && r.URL.Path == Path {
			l.hangUp.Store(&cancel)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

type lost struct{ committed, stays, syncs, resent, unmarked, gone bool }

func (c lost) run(t *testing.T, conn *sql.DB) {
	l := &line{committed: c.committed, stays: c.stays}
	var made, told atomic.Int32
	s := startServer(t, overLine(t, conn, l), variant{more: func(app *framework.App, browser bool) {
		if browser {
			return
		}
		app.HookRegistry("tasks").RegisterHook(hook.AfterUpdate, func(ctx context.Context, _ any) error {
			made.Add(1)
			queue, _ := db.CommitQueueFromContext(ctx)
			queue.Add(func() { told.Add(1) })
			return nil
		})
		if c.gone {
			app.WrapServer(l.held)
		}
	}})
	b := signedUp(t, s, ana)
	id := b.addSync("tasks", "title", "Milk")
	b.mod("tasks", id, "title", "Oat milk")
	c.sync(t, b, l)
	for range 2 {
		_ = b.syncErr()
	}
	b.sync()
	want := sm(id, "Oat milk")
	if c.committed {
		want[id] = "Tea"
	}
	b.wantBoth(s, "tasks", "title", want)
	chk(t, !c.committed || made.Load() == 1, "made=%d", made.Load())
	for end := time.Now().Add(10 * time.Second); c.gone && told.Load() == 0 && time.Now().Before(end); time.Sleep(settleDelay / 10) {
	}
	n := told.Load()
	chk(t, n <= 1 && (n >= 1 || (!c.syncs && !c.gone && c.committed)), "told=%d", n)
}

func (c lost) sync(t *testing.T, b *browser, l *line) {
	t.Helper()
	overwrite := func() {
		if c.committed {
			b.server.exec(t, `UPDATE tasks SET title = 'Tea'`)
		}
	}
	if c.resent {
		b.loseAnswer()
		overwrite()
		b.online()
	}
	l.breaks.Store(!c.unmarked)
	l.unmarked.Store(c.unmarked)
	chk(t, (b.syncErr() == nil) == c.syncs, "sync err mismatch")
	chk(t, !l.breaks.Load() && !l.unmarked.Load(), "nothing failed")
	l.down.Store(false)
	if !c.resent {
		overwrite()
	}
}

func TestAChangeWhoseCommitFailedIsMadeOnce(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]lost{
		"it was made":                                        {committed: true, syncs: true},
		"it was not":                                         {},
		"it was made, and nobody can tell":                   {committed: true, stays: true},
		"it was not, and nobody can tell":                    {stays: true},
		"it was made the first time":                         {committed: true, resent: true, syncs: true},
		"it was made, and has a receipt that cannot be read": {committed: true, resent: true, unmarked: true},
		"it was not, and has no receipt":                     {unmarked: true},
		"it was made, and the browser hung up":               {committed: true, gone: true},
	} {
		pRun(t, name, func(t *testing.T) {
			t.Run("sqlite", func(t *testing.T) { c.run(t, sqliteDB(t)) })
			t.Run("postgres", func(t *testing.T) { c.run(t, pgtest.DB(t)) })
		})
	}
}

func (h *half) waitsFor(t *testing.T, name string, end func(*sql.Tx) error, want bool) {
	t.Helper()
	mark := receipt{user: "ana", copy: name, n: 1, change: "a change"}
	tx := try(h.db.BeginTx(t.Context(), nil))(t)
	first, err := mark.leave(t.Context(), tx)
	req(t, err == nil && first, "mark: %v %v", first, err)
	answer := make(chan string, 1)
	go func() { made, err := (&server{app: h.app}).applied(t.Context(), mark); answer <- fmt.Sprint(made, err) }()
	select {
	case got := <-answer:
		t.Errorf("%s: answered early %s", name, got)
	case <-time.After(100 * time.Millisecond):
	}
	noErr(t, end(tx))
	chk(t, <-answer == fmt.Sprint(want, nil), "%s mismatch", name)
}

func TestACommitThatTakesItsTimeIsWaitedFor(t *testing.T) {
	pOnBoth(t, func(t *testing.T, s *half) {
		s.waitsFor(t, "committed", (*sql.Tx).Commit, true)
		s.waitsFor(t, "rolled back", (*sql.Tx).Rollback, false)
	})
}

func TestAskingForACommitHasALimit(t *testing.T) {
	_, b := pAna(t)
	limited := false
	ctx := guard.With(t.Context(), func(ctx context.Context, _ bool) (func(), error) {
		_, limited = ctx.Deadline()
		return nil, errOnlyAsking
	})
	_, err := (&server{app: b.copy.app}).applied(ctx, receipt{})
	chk(t, err == nil && limited, "limited=%v err=%v", limited, err)
}
