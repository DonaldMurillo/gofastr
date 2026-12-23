package localfirst

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

// raw posts a sync as b's browser would, with a body a changed client could
// send. It numbers ops that have no number.
func (b *browser) raw(req syncRequest) (int, syncResponse, string) {
	b.t.Helper()
	if req.Copy == "" && len(req.Ops) > 0 && req.Ops[0].N == 0 {
		req.Copy = "made by hand"
		for i := range req.Ops {
			b.sent++
			req.Ops[i].N = b.sent
		}
	}
	body, err := json.Marshal(req)
	if err != nil {
		b.t.Fatal(err)
	}
	status, raw := b.post(Path, body)
	var out syncResponse
	_ = json.Unmarshal(raw, &out)
	return status, out, string(raw)
}

// post sends JSON to the server itself, past the copy.
func (b *browser) post(path string, body []byte) (int, []byte) {
	b.t.Helper()
	r, _ := http.NewRequest(http.MethodPost, b.server.base+path, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-CSRF-Token", b.serverToken())
	res, err := b.client().Do(r)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, raw
}

// set is an op's fields from their names and JSON values.
func set(kv ...string) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i]] = json.RawMessage(kv[i+1])
	}
	return out
}

func (b *browser) send(ops ...op) []refusal {
	b.t.Helper()
	status, out, body := b.raw(syncRequest{User: b.id(), Ops: ops, Have: map[string]held{}})
	if status != http.StatusOK {
		b.t.Fatalf("sync: %d %s", status, body)
	}
	return out.Refused
}

func (b *browser) id() string { return b.copy.b.device.now().User.ID }

func empty() held { return held{Digests: []string{""}} }

func TestSecurity_SyncNeverShowsAnotherPersonsRows(t *testing.T) {
	t.Parallel()
	onBoth(t, func(t *testing.T, s *half) {
		ana, ben := signedUp(t, s, "ana@example.com"), signedUp(t, s, "ben@example.com")
		secret := ana.create("tasks", map[string]any{"title": "Ana's secret"})
		ana.sync()

		status, _, body := ben.raw(syncRequest{User: ben.id(), Have: map[string]held{"tasks": empty(), "lists": empty()}})
		if status != http.StatusOK || strings.Contains(body, secret) || strings.Contains(body, "secret") {
			t.Fatalf("ben was sent ana's row, or its id: %d %s", status, body)
		}
		set := map[string]json.RawMessage{"title": json.RawMessage(`"mine now"`), "userId": json.RawMessage(`"` + ben.id() + `"`)}
		for name, o := range map[string]op{
			"change": {Entity: "tasks", ID: secret, Set: set},
			"create": {Entity: "tasks", ID: secret, New: true, Set: set},
			"delete": {Entity: "tasks", ID: secret, Delete: true},
		} {
			status, _, body := ben.raw(syncRequest{User: ben.id(), Ops: []op{o}, Have: map[string]held{"tasks": empty()}})
			if status != http.StatusOK || strings.Contains(body, "secret") {
				t.Errorf("%s: %d %s", name, status, body)
			}
		}
		wantRows(t, s, "tasks", "title", map[string]string{secret: "Ana's secret"})
		wantRows(t, s, "tasks", "user_id", map[string]string{secret: ana.id()})
	})
}

func TestSecurity_SyncRunsTheRoutesGates(t *testing.T) {
	t.Parallel()
	onBoth(t, func(t *testing.T, s *half) {
		tag := testID(1)
		if _, err := s.db.Exec(`INSERT INTO tags (id, name) VALUES ($1, 'red')`, tag); err != nil {
			t.Fatal(err)
		}
		none, reader := signedUp(t, s, "none@example.com"), signedUp(t, s, "reader@example.com", "reader")
		staff := signedUp(t, s, "staff@example.com", "staff")
		wantRows(t, none.copy, "tags", "name", map[string]string{})
		wantRows(t, reader.copy, "tags", "name", map[string]string{tag: "red"})

		blue := map[string]json.RawMessage{"name": json.RawMessage(`"blue"`)}
		for _, b := range []*browser{none, reader} {
			for _, o := range []op{{ID: tag, Set: blue}, {ID: testID(2), New: true, Set: blue}, {ID: tag, Delete: true}} {
				o.Entity = "tags"
				_, out, body := b.raw(syncRequest{User: b.id(), Ops: []op{o}, Have: map[string]held{}})
				if len(out.Refused) != 1 || out.Refused[0].Status != http.StatusForbidden {
					t.Errorf("%+v was not refused: %s", o, body)
				}
			}
		}
		wantRows(t, s, "tags", "name", map[string]string{tag: "red"})

		staff.patch("tags", tag, map[string]any{"name": "blue"})
		staff.sync()
		wantRows(t, s, "tags", "name", map[string]string{tag: "blue"})

		// A role taken away takes the rows with it.
		s.setRoles(t, "reader@example.com")
		reader.sync()
		wantRows(t, reader.copy, "tags", "name", map[string]string{})
	})
}

