package localfirst

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

func (h *half) addTask(t *testing.T, b *browser, id, notes string) {
	t.Helper()
	if _, err := h.db.Exec(`INSERT INTO tasks (id, user_id, title, notes, status) VALUES ($1, $2, 't', $3, 'todo')`, id, b.id(), notes); err != nil {
		t.Fatal(err)
	}
}

// answers follows a comparison to its end, and returns how long each answer is
// and the ids they hold.
func (b *browser) answers(have map[string]held) (sizes []int, ids map[string]bool) {
	b.t.Helper()
	ids = map[string]bool{}
	for req := (syncRequest{User: b.id(), Have: have}); ; {
		status, out, body := b.raw(req)
		if status != http.StatusOK || out.Problem != "" {
			b.t.Fatalf("%d %.300s", status, body)
		}
		sizes = append(sizes, len(body))
		for _, k := range out.Buckets["tasks"] {
			for _, r := range k.Rows {
				ids[r.ID] = true
			}
		}
		if req.From = out.Next; req.From == nil {
			return sizes, ids
		}
	}
}

func TestLongRowsComeInParts(t *testing.T) {
	t.Parallel()
	onBoth(t, func(t *testing.T, s *half) {
		b := signedUp(t, s, "ana@example.com")
		const n, size = 60, 200 << 10
		want := map[string]string{}
		for i := range n {
			s.addTask(t, b, testID(i), pad(i, size))
			want[testID(i)] = pad(i, size)
		}
		sizes, ids := b.answers(map[string]held{"tasks": empty()})
		if len(ids) != n {
			t.Errorf("the answers hold %d tasks, want %d", len(ids), n)
		}
		for _, got := range sizes {
			if got > answerBytes+2*bucketBytes+pageBytes {
				t.Errorf("one of %d answers has %d bytes", len(sizes), got)
			}
		}
		b.sync()
		wantRows(t, b.copy, "tasks", "notes", want)

		if _, err := s.db.Exec(`UPDATE tasks SET title = 'new' WHERE id = $1`, testID(1)); err != nil {
			t.Fatal(err)
		}
		if sizes, _ := b.answers(b.held()); len(sizes) != 1 || sizes[0] > answerBytes/2 {
			t.Errorf("one new title brings answers of %d bytes", sizes)
		}
	})
}

// thirty has the server hold rows of b's that take more than one answer.
func (h *half) thirty(t *testing.T, b *browser) {
	t.Helper()
	for i := range 30 {
		h.addTask(t, b, testID(i), pad(i, 200<<10))
	}
	h.exec(t, `UPDATE tasks SET slug = 's' || substr(notes, 5, 2)`)
	b.sync()
}

func (h *half) exec(t *testing.T, stmt string) {
	t.Helper()
	if _, err := h.db.Exec(stmt); err != nil {
		t.Fatal(err)
	}
}

// Every row has the value that the next one had, which may come in a later answer.
func TestValueThatALaterAnswerFrees(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	s.thirty(t, b)
	s.exec(t, `UPDATE tasks SET slug = 'n' || slug`)
	s.exec(t, `UPDATE tasks SET slug = 's' || substr('0' || ((substr(slug, 3) + 1) % 30), -2)`)
	b.sync()
	wantRows(t, b.copy, "tasks", "slug", s.rows(t, "tasks", "slug"))
}