func TestSecurity_ChangesAreNeverAppliedAsSomebodyElse(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	ana, ben := signedUp(t, s, "ana@example.com"), signedUp(t, s, "ben@example.com")
	o := op{Entity: "tasks", ID: testID(1), New: true, Set: map[string]json.RawMessage{"title": json.RawMessage(`"Ana's"`)}}
	status, out, _ := ben.raw(syncRequest{User: ana.id(), Ops: []op{o}, Have: map[string]held{"tasks": empty()}})
	if status != http.StatusConflict || len(out.Buckets) != 0 {
		t.Fatalf("status = %d with %d buckets, want 409 with none", status, len(out.Buckets))
	}
	wantRows(t, s, "tasks", "title", map[string]string{})
}

func TestSecurity_SyncNeedsASessionAndAToken(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := openBrowser(t, s)
	if status, _, _ := b.raw(syncRequest{}); status != http.StatusUnauthorized {
		t.Errorf("a sync with no session answered %d, want 401", status)
	}
	register(t, s, "ana@example.com")
	b.signIn("ana@example.com")
	res, err := b.client().Post(s.base+Path, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("a sync with no CSRF token answered %d, want 403", res.StatusCode)
	}
}

func TestMalformedSyncIsRefused(t *testing.T) {
	t.Parallel()
	onBoth(t, func(t *testing.T, s *half) {
		b := signedUp(t, s, "ana@example.com")
		for name, req := range map[string]syncRequest{
			"too many ops":       {Ops: make([]op, maxOps+1)},
			"too many moves":     {Ops: []op{{Moves: make([]move, maxOps)}}},
			"no copy named":      {Ops: []op{{N: 1}}},
			"copy too long":      {Copy: pad(1, maxCopyID+1), Ops: []op{{N: 1}}},
			"NUL in the copy":    {Copy: "a\x00", Ops: []op{{N: 1}}},
			"a number twice":     {Copy: "a", Ops: []op{{N: 1}, {N: 1}}},
			"numbers going down": {Copy: "a", Ops: []op{{N: 2}, {N: 1}}},
			"a number under 1":   {Copy: "a", Ops: []op{{N: -1}}},
			"no digests":         {Have: map[string]held{"tasks": {}}},
			"negative bits":      {Have: map[string]held{"tasks": {Bits: -1}}},
			"too many bits":      {Have: map[string]held{"tasks": {Bits: 40, Digests: []string{""}}}},
			"too few digests":    {Have: map[string]held{"tasks": {Bits: 2, Digests: []string{""}}}},
			"digests past bits":  {Have: map[string]held{"tasks": {Digests: []string{"", ""}}}},
		} {
			req.User = b.id()
			if status, _, body := b.raw(req); status != http.StatusBadRequest {
				t.Errorf("%s: %d %s, want 400", name, status, body)
			}
		}
		for name, o := range map[string]op{
			"unknown entity": {Entity: "auth_users", ID: testID(1), Delete: true},
			"id not a uuid":  {Entity: "tasks", ID: "x", New: true, Set: map[string]json.RawMessage{"title": json.RawMessage(`"t"`)}},
			"NUL in the id":  {Entity: "tasks", ID: testID(1) + "\x00", Delete: true},
			"field not JSON": {Entity: "tasks", ID: testID(1), New: true, Set: map[string]json.RawMessage{"title": json.RawMessage(`{"a":1}`)}},
		} {
			status, out, body := b.raw(syncRequest{User: b.id(), Ops: []op{o}, Have: map[string]held{}})
			if status != http.StatusOK || len(out.Refused) != 1 || out.Refused[0].Status < 400 || out.Refused[0].Status > 499 {
				t.Errorf("%s: %d %s, want one refusal", name, status, body)
			}
		}
		wantRows(t, s, "tasks", "title", map[string]string{})
	})
}