// The server's own answer to a change can be a write to a row that this sync
// has compared already.
func TestRowThatAChangeWritesAfterItWasCompared(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{more: func(app *framework.App, browser bool) {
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
	b := signedUp(t, s, "ana@example.com", "staff")
	list := b.create("lists", map[string]any{"name": "L"})
	s.thirty(t, b)
	s.exec(t, `UPDATE tasks SET title = 'new'`)
	b.offline()
	b.create("tasks", map[string]any{"title": pad(1, 600<<10)}) // fills the first request
	b.create("tags", map[string]any{"name": pad(2, 600<<10)})
	b.online()
	b.sync()
	wantRows(t, b.copy, "lists", "name", map[string]string{list: "has a tag"})
}

func (b *browser) held() (have map[string]held) {
	b.t.Helper()
	out, err := b.copy.b.device.collect(b.t.Context(), newPass())
	if err != nil {
		b.t.Fatal(err)
	}
	return out.req.Have
}

func TestMoreThanABrowserHoldsIsRefused(t *testing.T) {
	t.Parallel()
	for name, v := range map[string]variant{"rows": {maxRows: 3}, "bytes": {maxSize: 3 << 20}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, b := anaOn(t, v)
			for i := range 4 {
				s.addTask(t, b, testID(i), pad(i, 800<<10))
			}
			if _, out, body := b.raw(syncRequest{User: b.id(), Have: map[string]held{"tasks": empty()}}); out.Buckets["tasks"] != nil || !strings.Contains(out.Problem, "tasks") || !strings.Contains(out.Problem, "3") {
				t.Fatalf("%.300s, want no tasks and a problem naming them", body)
			}
			if err := b.copy.b.Sync(t.Context()); err == nil || errors.Is(err, errOffline) {
				t.Fatalf("the browser's sync = %v, want the refusal", err)
			}
			late := openBrowserWith(t, s, sqliteDB(t), v)
			late.signIn("ana@example.com")
			late.wantNoCopy()
		})
	}
}

func (b *browser) wantNoCopy() {
	b.t.Helper()
	if err := b.copy.b.Sync(b.t.Context()); err == nil {
		b.t.Error("a first copy without the tasks passed for a whole one")
	}
	if a := b.do(ask{path: "/"}); !a.fromNetwork {
		b.t.Errorf("a page came from a copy without the tasks: %d", a.status)
	}
}

// No answer can hold the row, and one row must not keep the others away.
func TestRowTooDeepToSendIsLeftOut(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, tasksWith(schema.Field{Name: "extra", Type: schema.JSON}))
	s.addTask(t, b, testID(1), "deep")
	s.addTask(t, b, testID(2), "flat")
	if _, err := s.db.Exec(`UPDATE tasks SET extra = $1 WHERE id = $2`, strings.Repeat("[", 9996)+strings.Repeat("]", 9996), testID(1)); err != nil {
		t.Fatal(err)
	}
	if err := b.copy.b.Sync(t.Context()); err == nil || !strings.Contains(err.Error(), "tasks") {
		t.Errorf("sync = %v, want it to name the tasks", err)
	}
	wantRows(t, b.copy, "tasks", "notes", map[string]string{testID(2): "flat"})
}

// The rows of an entity that is larger than an answer are read twice.
func TestSecondReadOfLongRows(t *testing.T) {
	t.Parallel()
	deep := json.RawMessage(strings.Repeat("[", 9996) + strings.Repeat("]", 9996))
	for name, c := range map[string]struct {
		second func(row map[string]any) error
		left   int
	}{
		"a row is too deep now": {func(r map[string]any) error { r["extra"] = deep; return nil }, 5},
		"a hook fails now":      {func(map[string]any) error { return errors.New("the holidays did not load") }, 0},
	} {
		t.Run(name, func(t *testing.T) { t.Parallel(); testSecondRead(t, c.second, c.left) })
	}
}

func testSecondRead(t *testing.T, second func(row map[string]any) error, left int) {
	reads := 0
	v := tasksWith(schema.Field{Name: "extra", Type: schema.JSON})
	v.more = func(app *framework.App, browser bool) {
		if browser {
			return
		}
		framework.OnAfterList(app, "tasks", func(_ context.Context, p *hook.ListPayload) error {
			i := slices.IndexFunc(p.Results, func(r map[string]any) bool { return r["id"] == testID(1) })
			if i < 0 {
				return nil
			}
			if reads++; reads == 2 {
				return second(p.Results[i])
			}
			return nil
		})
	}
	s, b := anaOn(t, v)
	const n = 6
	for i := range n {
		s.addTask(t, b, testID(i), pad(i, answerBytes/n+1))
	}
	status, out, body := b.raw(syncRequest{User: b.id(), Have: map[string]held{"tasks": empty()}})
	if ids := idsIn(out.Buckets["tasks"]); status != http.StatusOK || reads != 2 || len(ids) != left || slices.Contains(ids, testID(1)) {
		t.Errorf("after %d reads: %d with %d tasks, %.80s", reads, status, len(ids), body)
	}
	if (out.Problem != "") != (left == 0) {
		t.Errorf("the answer with %d tasks has the problem %q", left, out.Problem)
	}
}