// Whether an older build applied the change is not known, so it is not refused
// but sent again under its number.
func TestUnknownEntityWhileTheDatabaseFails(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	if _, err := s.db.Exec(`DROP TABLE localfirst_applied`); err != nil {
		t.Fatal(err)
	}
	status, _, body := b.raw(syncRequest{User: b.id(), Copy: "a", Ops: []op{{N: 1, Entity: "songs", ID: testID(1), Delete: true}}, Have: map[string]held{}})
	if status != http.StatusInternalServerError {
		t.Errorf("%d %s, want no answer about the change", status, body)
	}
}

func TestSyncTakesOnlyJSON(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	for name, c := range map[string]struct {
		media, body string
		want        int
	}{
		"a form":        {"application/x-www-form-urlencoded", "user=" + b.id(), http.StatusUnsupportedMediaType},
		"no media type": {"", `{}`, http.StatusUnsupportedMediaType},
		"not JSON":      {"application/json", `{`, http.StatusBadRequest},
		"two users":     {"application/json", `{"user":"` + b.id() + `","User":"x","have":{}}`, http.StatusBadRequest},
		"two ids":       {"application/json", `{"user":"` + b.id() + `","ops":[{"entity":"tasks","id":"1","ID":"2"}],"have":{}}`, http.StatusBadRequest},
		"over 1 MiB":    {"application/json", `{"user":"` + pad(1, 1<<20) + `"}`, http.StatusRequestEntityTooLarge},
	} {
		r, _ := http.NewRequest(http.MethodPost, s.base+Path, strings.NewReader(c.body))
		r.Header.Set("Content-Type", c.media)
		r.Header.Set("X-CSRF-Token", b.serverToken())
		res, err := b.client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != c.want {
			t.Errorf("%s: %d, want %d", name, res.StatusCode, c.want)
		}
	}
}

// A scoped token may do what its scopes name, and a sync reads and writes
// every entity at once.
func TestSecurity_ScopedTokenCannotSync(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{more: func(app *framework.App, browser bool) {
		app.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("token") != "" {
					r = r.WithContext(access.WithHeldScopes(r.Context(), []string{"tasks:read"}))
				}
				next.ServeHTTP(w, r)
			})
		})
	}})
	b := signedUp(t, s, "ana@example.com")
	b.create("tasks", map[string]any{"title": "Milk"})
	b.sync()
	for _, method := range []string{"GET", "POST"} {
		r, _ := http.NewRequest(method, s.base+Path+"?token=1", strings.NewReader(`{"user":"`+b.id()+`"}`))
		r.Header.Set("X-CSRF-Token", b.serverToken())
		res, err := b.client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden || strings.Contains(string(body), "ana@") {
			t.Errorf("%s with a scoped token: %d %s", method, res.StatusCode, body)
		}
	}
}

func hideSome(app *framework.App, _ bool) {
	hide := hook.WhereClause{SQL: "title <> $1", Args: []any{"embargoed"}}
	framework.OnBeforeList(app, "tasks", func(_ context.Context, p *hook.ListPayload) error { p.Where = append(p.Where, hide); return nil })
	framework.OnBeforeGet(app, "tasks", func(_ context.Context, p *hook.GetPayload) error { p.Where = append(p.Where, hide); return nil })
	framework.OnAfterList(app, "tasks", func(_ context.Context, p *hook.ListPayload) error {
		for _, r := range p.Results {
			r["notes"] = "redacted"
		}
		return nil
	})
}

// Whatever hides a record or a value from GET hides it from a sync.
func TestSecurity_SyncShowsNoMoreThanTheRoutes(t *testing.T) {
	t.Parallel()
	v := variant{
		fields: []schema.Field{{Name: "card", Type: schema.String, Mask: func(context.Context, any) any { return "****" }}},
		more:   hideSome,
	}
	onBothWith(t, v, func(t *testing.T, s *half) {
		register(t, s, "ana@example.com")
		b := signedIn(t, s, "ana@example.com", v)
		for i, title := range []string{"open", "embargoed"} {
			if _, err := s.db.Exec(`INSERT INTO tasks (id, user_id, title, notes, card, status) VALUES ($1, $2, $3, 'a staff note', 'number four', 'todo')`, testID(i), b.id(), title); err != nil {
				t.Fatal(err)
			}
		}
		_, _, body := b.raw(syncRequest{User: b.id(), Have: map[string]held{"tasks": empty()}})
		if !strings.Contains(body, "open") {
			t.Fatalf("the sync holds no task: %s", body)
		}
		for _, secret := range []string{"embargoed", "staff note", "number four"} {
			if strings.Contains(body, secret) {
				t.Errorf("a sync shows %q", secret)
			}
		}
		if no := b.send(op{Entity: "tasks", ID: testID(1), Set: set("rank", "7")}); len(no) != 1 || no[0].Status != http.StatusNotFound {
			t.Errorf("a change of a hidden row: %v, want it gone", no)
		}
		b.send(op{Entity: "tasks", ID: testID(1), Delete: true})
		wantRows(t, s, "tasks", "rank", map[string]string{testID(0): "<nil>", testID(1): "<nil>"})
	})
}

func TestSecurity_SyncRefusesAnotherSite(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	r, _ := http.NewRequest(http.MethodPost, s.base+Path, strings.NewReader(`{"user":"`+b.id()+`"}`))
	r.Header.Set("Content-Type", "text/plain") // what a page may post with no question first
	r.Header.Set("X-CSRF-Token", b.serverToken())
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	res, err := b.client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	if res.Body.Close(); res.StatusCode != http.StatusForbidden {
		t.Errorf("a sync from another site, token and all: %d, want 403", res.StatusCode)
	}
}

// The routes let a person write a record that they may not read back.
func TestSecurity_SyncOfWhatOnePersonMayOnlyWrite(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"lists", "tasks", "tips"}, more: func(app *framework.App, _ bool) {
		app.Entity("tips", framework.EntityConfig{Fields: []schema.Field{{Name: "text", Type: schema.String}},
			Exposure: &framework.ExposureConfig{Access: framework.AccessControl{Read: "tips:read", Create: entity.Anyone, Update: entity.Anyone, Delete: entity.Anyone}}})
	}}
	s, b := anaOn(t, v)
	if no := b.send(op{Entity: "tips", ID: testID(1), New: true, Set: set("text", `"a tip"`)}); len(no) != 0 {
		t.Fatalf("a tip nobody may read: %v", no)
	}
	for _, o := range []op{{ID: testID(1), Set: set("text", `"mine"`)}, {ID: testID(1), Delete: true}} {
		o.Entity = "tips"
		if no := b.send(o); len(no) != 0 {
			t.Errorf("%+v: %v, want it saved", o, no)
		}
		if !o.Delete {
			wantRows(t, s, "tips", "text", map[string]string{testID(1): "mine"})
		}
	}
	wantRows(t, s, "tips", "text", map[string]string{})
}

func TestSyncWritesManyFields(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"labels", "memos"}, more: func(app *framework.App, _ bool) {
		app.Entity("labels", framework.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}})
		app.Entity("memos", framework.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "user_id"}, Fields: []schema.Field{
			{Name: "user_id", Type: schema.String}, {Name: "title", Type: schema.String},
			{Name: "label", Type: schema.Relation, To: "labels", Many: true}}})
	}}
	s, b := anaOn(t, v)
	if _, err := s.db.Exec(`INSERT INTO labels (id, name) VALUES ($1, 'red')`, testID(9)); err != nil {
		t.Fatal(err)
	}
	b.sync()
	id := b.create("memos", map[string]any{"title": "b"})
	b.sync()
	b.patch("memos", id, map[string]any{"label": testID(9)})
	b.sync()
	b.wantUnsent(0, 0)
	b.offline()
	early := b.create("memos", map[string]any{"title": "written before its label"})
	label := b.create("labels", map[string]any{"name": "blue"})
	b.patch("memos", early, map[string]any{"label": label})
	b.online()
	b.net.onPost = func(sent []byte) {
		var req syncRequest
		if err := json.Unmarshal(sent, &req); err != nil || len(req.Ops) > 0 && req.Ops[0].ID == early {
			t.Errorf("the memo went before its label: %s %v", sent, err)
		}
	}
	b.sync()
	b.wantUnsent(0, 0)
	want := map[string]string{id: testID(9), early: label}
	wantRows(t, s, "memos", "label", want)
	wantRows(t, b.copy, "memos", "label", want)
}