func idsIn(buckets []bucket) (ids []string) {
	for _, part := range buckets {
		for _, r := range part.Rows {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

func onTags(f func() error) variant {
	return variant{more: func(app *framework.App, browser bool) {
		if !browser {
			framework.OnBeforeList(app, "tags", func(context.Context, *hook.ListPayload) error { return f() })
		}
	}}
}

// What one entity's hook does is no reason to keep the others back.
func TestReadHookThatFailsHoldsUpNoOtherEntity(t *testing.T) {
	t.Parallel()
	var fails error
	s := startServer(t, sqliteDB(t), onTags(func() error { return fails }))
	b := signedUp(t, s, "ana@example.com", "staff")
	tag := b.create("tags", map[string]any{"name": "red"})
	b.sync()
	fails = errors.New("the list of holidays did not load")
	b.offline()
	id := b.create("lists", map[string]any{"name": "Home"})
	b.patch("tags", tag, map[string]any{"name": "blue"})
	b.online()
	if err := b.copy.b.Sync(t.Context()); err == nil || !strings.Contains(err.Error(), "tags") || strings.Contains(err.Error(), "holidays") {
		t.Errorf("sync = %v, want it to name the tags, and not what the hook said", err)
	}
	b.wantUnsent(0, 0)
	wantRows(t, s, "lists", "name", map[string]string{id: "Home"})
	wantRows(t, b.copy, "tags", "name", map[string]string{tag: "blue"})
}

// A 403 from a hook is its word that they may read none, and no failure.
func TestReadHookMayRefuseAPersonAnEntity(t *testing.T) {
	t.Parallel()
	var refuses error
	s := startServer(t, sqliteDB(t), onTags(func() error { return refuses }))
	b := signedUp(t, s, "ana@example.com", "staff")
	tag := b.create("tags", map[string]any{"name": "red"})
	b.sync()
	wantRows(t, b.copy, "tags", "name", map[string]string{tag: "red"})
	for _, refuses = range []error{handler.Fail(http.StatusForbidden, i18n.StatusPhrase(http.StatusForbidden)), fmt.Errorf("not on a Sunday: %w", crud.ErrForbidden)} {
		b.sync()
		wantRows(t, b.copy, "tags", "name", map[string]string{})
		refuses = nil
		b.sync()
		wantRows(t, b.copy, "tags", "name", map[string]string{tag: "red"})
	}
}

// The server got a new build between two requests of a sync.
func TestComparisonGoesOnAfterAnEntityIsGone(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	for i := range 8 {
		s.addTask(t, b, testID(i), "")
	}
	_, out, _ := b.raw(syncRequest{User: b.id(), From: &cursor{Entity: "gone", Bits: 1, N: 1}, Have: map[string]held{"lists": empty(), "tasks": empty()}})
	if n := len(idsIn(out.Buckets["tasks"])); n != 8 {
		t.Errorf("%d tasks, want all 8", n)
	}
}

// A read hook may show rows in an order of its own.
func TestReorderedPagesAreReadOnce(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{more: func(app *framework.App, browser bool) {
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
	if ids := slices.Sorted(slices.Values(idsIn(out.Buckets["tasks"]))); !slices.Equal(ids, want) || out.Problem != "" {
		t.Errorf("%d rows of %d, problem %q", len(ids), len(want), out.Problem)
	}
}

func TestLongRowsAreReadAFewAtATime(t *testing.T) {
	t.Parallel()
	const size = 200 << 10
	var pages []int
	s := startServer(t, sqliteDB(t), variant{more: func(app *framework.App, browser bool) {
		if !browser {
			framework.OnAfterList(app, "tasks", func(_ context.Context, p *hook.ListPayload) error {
				pages = append(pages, len(p.Results))
				return nil
			})
		}
	}})
	b := signedUp(t, s, "ana@example.com")
	for i := range firstPage + 20 {
		s.addTask(t, b, testID(i), pad(i, size))
	}
	pages = nil
	b.raw(syncRequest{User: b.id(), Have: map[string]held{"tasks": empty()}})
	if len(pages) < 2 || slices.Max(pages[1:]) > 1+pageBytes/size {
		t.Errorf("tasks of 200 KB were read %d at a time", pages)
	}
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
		if held > answerBytes {
			t.Fatalf("%d bytes of JSON in memory after %d rows", held, i+1)
		}
	}
}