// Entities may name an entity before the one its rows point at.
func TestRowsArriveInAnyOrder(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{names: []string{"tasks", "lists"}})
	if _, err := s.db.Exec(`INSERT INTO lists (id, user_id, name) VALUES ($1, $2, 'Home')`, testID(1), b.id()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO tasks (id, user_id, title, status, list_id) VALUES ($1, $2, 'Milk', 'todo', $3)`, testID(2), b.id(), testID(1)); err != nil {
		t.Fatal(err)
	}
	b.sync()
	wantRows(t, b.copy, "tasks", "list_id", map[string]string{testID(2): testID(1)})
}

// A record made here with a key somebody else took is no edit of theirs.
func TestNewRowWithATakenKeyIsRefused(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"lists", "tasks", "codes"}, more: func(app *framework.App, _ bool) {
		app.Entity("codes", framework.EntityConfig{Exposure: &framework.ExposureConfig{Public: true},
			Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "label", Type: schema.String}}})
	}}
	s, b := anaOn(t, v)
	b.offline()
	b.create("codes", map[string]any{"id": "US", "label": "ana's"})
	if _, err := s.db.Exec(`INSERT INTO codes (id, label) VALUES ('US', 'by ben')`); err != nil {
		t.Fatal(err)
	}
	b.online()
	b.sync()
	b.wantUnsent(0, 1)
	wantRows(t, s, "codes", "label", map[string]string{"US": "by ben"})
}

// Each of these takes the value the next one still holds, so all but the last
// have to wait, and one never fits.
func TestChangesThatWaitForAValue(t *testing.T) {
	t.Parallel()
	onBoth(t, func(t *testing.T, s *half) {
		b := signedUp(t, s, "ana@example.com")
		var ops []op
		want := map[string]string{}
		for i := range 5 {
			if _, err := s.db.Exec(`INSERT INTO tasks (id, user_id, title, slug, status) VALUES ($1, $2, 't', $3, 'todo')`, testID(i), b.id(), pad(i, 6)); err != nil {
				t.Fatal(err)
			}
			ops = append(ops, op{Entity: "tasks", ID: testID(i), Set: set("slug", `"`+pad(i+1, 6)+`"`)})
			want[testID(i)] = pad(i+1, 6)
		}
		if _, err := s.db.Exec(`INSERT INTO tasks (id, user_id, title, slug, status) VALUES ($1, 'ben', 't', 'ben', 'todo')`, testID(9)); err != nil {
			t.Fatal(err)
		}
		want[testID(9)] = "ben"
		ops = append(ops, op{Entity: "tasks", ID: testID(8), New: true, Set: set("title", `"t"`, "slug", `"ben"`)})
		if no := b.send(ops...); len(no) != 1 || no[0].ID != testID(8) || no[0].Status != http.StatusConflict {
			t.Errorf("refused = %v, want only the one whose value ben has", no)
		}
		wantRows(t, s, "tasks", "slug", want)
	})
}

// Changes in an unlucky order would take a transaction for each pair of them.
func TestWaitingForValuesIsBounded(t *testing.T) {
	t.Parallel()
	var tried atomic.Int64
	s, b := anaOn(t, variant{more: func(app *framework.App, browser bool) {
		app.HookRegistry("tasks").RegisterHook(hook.BeforeUpdate, func(context.Context, any) error {
			if !browser {
				tried.Add(1)
			}
			return nil
		})
	}})
	var ops []op
	for i := range maxOps {
		if _, err := s.db.Exec(`INSERT INTO tasks (id, user_id, title, slug, status) VALUES ($1, $2, 't', $3, 'todo')`, testID(i), b.id(), pad(i, 6)); err != nil {
			t.Fatal(err)
		}
		ops = append(ops, op{Entity: "tasks", ID: testID(i), Set: set("slug", `"`+pad(i+1, 6)+`"`)})
	}
	if no := b.send(ops...); len(no) == 0 || tried.Load() > 2*maxOps {
		t.Errorf("%d changes took %d writes, and %d were refused", len(ops), tried.Load(), len(no))
	}
}

// Both people wanted it gone.
func TestRowDeletedTwiceIsGone(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	id := b.create("tasks", map[string]any{"title": "Milk"})
	b.sync()
	b.offline()
	b.remove("tasks", id)
	other := signedIn(t, s, "ana@example.com", variant{})
	other.remove("tasks", id)
	other.sync()
	if no := other.send(op{Entity: "tasks", ID: id, Delete: true}); len(no) != 0 {
		t.Errorf("deleting it again is refused: %v", no)
	}
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "tasks", "title", map[string]string{})
}

// A move that fails takes the fields sent with it along.
func TestChangeIsAppliedWholeOrNotAtAll(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	id := b.create("tasks", map[string]any{"title": "one"})
	b.sync()
	no := b.send(op{Entity: "tasks", ID: id, Set: set("title", `"two"`, "status", `"done"`), Moves: []move{{Key: "begin", From: "todo"}}})
	if len(no) != 1 {
		t.Fatalf("refused = %v, want one", no)
	}
	wantRows(t, s, "tasks", "title", map[string]string{id: "one"})
	wantRows(t, s, "tasks", "status", map[string]string{id: "todo"})
	var receipts int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM localfirst_applied WHERE copy_id = 'made by hand'`).Scan(&receipts); err != nil || receipts != 0 {
		t.Errorf("%d receipts for a change that was not applied, %v", receipts, err)
	}
}

func TestSyncIsAudited(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{more: func(app *framework.App, browser bool) {
		if !browser {
			app.WithAuditLog(framework.AuditConfig{})
		}
	}})
	b.send(op{Entity: "tasks", ID: testID(1), New: true, Set: set("title", `"Milk"`)})
	diffs := s.rows(t, "audit_log", "diff")
	for _, diff := range diffs {
		contains(t, diff, "client_ip", "Milk")
	}
	if len(diffs) != 1 {
		t.Errorf("%d audit rows, want 1", len(diffs))
	}
}

// A browser that never came back leaves its receipts, and its person may ask
// for what is kept of them, or to have it deleted.
func TestReceiptsDoNotStayForEver(t *testing.T) {
	t.Parallel()
	conn := sqliteDB(t)
	s := startServer(t, conn, variant{})
	b := signedUp(t, s, "ana@example.com")
	left := func(user, copy string, n int, age time.Duration) {
		if _, err := conn.Exec(`INSERT INTO localfirst_applied (user_id, copy_id, n, change, applied_at) VALUES ($1, $2, $3, '', $4)`,
			user, copy, n, time.Now().Add(-age).Unix()); err != nil {
			t.Fatal(err)
		}
	}
	left(b.id(), "lost", 1, receiptLife+time.Hour)
	left(b.id(), "in a drawer", 1, receiptLife-time.Hour)
	left(b.id(), "made by hand", -2, lateLife+time.Minute) // its answer was read
	left(b.id(), "made by hand", -1, lateLife-time.Minute) // the same, but another send may still be on its way
	left("ben", "lost", 1, receiptLife+time.Hour)
	b.send(op{Entity: "tasks", ID: testID(1), New: true, Set: set("title", `"Milk"`)})
	if n := s.count(t, receiptTable); n != 4 {
		t.Errorf("%d receipts after a sync, want the new one, ben's and the two of ana's that a browser may still need", n)
	}
	startServer(t, conn, variant{})
	if n := s.count(t, receiptTable); n != 3 {
		t.Errorf("%d receipts after a restart, want no old one", n)
	}
	if !slices.ContainsFunc(datexport.All(), func(x datexport.DataExporter) bool { return x.Table == receiptTable }) ||
		!slices.ContainsFunc(datexport.AllErasers(), func(x datexport.DataEraser) bool { return x.Table == receiptTable && x.Column == "user_id" }) {
		t.Error("an export or an erasure of a person's data passes the receipts by")
	}
}
