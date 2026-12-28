package localfirst

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func (b *browser) raw(r syncRequest) (int, syncResponse, string) {
	b.t.Helper()
	if r.Copy == "" && len(r.Ops) > 0 && r.Ops[0].N == 0 {
		r.Copy = "made by hand"
		for i := range r.Ops {
			b.sent++
			r.Ops[i].N = b.sent
		}
	}
	body := try(json.Marshal(r))(b.t)
	status, raw := b.post(Path, body)
	var out syncResponse
	_ = json.Unmarshal(raw, &out)
	return status, out, string(raw)
}

func (b *browser) post(path string, body []byte) (int, []byte) {
	b.t.Helper()
	r, _ := http.NewRequest(http.MethodPost, b.server.base+path, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-CSRF-Token", b.serverToken())
	res := try(b.client().Do(r))(b.t)
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, raw
}

func (b *browser) doHTTP(method, path, body string, headers ...string) (int, string) {
	b.t.Helper()
	r, _ := http.NewRequest(method, b.server.base+path, strings.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	res := try(b.client().Do(r))(b.t)
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res.StatusCode, string(raw)
}

func set(pairs ...string) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out[pairs[i]] = json.RawMessage(pairs[i+1])
	}
	return out
}

func (b *browser) send(ops ...op) []refusal {
	b.t.Helper()
	status, out, body := b.raw(syncRequest{User: b.id(), Ops: ops, Have: map[string]held{}})
	req(b.t, status == http.StatusOK, "sync: %d %s", status, body)
	return out.Refused
}

func (b *browser) id() string { return b.copy.b.device.now().User.ID }
func empty() held             { return held{Digests: []string{""}} }

func (b *browser) expectNoRefusalOnPost(t *testing.T) {
	b.net.onPost = func([]byte) {
		_, refused := b.unsent()
		chk(t, refused == 0, "a change was refused on the way")
	}
}

func TestSecurity_SyncNeverShowsAnotherPersonsRows(t *testing.T) {
	pOnBoth(t, func(t *testing.T, s *half) {
		a, b := signedUp(t, s, ana), signedUp(t, s, ben)
		secret := a.addSync("tasks", "title", "Ana's secret")
		status, _, body := b.raw(syncRequest{User: b.id(), Have: map[string]held{"tasks": empty(), "lists": empty()}})
		req(t, status == http.StatusOK && !strings.Contains(body, secret) && !strings.Contains(body, "secret"), "ben was sent ana's row: %d %s", status, body)
		fields := set("title", `"mine now"`, "userId", `"`+b.id()+`"`)
		for name, o := range map[string]op{
			"change": {Entity: "tasks", ID: secret, Set: fields},
			"create": {Entity: "tasks", ID: secret, New: true, Set: fields},
			"delete": {Entity: "tasks", ID: secret, Delete: true},
		} {
			st, _, raw := b.raw(syncRequest{User: b.id(), Ops: []op{o}, Have: map[string]held{"tasks": empty()}})
			chk(t, st == http.StatusOK && !strings.Contains(raw, "secret"), "%s: %d %s", name, st, raw)
		}
		wantRows(t, s, "tasks", "title", sm(secret, "Ana's secret"))
		wantRows(t, s, "tasks", "user_id", sm(secret, a.id()))
	})
}

func TestSecurity_SyncRunsTheRoutesGates(t *testing.T) {
	pOnBoth(t, func(t *testing.T, s *half) {
		tag := testID(1)
		s.exec(t, `INSERT INTO tags (id, name) VALUES ($1, 'red')`, tag)
		none, reader := signedUp(t, s, "none@example.com"), signedUp(t, s, "reader@example.com", "reader")
		staff := signedUp(t, s, "staff@example.com", "staff")
		wantRows(t, none.copy, "tags", "name", sm())
		wantRows(t, reader.copy, "tags", "name", sm(tag, "red"))
		blue := set("name", `"blue"`)
		ops := []op{{Entity: "tags", ID: tag, Set: blue}, {Entity: "tags", ID: testID(2), New: true, Set: blue}, {Entity: "tags", ID: tag, Delete: true}}
		for _, b := range []*browser{none, reader} {
			for _, o := range ops {
				_, out, body := b.raw(syncRequest{User: b.id(), Ops: []op{o}, Have: map[string]held{}})
				chk(t, len(out.Refused) == 1 && out.Refused[0].Status == http.StatusForbidden, "%+v not refused: %s", o, body)
			}
		}
		wantRows(t, s, "tags", "name", sm(tag, "red"))
		staff.modSync("tags", tag, "name", "blue")
		wantRows(t, s, "tags", "name", sm(tag, "blue"))
		s.setRoles(t, "reader@example.com")
		reader.sync()
		wantRows(t, reader.copy, "tags", "name", sm())
	})
}

func TestSecurity_ChangesAreNeverAppliedAsSomebodyElse(t *testing.T) {
	s := pServer(t)
	a, b := signedUp(t, s, ana), signedUp(t, s, ben)
	o := op{Entity: "tasks", ID: testID(1), New: true, Set: set("title", `"Ana's"`)}
	status, out, _ := b.raw(syncRequest{User: a.id(), Ops: []op{o}, Have: map[string]held{"tasks": empty()}})
	req(t, status == http.StatusConflict && len(out.Buckets) == 0, "status=%d buckets=%d, want 409/0", status, len(out.Buckets))
	wantRows(t, s, "tasks", "title", sm())
}

func TestSecurity_SyncNeedsASessionAndAToken(t *testing.T) {
	s := pServer(t)
	b := openBrowser(t, s)
	status, _, _ := b.raw(syncRequest{})
	chk(t, status == http.StatusUnauthorized, "no session: %d, want 401", status)
	register(t, s, ana)
	b.signIn(ana)
	code, _ := b.doHTTP(http.MethodPost, Path, `{}`, "Content-Type", "application/json")
	chk(t, code == http.StatusForbidden, "no CSRF: %d, want 403", code)
}

func TestMalformedSyncIsRefused(t *testing.T) {
	pOnBoth(t, func(t *testing.T, s *half) {
		b := signedUp(t, s, ana)
		for name, r := range map[string]syncRequest{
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
			r.User = b.id()
			st, _, body := b.raw(r)
			chk(t, st == http.StatusBadRequest, "%s: %d %s, want 400", name, st, body)
		}
		for name, o := range map[string]op{
			"unknown entity": {Entity: "auth_users", ID: testID(1), Delete: true},
			"id not a uuid":  {Entity: "tasks", ID: "x", New: true, Set: set("title", `"t"`)},
			"NUL in the id":  {Entity: "tasks", ID: testID(1) + "\x00", Delete: true},
			"field not JSON": {Entity: "tasks", ID: testID(1), New: true, Set: set("title", `{"a":1}`)},
		} {
			st, out, body := b.raw(syncRequest{User: b.id(), Ops: []op{o}, Have: map[string]held{}})
			chk(t, st == http.StatusOK && len(out.Refused) == 1 && out.Refused[0].Status >= 400 && out.Refused[0].Status <= 499, "%s: %d %s", name, st, body)
		}
		wantRows(t, s, "tasks", "title", sm())
	})
}

func TestUnknownEntityWhileTheDatabaseFails(t *testing.T) {
	s := pServer(t)
	b := signedUp(t, s, ana)
	s.exec(t, `DROP TABLE localfirst_applied`)
	status, _, body := b.raw(syncRequest{User: b.id(), Copy: "a", Ops: []op{{N: 1, Entity: "songs", ID: testID(1), Delete: true}}, Have: map[string]held{}})
	chk(t, status == http.StatusInternalServerError, "%d %s, want 500", status, body)
}

func TestSyncTakesOnlyJSON(t *testing.T) {
	s := pServer(t)
	b := signedUp(t, s, ana)
	tok := b.serverToken()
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
		code, _ := b.doHTTP(http.MethodPost, Path, c.body, "Content-Type", c.media, "X-CSRF-Token", tok)
		chk(t, code == c.want, "%s: %d, want %d", name, code, c.want)
	}
}

func TestSecurity_ScopedTokenCannotSync(t *testing.T) {
	s := pServer(t, variant{more: func(app *framework.App, _ bool) {
		app.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("token") != "" {
					r = r.WithContext(access.WithHeldScopes(r.Context(), []string{"tasks:read"}))
				}
				next.ServeHTTP(w, r)
			})
		})
	}})
	b := signedUp(t, s, ana)
	b.addSync("tasks", "title", "Milk")
	tok := b.serverToken()
	for _, method := range []string{"GET", "POST"} {
		code, body := b.doHTTP(method, Path+"?token=1", `{"user":"`+b.id()+`"}`, "X-CSRF-Token", tok)
		chk(t, code == http.StatusForbidden && !strings.Contains(body, "ana@"), "%s scoped: %d %s", method, code, body)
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

func TestSecurity_SyncShowsNoMoreThanTheRoutes(t *testing.T) {
	t.Parallel()
	v := variant{
		fields: []schema.Field{{Name: "card", Type: schema.String, Mask: func(context.Context, any) any { return "****" }}},
		more:   hideSome,
	}
	onBothWith(t, v, func(t *testing.T, s *half) {
		register(t, s, ana)
		b := signedIn(t, s, ana, v)
		for i, title := range []string{"open", "embargoed"} {
			s.exec(t, `INSERT INTO tasks (id, user_id, title, notes, card, status) VALUES ($1, $2, $3, 'a staff note', 'number four', 'todo')`, testID(i), b.id(), title)
		}
		_, _, body := b.raw(syncRequest{User: b.id(), Have: map[string]held{"tasks": empty()}})
		req(t, strings.Contains(body, "open"), "no task: %s", body)
		for _, secret := range []string{"embargoed", "staff note", "number four"} {
			chk(t, !strings.Contains(body, secret), "sync shows %q", secret)
		}
		no := b.send(op{Entity: "tasks", ID: testID(1), Set: set("rank", "7")})
		chk(t, len(no) == 1 && no[0].Status == http.StatusNotFound, "edit hidden: %v", no)
		b.send(op{Entity: "tasks", ID: testID(1), Delete: true})
		wantRows(t, s, "tasks", "rank", sm(testID(0), "<nil>", testID(1), "<nil>"))
	})
}

func TestSecurity_SyncRefusesAnotherSite(t *testing.T) {
	s := pServer(t)
	b := signedUp(t, s, ana)
	code, _ := b.doHTTP(http.MethodPost, Path, `{"user":"`+b.id()+`"}`,
		"Content-Type", "text/plain", "X-CSRF-Token", b.serverToken(), "Sec-Fetch-Site", "cross-site")
	chk(t, code == http.StatusForbidden, "cross-site sync: %d, want 403", code)
}

func TestSecurity_SyncOfWhatOnePersonMayOnlyWrite(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"lists", "tasks", "tips"}, more: func(app *framework.App, _ bool) {
		app.Entity("tips", framework.EntityConfig{
			Fields:   []schema.Field{{Name: "text", Type: schema.String}},
			Exposure: &framework.ExposureConfig{Access: framework.AccessControl{Read: "tips:read", Create: entity.Anyone, Update: entity.Anyone, Delete: entity.Anyone}},
		})
	}}
	s, b := anaOn(t, v)
	req(t, len(b.send(op{Entity: "tips", ID: testID(1), New: true, Set: set("text", `"a tip"`)})) == 0, "create refused")
	chk(t, len(b.send(op{Entity: "tips", ID: testID(1), Set: set("text", `"mine"`)})) == 0, "update refused")
	wantRows(t, s, "tips", "text", sm(testID(1), "mine"))
	chk(t, len(b.send(op{Entity: "tips", ID: testID(1), Delete: true})) == 0, "delete refused")
	wantRows(t, s, "tips", "text", sm())
}

func TestSyncWritesManyFields(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"labels", "memos"}, more: func(app *framework.App, _ bool) {
		app.Entity("labels", framework.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}})
		app.Entity("memos", ownRows(schema.Field{Name: "label", Type: schema.Relation, To: "labels", Many: true}))
	}}
	s, b := anaOn(t, v)
	s.exec(t, `INSERT INTO labels (id, name) VALUES ($1, 'red')`, testID(9))
	b.sync()
	id := b.addSync("memos", "title", "b")
	b.mod("memos", id, "label", testID(9))
	b.syncOK()
	early := b.offAdd("memos", "title", "written before its label")
	label := b.add("labels", "name", "blue")
	b.mod("memos", early, "label", label)
	b.online()
	b.net.onPost = func(sent []byte) {
		var r syncRequest
		err := json.Unmarshal(sent, &r)
		chk(t, err == nil && (len(r.Ops) == 0 || r.Ops[0].ID != early), "memo went before label: %s %v", sent, err)
	}
	b.syncOK()
	want := sm(id, testID(9), early, label)
	b.wantBoth(s, "memos", "label", want)
}

func TestRowsArriveInAnyOrder(t *testing.T) {
	s, b := pAna(t, variant{names: []string{"tasks", "lists"}})
	s.exec(t, `INSERT INTO lists (id, user_id, name) VALUES ($1, $2, 'Home')`, testID(1), b.id())
	s.exec(t, `INSERT INTO tasks (id, user_id, title, status, list_id) VALUES ($1, $2, 'Milk', 'todo', $3)`, testID(2), b.id(), testID(1))
	b.sync()
	wantRows(t, b.copy, "tasks", "list_id", sm(testID(2), testID(1)))
}

func TestNewRowWithATakenKeyIsRefused(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"lists", "tasks", "codes"}, more: func(app *framework.App, _ bool) {
		app.Entity("codes", framework.EntityConfig{
			Exposure: &framework.ExposureConfig{Public: true},
			Fields:   []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "label", Type: schema.String}},
		})
	}}
	s, b := anaOn(t, v)
	b.offAdd("codes", "id", "US", "label", "ana's")
	s.exec(t, `INSERT INTO codes (id, label) VALUES ('US', 'by ben')`)
	b.onSync()
	b.wantUnsent(0, 1)
	wantRows(t, s, "codes", "label", sm("US", "by ben"))
}

func TestChangesThatWaitForAValue(t *testing.T) {
	pOnBoth(t, func(t *testing.T, s *half) {
		b := signedUp(t, s, ana)
		var ops []op
		want := map[string]string{}
		for i := range 5 {
			s.exec(t, `INSERT INTO tasks (id, user_id, title, slug, status) VALUES ($1, $2, 't', $3, 'todo')`, testID(i), b.id(), pad(i, 6))
			ops = append(ops, op{Entity: "tasks", ID: testID(i), Set: set("slug", `"`+pad(i+1, 6)+`"`)})
			want[testID(i)] = pad(i+1, 6)
		}
		s.exec(t, `INSERT INTO tasks (id, user_id, title, slug, status) VALUES ($1, 'ben', 't', 'ben', 'todo')`, testID(9))
		want[testID(9)] = "ben"
		ops = append(ops, op{Entity: "tasks", ID: testID(8), New: true, Set: set("title", `"t"`, "slug", `"ben"`)})
		no := b.send(ops...)
		chk(t, len(no) == 1 && no[0].ID == testID(8) && no[0].Status == http.StatusConflict, "refused=%v", no)
		wantRows(t, s, "tasks", "slug", want)
	})
}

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
		s.exec(t, `INSERT INTO tasks (id, user_id, title, slug, status) VALUES ($1, $2, 't', $3, 'todo')`, testID(i), b.id(), pad(i, 6))
		ops = append(ops, op{Entity: "tasks", ID: testID(i), Set: set("slug", `"`+pad(i+1, 6)+`"`)})
	}
	no := b.send(ops...)
	chk(t, len(no) > 0 && tried.Load() <= 2*maxOps, "%d ops took %d writes, %d refused", len(ops), tried.Load(), len(no))
}

func TestRowDeletedTwiceIsGone(t *testing.T) {
	s, b := pAna(t)
	id := b.addSync("tasks", "title", "Milk")
	b.offDel("tasks", id)
	other := signedIn(t, s, ana, variant{})
	other.remove("tasks", id)
	other.sync()
	chk(t, len(other.send(op{Entity: "tasks", ID: id, Delete: true})) == 0, "second delete refused")
	b.onSyncOK()
	wantRows(t, s, "tasks", "title", sm())
}

func TestChangeIsAppliedWholeOrNotAtAll(t *testing.T) {
	s, b := pAna(t)
	id := b.addSync("tasks", "title", "one")
	no := b.send(op{Entity: "tasks", ID: id, Set: set("title", `"two"`, "status", `"done"`), Moves: []move{{Key: "begin", From: "todo"}}})
	req(t, len(no) == 1, "refused=%v, want 1", no)
	wantRows(t, s, "tasks", "title", sm(id, "one"))
	wantRows(t, s, "tasks", "status", sm(id, "todo"))
	var receipts int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM localfirst_applied WHERE copy_id = 'made by hand'`).Scan(&receipts)
	chk(t, err == nil && receipts == 0, "%d receipts, %v", receipts, err)
}

func TestSyncIsAudited(t *testing.T) {
	s, b := pAna(t, variant{more: func(app *framework.App, browser bool) {
		if !browser {
			app.WithAuditLog(framework.AuditConfig{})
		}
	}})
	b.send(op{Entity: "tasks", ID: testID(1), New: true, Set: set("title", `"Milk"`)})
	diffs := s.rows(t, "audit_log", "diff")
	for _, diff := range diffs {
		contains(t, diff, "client_ip", "Milk")
	}
	chk(t, len(diffs) == 1, "%d audit rows, want 1", len(diffs))
}

func TestReceiptsDoNotStayForEver(t *testing.T) {
	t.Parallel()
	conn := sqliteDB(t)
	s := startServer(t, conn, variant{})
	b := signedUp(t, s, ana)
	left := func(user, copy string, n int, age time.Duration) {
		s.exec(t, `INSERT INTO localfirst_applied (user_id, copy_id, n, change, applied_at) VALUES ($1, $2, $3, '', $4)`, user, copy, n, time.Now().Add(-age).Unix())
	}
	left(b.id(), "lost", 1, receiptLife+time.Hour)
	left(b.id(), "in a drawer", 1, receiptLife-time.Hour)
	left(b.id(), "made by hand", -2, lateLife+time.Minute)
	left(b.id(), "made by hand", -1, lateLife-time.Minute)
	left("ben", "lost", 1, receiptLife+time.Hour)
	b.send(op{Entity: "tasks", ID: testID(1), New: true, Set: set("title", `"Milk"`)})
	chk(t, s.count(t, receiptTable) == 4, "receipts=%d, want 4", s.count(t, receiptTable))
	startServer(t, conn, variant{})
	chk(t, s.count(t, receiptTable) == 3, "receipts after restart=%d, want 3", s.count(t, receiptTable))
	hasExp := slices.ContainsFunc(datexport.All(), func(x datexport.DataExporter) bool { return x.Table == receiptTable })
	hasEra := slices.ContainsFunc(datexport.AllErasers(), func(x datexport.DataEraser) bool { return x.Table == receiptTable && x.Column == "user_id" })
	chk(t, hasExp && hasEra, "export/erasure missing receipts")
}

// --- Apply, hooks, permissions, modules, advisory states ---

func jobs(more func(app *framework.App)) variant {
	return variant{names: []string{"jobs"}, more: func(app *framework.App, browser bool) {
		app.Entity("jobs", framework.EntityConfig{
			Fields: []schema.Field{{Name: "title", Type: schema.String}, states("open", "closed")},
			States: &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{{Key: "close", From: []string{"open"}, To: "closed", Permission: "jobs:close"}}},
			Exposure: &framework.ExposureConfig{
				Access:    framework.AccessControl{Read: "jobs:read", Create: "jobs:create", Update: "jobs:update", Delete: "jobs:delete"},
				ReadScope: &entity.ReadScopeConfig{Unrestricted: "jobs:all", Filter: []entity.RowPredicate{{Field: "status", Value: "nothing"}}},
			},
		})
		if !browser {
			more(app)
		}
	}}
}

func TestDeciderThatReadsTheDatabaseHoldsNoSyncUp(t *testing.T) {
	t.Parallel()
	conn := sqliteDB(t)
	conn.SetMaxOpenConns(1)
	v := jobs(func(app *framework.App) {
		app.Use(access.DeciderMiddleware(func(ctx context.Context, _ []string, perm access.Permission, about access.Ref) access.Decision {
			if about.Type != "jobs" {
				return access.DecisionAbstain
			}
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			var n int
			if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM jobs`).Scan(&n); err != nil {
				t.Errorf("%s of %q: %v", perm, about.ID, err)
				return access.DecisionDeny
			}
			return access.DecisionAllow
		}))
	})
	s := startServer(t, conn, v)
	register(t, s, ana)
	b := signedIn(t, s, ana, v)
	for _, o := range []op{
		{ID: testID(1), New: true, Set: set("title", `"one"`)},
		{ID: testID(2), New: true, Set: set("title", `"two"`)},
		{ID: testID(1), Set: set("title", `"1"`, "status", `"closed"`), Moves: []move{{Key: "close", From: "open"}}},
		{ID: testID(2), Delete: true},
	} {
		o.Entity = "jobs"
		no := b.send(o)
		req(t, len(no) == 0, "%+v: %v", o, no)
	}
	wantRows(t, s, "jobs", "title||' '||status", sm(testID(1), "1 closed"))
}

func TestSecurity_HookGetsAVerdictOfItsOwnAboutSomethingElse(t *testing.T) {
	t.Parallel()
	other, asked, got := &person{ID: "somebody else"}, atomic.Int64{}, make(chan bool, 8)
	v := jobs(func(app *framework.App) {
		app.Use(access.DeciderMiddleware(func(ctx context.Context, roles []string, may access.Permission, about access.Ref) access.Decision {
			u, _ := handler.GetUser(ctx)
			switch {
			case about.Type != "jobs":
				return access.DecisionAbstain
			case u == other, slices.Contains(roles, "guest"), tenant.GetTenantID(ctx) == "elsewhere", may == "jobs:price" && asked.Add(1) == 1:
				return access.DecisionDeny
			}
			return access.DecisionAllow
		}))
		app.HookRegistry("jobs").RegisterHook(hook.BeforeUpdate, func(ctx context.Context, _ any) error {
			for _, c := range []context.Context{ctx, handler.SetUser(ctx, other), access.WithRoles(ctx, []string{"guest"}), tenant.SetTenantID(ctx, "elsewhere")} {
				got <- access.CanResource(c, "jobs:update", access.Ref{Type: "jobs", ID: testID(1)})
			}
			for range 2 {
				got <- access.CanResource(ctx, "jobs:price", access.Ref{Type: "jobs", ID: testID(1)})
			}
			return nil
		})
	})
	_, b := anaOn(t, v)
	no := b.send(op{Entity: "jobs", ID: testID(1), New: true, Set: set("title", `"one"`)}, op{Entity: "jobs", ID: testID(1), Set: set("title", `"1"`)})
	req(t, len(no) == 0, "%v", no)
	close(got)
	for i, want := range []bool{true, false, false, false, false, true} {
		chk(t, <-got == want, "answer %d mismatch", i+1)
	}
}

func TestSecurity_ReadHooksGetTheRequestOfASync(t *testing.T) {
	t.Parallel()
	inside := func(r *http.Request) []hook.WhereClause {
		if r.Header.Get("X-CSRF-Token") != "" && strings.HasPrefix(r.RemoteAddr, "127.0.0.1:") && r.URL.Path != "/" {
			return nil
		}
		return []hook.WhereClause{{SQL: "1 = 0"}}
	}
	s, b := anaOn(t, variant{more: func(app *framework.App, browser bool) {
		if !browser {
			framework.OnBeforeList(app, "tasks", func(_ context.Context, p *hook.ListPayload) error { p.Where = inside(p.Request); return nil })
			framework.OnBeforeGet(app, "tasks", func(_ context.Context, p *hook.GetPayload) error { p.Where = inside(p.Request); return nil })
		}
	}})
	id := b.addSync("tasks", "title", "Milk")
	b.mod("tasks", id, "title", "Bread")
	b.syncOK()
	b.wantBoth(s, "tasks", "title", sm(id, "Bread"))
}

func TestReadHooksInTheWayOfAChange(t *testing.T) {
	s, b := pAna(t, variant{more: func(app *framework.App, browser bool) {
		if !browser {
			framework.OnBeforeGet(app, "tasks", func(_ context.Context, p *hook.GetPayload) error {
				if p.ID == testID(1) {
					return errors.New("not for everyone")
				}
				return nil
			})
			framework.OnAfterGet(app, "tasks", func(_ context.Context, p *hook.GetPayload) error { p.Result["status"] = "in progress"; return nil })
		}
	}})
	for i := range 2 {
		s.addTask(t, b, testID(i), "x")
	}
	begin := []move{{Key: "begin", From: "todo"}}
	chk(t, len(b.send(op{Entity: "tasks", ID: testID(0), Set: set("status", `"doing"`), Moves: begin})) == 0, "move past hook failed")
	for name, o := range map[string]op{
		"an edit":            {Set: set("title", `"y"`)},
		"a move":             {Set: set("status", `"doing"`), Moves: begin},
		"a move it is past":  {Set: set("status", `"todo"`), Moves: []move{{Key: "reopen", From: "done"}}},
		"nothing in its set": {},
	} {
		o.Entity, o.ID = "tasks", testID(1)
		no := b.send(o)
		chk(t, len(no) == 1 && no[0].Status == http.StatusNotFound, "%s: %v, want 404", name, no)
	}
	chk(t, len(b.send(op{Entity: "tasks", ID: testID(1), Delete: true})) == 0, "delete hidden failed")
	wantRows(t, s, "tasks", "status", sm(testID(0), "doing", testID(1), "todo"))
}

func TestSecurity_SyncOfARowUnderAHiddenParent(t *testing.T) {
	s, b := pAna(t, variant{names: []string{"projects", "items"}, more: func(app *framework.App, browser bool) {
		pub := &framework.ExposureConfig{Access: framework.AccessControl{Create: entity.Anyone, Update: entity.Anyone}}
		app.Entity("projects", framework.EntityConfig{Exposure: pub, Fields: []schema.Field{{Name: "name", Type: schema.String}}})
		app.Entity("items", framework.EntityConfig{
			Exposure:  pub,
			Fields:    []schema.Field{{Name: "project_id", Type: schema.Relation, To: "projects"}},
			Relations: []entity.Relation{entity.BelongsTo("project", "projects", "project_id")},
		})
		if !browser {
			framework.OnBeforeGet(app, "projects", func(_ context.Context, p *hook.GetPayload) error {
				p.AddWhere("name <> $1", "hidden")
				return nil
			})
		}
	}})
	for i, name := range []string{"seen", "hidden"} {
		s.exec(t, `INSERT INTO projects (id, name) VALUES ($1, $2)`, testID(i), name)
	}
	for i, project := range []int{0, 1, 2} {
		status, _ := b.post("/items", []byte(`{"projectId":"`+testID(project)+`"}`))
		s.exec(t, `DELETE FROM items`)
		got := http.StatusCreated
		if no := b.send(op{Entity: "items", ID: testID(10 + i), New: true, Set: set("projectId", `"`+testID(project)+`"`)}); len(no) != 0 {
			got = no[0].Status
		}
		chk(t, got == status, "project %d: sync=%d POST=%d", project, got, status)
	}
}

type desk struct{}

func (desk) Name() string                       { return "desk" }
func (desk) Manifest() framework.ModuleManifest { return framework.ModuleManifest{} }
func (desk) Init(app *framework.App) error {
	app.Entity("memos", framework.EntityConfig{
		Scope:  &entity.ScopeConfig{OwnerField: "user_id"},
		Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "text", Type: schema.String}},
	})
	return nil
}

func deskVariant(names ...string) variant {
	return variant{names: names, more: func(app *framework.App, _ bool) { app.RegisterModule(desk{}) }}
}

func (s *half) turnDesk(t *testing.T, on bool) {
	t.Helper()
	turn := s.app.Modules().Disable
	if on {
		turn = s.app.Modules().Enable
	}
	noErr(t, turn(t.Context(), "desk"))
}

func TestSecurity_SyncOfADisabledModulesEntity(t *testing.T) {
	s, b := pAna(t, deskVariant("memos"))
	kept := b.addSync("memos", "text", "a")
	s.turnDesk(t, false)
	for name, o := range map[string]op{
		"a new row": {ID: testID(1), New: true, Set: set("text", `"b"`)},
		"an edit":   {ID: kept, Set: set("text", `"b"`)},
		"a delete":  {ID: kept, Delete: true},
	} {
		o.Entity = "memos"
		no := b.send(o)
		chk(t, len(no) == 1 && no[0].Status == http.StatusNotFound, "%s: %v, want 404", name, no)
	}
	b.sync()
	wantRows(t, b.copy, "memos", "text", sm())
	wantRows(t, s, "memos", "text", sm(kept, "a"))
	s.turnDesk(t, true)
	b.sync()
	wantRows(t, b.copy, "memos", "text", sm(kept, "a"))
}

func TestChangesMadeWhileTheirModuleIsOff(t *testing.T) {
	s, b := pAna(t, deskVariant("memos"))
	edited, deleted := b.add("memos", "text", "a"), b.add("memos", "text", "old")
	b.sync()
	s.turnDesk(t, false)
	b.mod("memos", edited, "text", "b")
	b.remove("memos", deleted)
	added := b.add("memos", "text", "c")
	b.syncRefused(3)
	contains(t, b.changes(), "Memo: old", phraseDeleted.Text(t.Context()))
	s.turnDesk(t, true)
	b.decide("dismiss", "memos", edited)
	b.decide("dismiss", "memos", deleted)
	b.decide("retry", "memos", added)
	b.syncOK()
	want := sm(edited, "a", deleted, "old", added, "c")
	b.wantBoth(s, "memos", "text", want)
}

func TestMoreDeletesThanARequestHoldsWhileTheirModuleIsOff(t *testing.T) {
	s, b := pAna(t, deskVariant("memos"))
	const n = maxOps + 20
	b.copy.exec(t, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < $1)
		INSERT INTO memos (id, user_id, text) SELECT printf('00000000-0000-4000-8000-%012d', i), $2, 'x' FROM n`, n, b.id())
	b.syncOK()
	s.turnDesk(t, false)
	b.copy.exec(t, `DELETE FROM memos`)
	b.syncRefused(n)
	chk(t, s.count(t, "memos") == n, "server memos=%d, want %d", s.count(t, "memos"), n)
}

func TestModuleGoesOffDuringASync(t *testing.T) {
	s, b := pAna(t, deskVariant("memos", "lists"))
	for i := range 8 {
		s.exec(t, `INSERT INTO memos (id, user_id, text) VALUES ($1, $2, $3)`, testID(i), b.id(), pad(i, 1<<20))
	}
	s.exec(t, `INSERT INTO lists (id, user_id, name) VALUES ($1, $2, 'Home')`, testID(9), b.id())
	asked := 0
	b.net.onPost = func([]byte) {
		if asked++; asked == 1 {
			s.turnDesk(t, false)
		}
	}
	b.sync()
	req(t, asked >= 2, "asked=%d, want >=2", asked)
	wantRows(t, b.copy, "memos", "id", sm())
	wantRows(t, b.copy, "lists", "name", sm(testID(9), "Home"))
}

func TestChangeOfARowReadScopeHides(t *testing.T) {
	s, b := pAna(t, variant{names: []string{"posts"}, more: func(app *framework.App, _ bool) {
		app.Entity("posts", framework.EntityConfig{
			Fields: []schema.Field{{Name: "title", Type: schema.String}, states("draft", "sent", "read")},
			States: &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{
				{Key: "send", From: []string{"draft"}, To: "sent"}, {Key: "read", From: []string{"sent"}, To: "read"},
			}},
			Exposure: &framework.ExposureConfig{
				Access:    framework.AccessControl{Create: entity.Anyone, Update: entity.Anyone, Delete: entity.Anyone},
				ReadScope: &entity.ReadScopeConfig{Unrestricted: "posts:all", Filter: []entity.RowPredicate{{Field: "status", Value: "draft"}}},
			},
		})
	}})
	for i := range 4 {
		s.exec(t, `INSERT INTO posts (id, title, status) VALUES ($1, 'x', 'sent')`, testID(i))
	}
	for i, o := range []op{
		{Set: set("title", `"y"`)},
		{Set: set("status", `"read"`), Moves: []move{{Key: "read", From: "sent"}}},
		{Set: set("status", `"sent"`), Moves: []move{{Key: "send", From: "draft"}}},
		{Delete: true},
	} {
		o.Entity, o.ID = "posts", testID(i)
		chk(t, len(b.send(o)) == 0, "%+v refused", o)
	}
	wantRows(t, s, "posts", "title||' '||status", sm(testID(0), "y sent", testID(1), "x read", testID(2), "x sent"))
}

func TestSecurity_NoReceiptForWhatAPersonMayNotDo(t *testing.T) {
	s := pServer(t)
	b := signedUp(t, s, ana, "reader")
	s.exec(t, `INSERT INTO tags (id, name) VALUES ($1, 'red')`, testID(1))
	for name, o := range map[string]op{
		"a delete of nothing":    {ID: testID(2), Delete: true},
		"an edit of nothing":     {ID: testID(2), Set: set("name", `"blue"`)},
		"an edit with no fields": {ID: testID(1)},
	} {
		o.Entity = "tags"
		no := b.send(o)
		chk(t, len(no) == 1 && no[0].Status == http.StatusForbidden, "%s: %v, want 403", name, no)
	}
	chk(t, s.count(t, receiptTable) == 0, "receipts=%d", s.count(t, receiptTable))
}

func TestMovesOfAnAdvisoryEntity(t *testing.T) {
	t.Parallel()
	v := owned("posts", &entity.StatesConfig{Field: "status", Advisory: true, Transitions: []entity.Transition{
		{Key: "submit", From: []string{"draft"}, To: "review", Stamp: "sent_at"},
		{Key: "publish", From: []string{"review"}, To: "published", System: true},
		{Key: "read", From: []string{"published"}, To: "published", Stamp: "read_at"},
	}}, nil, states("draft", "review", "published"), schema.Field{Name: "sent_at", Type: schema.Timestamp}, schema.Field{Name: "read_at", Type: schema.Timestamp})
	inner, moves := v.more, make(chan string, 16)
	var edits atomic.Int64
	v.more = func(app *framework.App, browser bool) {
		inner(app, browser)
		if !browser {
			app.HookRegistry("posts").RegisterHook(hook.BeforeUpdate, func(ctx context.Context, _ any) error {
				if m := crud.TransitionFromContext(ctx); m != "" {
					moves <- m
				} else {
					edits.Add(1)
				}
				return nil
			})
		}
	}
	s, b := anaOn(t, v)
	b.offline()
	moved, written, both := b.add("posts", "title", "a"), b.add("posts", "title", "b"), b.add("posts", "title", "c")
	b.transition("posts", moved, "submit")
	b.mod("posts", written, "status", "published")
	b.transition("posts", both, "submit")
	b.mod("posts", both, "status", "published", "title", "C")
	b.onSyncOK()
	wantRows(t, s, "posts", "status", sm(moved, "review", written, "published", both, "published"))
	wantRows(t, s, "posts", "sent_at IS NOT NULL", sm(moved, "1", written, "0", both, "1"))
	wantRows(t, s, "posts", "title", sm(moved, "a", written, "b", both, "C"))
	chk(t, len(moves) == 2 && <-moves == "submit" && <-moves == "submit", "moves mismatch")
	chk(t, len(b.send(op{Entity: "posts", ID: moved, Set: set("status", `"published"`), Moves: []move{{Key: "publish", From: "review"}}})) == 0, "system move")
	chk(t, len(moves) == 0, "ran system move")
	chk(t, len(b.send(op{Entity: "posts", ID: both, Set: set("status", `"review"`), Moves: []move{{Key: "withdraw", From: "published"}}})) == 0, "unknown move")
	edits.Store(0)
	b.modSync("posts", written, "status", "draft", "title", "B")
	chk(t, edits.Load() == 1, "edits=%d, want 1", edits.Load())
	b.moveSync("posts", written, "submit")
	chk(t, edits.Load() == 1, "stamp written as edit")
	b.offMod("posts", both, "status", "draft")
	b.transition("posts", both, "submit")
	b.mod("posts", both, "readAt", "2026-01-02T03:04:05Z")
	b.onSyncOK()
	wantRows(t, s, "posts", "status", sm(moved, "published", written, "review", both, "review"))
	wantRows(t, s, "posts", "read_at IS NOT NULL", sm(moved, "0", written, "0", both, "1"))
}

func TestEditAndMovesInEitherOrder(t *testing.T) {
	t.Parallel()
	for name, advisory := range map[string]bool{"enforced": false, "advisory": true} {
		t.Run(name, func(t *testing.T) { t.Parallel(); testEitherOrder(t, advisory) })
	}
}

func testEitherOrder(t *testing.T, advisory bool) {
	v := owned("orders", &entity.StatesConfig{Field: "status", Advisory: advisory, Transitions: []entity.Transition{
		{Key: "close", From: []string{"open"}, To: "closed"}, {Key: "reopen", From: []string{"closed"}, To: "open"},
	}}, nil, states("open", "closed"))
	v.more = checkOrder(v.more, func(_ bool, move string, order map[string]any) error {
		if move == "" && order["status"] == "closed" {
			return errors.New("a closed order is not edited")
		}
		return nil
	})
	s, b := anaOn(t, v)
	id := b.addSync("orders", "title", "one")
	b.mod("orders", id, "title", "two")
	b.transition("orders", id, "close")
	b.syncOK()
	b.transition("orders", id, "reopen")
	b.mod("orders", id, "title", "three")
	b.syncOK()
	wantRows(t, s, "orders", "title||' '||status", sm(id, "three open"))
	b.moveSync("orders", id, "close")
	no := b.send(op{Entity: "orders", ID: id, Set: set("title", `"four"`, "status", `"closed"`), Moves: []move{{Key: "close", From: "open"}}})
	chk(t, len(no) == 1 && strings.Contains(no[0].Text, "closed order"), "refused=%v", no)
	wantRows(t, s, "orders", "title||' '||status", sm(id, "three closed"))
}

func checkOrder(more func(*framework.App, bool), check func(browser bool, move string, order map[string]any) error) func(*framework.App, bool) {
	return func(app *framework.App, browser bool) {
		more(app, browser)
		app.HookRegistry("orders").RegisterHook(hook.BeforeUpdate, func(ctx context.Context, _ any) error {
			ch, err := app.CrudHandler("orders")
			if err != nil {
				return err
			}
			rows, err := ch.ListAll(ctx, crud.ListOptions{})
			if err != nil {
				return err
			}
			return check(browser, crud.TransitionFromContext(ctx), rows[0])
		})
	}
}

func TestOrderThatIsRefusedLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	v := owned("orders", &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{{Key: "close", From: []string{"open"}, To: "closed"}}}, nil, states("open", "closed"))
	more := checkOrder(v.more, func(browser bool, move string, order map[string]any) error {
		if !browser && move != "" && order["title"] != "one" {
			return errors.New("an edited order is not closed")
		}
		return nil
	})
	v.more = func(app *framework.App, browser bool) { more(app, browser); app.WithAuditLog(framework.AuditConfig{}) }
	onBothWith(t, v, func(t *testing.T, s *half) {
		register(t, s, ana)
		b := signedIn(t, s, ana, v)
		id := b.addSync("orders", "title", "one")
		b.offMove("orders", id, "close")
		b.mod("orders", id, "title", "two")
		b.onSyncOK()
		wantRows(t, s, "orders", "title||' '||status", sm(id, "two closed"))
		chk(t, s.count(t, "audit_log") == 3, "audit_log=%d, want 3", s.count(t, "audit_log"))
	})
}

func TestReceiptOfAnUnansweredChangeStays(t *testing.T) {
	s, b := pAna(t)
	id := b.addSync("tasks", "title", "one")
	other := signedIn(t, s, ana, variant{})
	b.net.lost.Store(true)
	b.mod("tasks", id, "title", "two")
	req(t, b.syncErr() != nil, "sync with no answer succeeded")
	b.net.lost.Store(false)
	s.exec(t, `UPDATE localfirst_applied SET applied_at = $1`, time.Now().Add(-lateLife-time.Hour).Unix())
	other.sync()
	for _, title := range []string{"three", "four", "five"} {
		other.modSync("tasks", id, "title", title)
	}
	b.sync()
	wantRows(t, s, "tasks", "title", sm(id, "five"))
}

func TestRequestThatComesLateChangesNothing(t *testing.T) {
	s, b := pAna(t)
	id := b.addSync("tasks", "title", "one")
	var late []byte
	b.net.onPost = func(sent []byte) {
		if late == nil && strings.Contains(string(sent), `"ops":`) {
			late = append([]byte{}, sent...)
		}
	}
	b.offMod("tasks", id, "title", "two")
	b.loseAnswer()
	b.onSync()
	b.modSync("tasks", id, "title", "three")
	var r syncRequest
	noErr(t, json.Unmarshal(late, &r))
	st, out, body := b.raw(r)
	chk(t, st == http.StatusOK && len(out.Refused) == 0, "late: %d %s", st, body)
	wantRows(t, s, "tasks", "title", sm(id, "three"))
}

func TestNumberUsedAgainIsAnotherChange(t *testing.T) {
	s, b := pAna(t)
	id := b.addSync("tasks", "title", "one")
	for _, title := range []string{`"two"`, `"three"`} {
		_, out, body := b.raw(syncRequest{User: b.id(), Copy: "c", Ops: []op{{N: 7, Entity: "tasks", ID: id, Set: set("title", title)}}, Have: map[string]held{}})
		req(t, len(out.Refused) == 0, "%s", body)
	}
	wantRows(t, s, "tasks", "title", sm(id, "three"))
}

func TestSecurity_ReceiptsOfOnePersonStopNobodyElse(t *testing.T) {
	s := pServer(t)
	for _, email := range []string{ana, ben} {
		b := signedUp(t, s, email)
		b.raw(syncRequest{User: b.id(), Copy: "same", Ops: []op{{N: 1, Entity: "lists", ID: testID(len(s.rows(t, "lists", "name"))), New: true, Set: set("name", `"mine"`)}}, Have: map[string]held{}})
		b.raw(syncRequest{User: b.id(), Copy: "same", Ops: []op{{N: 2, Entity: "lists", ID: testID(9), Delete: true}}, Have: map[string]held{}})
	}
	chk(t, s.count(t, "lists") == 2, "lists=%d, want 2", s.count(t, "lists"))
	chk(t, s.count(t, receiptTable) == 4, "receipts=%d, want 4", s.count(t, receiptTable))
}

// --- Ordering, dependencies, retries, edge cases ---

func ownRows(more ...schema.Field) framework.EntityConfig {
	return framework.EntityConfig{
		Scope:  &entity.ScopeConfig{OwnerField: "user_id"},
		Fields: append([]schema.Field{{Name: "user_id", Type: schema.String}, {Name: "title", Type: schema.String}}, more...),
	}
}

func boards(soft bool, more ...schema.Field) variant {
	return variant{names: []string{"boards", "cards"}, more: func(app *framework.App, _ bool) {
		bCfg, cCfg := ownRows(), ownRows(append(more, schema.Field{Name: "board_id", Type: schema.Relation, To: "boards"})...)
		bCfg.Scope.SoftDelete = soft
		cCfg.Relations = []entity.Relation{entity.BelongsTo("board", "boards", "board_id").OnDeleteAction(entity.OnDeleteCascade)}
		app.Entity("boards", bCfg)
		app.Entity("cards", cCfg)
	}}
}

func TestRowThatMovedAwayOutlivesItsParent(t *testing.T) {
	pBothAna(t, boards(false), func(t *testing.T, s *half, b *browser) {
		old, keep := b.add("boards", "title", "old"), b.add("boards", "title", "keep")
		card := b.addSync("cards", "title", "my work", "boardId", old)
		b.offMod("boards", old, "title", "old, to be deleted")
		b.mod("cards", card, "boardId", keep)
		b.remove("boards", old)
		b.onSyncOK()
		wantRows(t, s, "boards", "title", sm(keep, "keep"))
		b.wantBoth(s, "cards", "title", sm(card, "my work"))
	})
}

func TestParentStaysWhileTheServerRefusesToLetAChildGo(t *testing.T) {
	t.Parallel()
	refuses := true
	v := boards(false)
	more := v.more
	v.more = func(app *framework.App, browser bool) {
		more(app, browser)
		app.HookRegistry("cards").RegisterHook(hook.BeforeUpdate, func(context.Context, any) error {
			if refuses && !browser {
				return errors.New("not now")
			}
			return nil
		})
	}
	s, b := anaOn(t, v)
	old, keep := b.add("boards", "title", "old"), b.add("boards", "title", "keep")
	card := b.addSync("cards", "title", "my work", "boardId", old)
	b.mod("cards", card, "boardId", keep)
	b.remove("boards", old)
	b.sync()
	b.wantUnsent(1, 1)
	wantRows(t, s, "cards", "title", sm(card, "my work"))
	refuses = false
	b.decide("retry", "cards", card)
	b.syncOK()
	wantRows(t, s, "boards", "title", sm(keep, "keep"))
	wantRows(t, s, "cards", "board_id", sm(card, keep))
}

func TestParentGoesWhileTheServerRefusesOtherChanges(t *testing.T) {
	t.Parallel()
	v := boards(true)
	more := v.more
	v.more = func(app *framework.App, browser bool) {
		more(app, browser)
		for _, at := range []hook.HookType{hook.BeforeUpdate, hook.BeforeDelete} {
			app.HookRegistry("cards").RegisterHook(at, func(context.Context, any) error {
				if !browser {
					return errors.New("not now")
				}
				return nil
			})
		}
	}
	s, b := anaOn(t, v)
	board := b.add("boards", "title", "old")
	edited, gone := b.add("cards", "title", "a", "boardId", board), b.add("cards", "title", "b", "boardId", board)
	b.sync()
	b.mod("cards", edited, "title", "A")
	b.remove("cards", gone)
	b.remove("boards", board)
	b.syncRefused(2)
	chk(t, s.rows(t, "boards", "deleted_at")[board] != "<nil>", "board still present")
}

func TestNewRowOnAParentDeletedSince(t *testing.T) {
	s, b := pAna(t, boards(true))
	board := b.addSync("boards", "title", "old")
	b.offMod("boards", board, "title", "done")
	card := b.add("cards", "title", "my work", "boardId", board)
	b.remove("boards", board)
	b.onSyncOK()
	wantRows(t, s, "cards", "title", sm(card, "my work"))
	chk(t, s.rows(t, "boards", "deleted_at")[board] != "<nil>", "board still present")
}

func TestDeletesAreMadeInTheirOrder(t *testing.T) {
	t.Parallel()
	var gone []any
	v := boards(false)
	more := v.more
	v.more = func(app *framework.App, browser bool) {
		more(app, browser)
		app.HookRegistry("cards").RegisterHook(hook.AfterDelete, func(_ context.Context, id any) error {
			if !browser {
				gone = append(gone, id)
			}
			return nil
		})
	}
	s, b := anaOn(t, v)
	board := b.add("boards", "title", "old")
	card := b.addSync("cards", "title", "x", "boardId", board)
	b.offMod("boards", board, "title", "gone soon")
	b.remove("cards", card)
	b.remove("boards", board)
	b.onSyncOK()
	wantRows(t, s, "boards", "title", sm())
	chk(t, slices.Equal(gone, []any{card}), "hook ran for %v", gone)
}

func TestMovesGoAfterTheRowsMadeBeforeThem(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"invoices", "lines"}, more: func(app *framework.App, _ bool) {
		inv := ownRows(states("draft", "sent"))
		inv.States = &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{{Key: "send", From: []string{"draft"}, To: "sent"}}}
		app.Entity("invoices", inv)
		app.Entity("lines", ownRows(schema.Field{Name: "invoice_id", Type: schema.Relation, To: "invoices", Required: true}))
		app.HookRegistry("invoices").RegisterHook(hook.AfterUpdate, func(ctx context.Context, _ any) error {
			if crud.TransitionFromContext(ctx) == "" {
				return nil
			}
			id, _ := crud.AuditRecordIDFor(ctx, "invoices")
			tx, _ := db.TxFromContext(ctx)
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM lines WHERE invoice_id = $1`, id).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return errors.New("an invoice needs a line before it is sent")
			}
			return nil
		})
	}}
	s, b := anaOn(t, v)
	there := b.addSync("invoices", "title", "2026-1")
	b.offMod("invoices", there, "title", "2026-01")
	fresh := b.add("invoices", "title", "2026-2")
	for _, id := range []string{there, fresh} {
		b.add("lines", "title", "work", "invoiceId", id)
	}
	b.transition("invoices", there, "send")
	b.transition("invoices", fresh, "send")
	b.online()
	b.expectNoRefusalOnPost(t)
	b.syncOK()
	wantRows(t, s, "invoices", "status", sm(there, "sent", fresh, "sent"))
	wantRows(t, s, "invoices", "title", sm(there, "2026-01", fresh, "2026-2"))
}

func TestMovesAreMadeInTheirOrder(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"steps"}, more: func(app *framework.App, _ bool) {
		steps := ownRows(states("open", "done"))
		steps.States = &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{{Key: "finish", From: []string{"open"}, To: "done"}}}
		app.Entity("steps", steps)
		app.HookRegistry("steps").RegisterHook(hook.AfterUpdate, func(ctx context.Context, _ any) error {
			if crud.TransitionFromContext(ctx) == "" {
				return nil
			}
			tx, _ := db.TxFromContext(ctx)
			var before int
			err := tx.QueryRowContext(ctx, `SELECT count(*) FROM steps WHERE status = 'open' AND title < $1`, crud.AuditPreImageFromContext(ctx)["title"]).Scan(&before)
			if err == nil && before > 0 {
				err = errors.New("the step before is not done")
			}
			return err
		})
	}}
	s, b := anaOn(t, v)
	ids := map[string]string{}
	for _, title := range []string{"a", "b", "c"} {
		ids[title] = b.add("steps", "title", title)
	}
	b.sync()
	b.offline()
	for _, title := range []string{"c", "b", "a"} {
		b.mod("steps", ids[title], "title", title+"!")
	}
	want := map[string]string{}
	for _, title := range []string{"a", "b", "c"} {
		b.transition("steps", ids[title], "finish")
		want[ids[title]] = "done"
	}
	b.onSyncOK()
	wantRows(t, s, "steps", "status", want)
}

func TestRefusedChangeIsTriedOnceMoreAfterTheOthers(t *testing.T) {
	t.Parallel()
	t.Run("a child of a row that waited for a value", func(t *testing.T) {
		s, b := pAna(t, owned("nodes", nil, nil, schema.Field{Name: "next_id", Type: schema.Relation, To: "nodes"}, schema.Field{Name: "code", Type: schema.String, Unique: true}))
		holder := b.addSync("nodes", "title", "holder", "code", "c1")
		parent := b.offAdd("nodes", "title", "parent", "code", "tmp")
		b.mod("nodes", holder, "code", "c2")
		b.mod("nodes", parent, "code", "c1")
		child := b.add("nodes", "title", "child", "nextId", parent)
		b.onSyncOK()
		wantRows(t, s, "nodes", "title", sm(holder, "holder", parent, "parent", child, "child"))
	})
	t.Run("a value a later request frees", func(t *testing.T) {
		s, b := pAna(t, owned("nodes", nil, nil, schema.Field{Name: "code", Type: schema.String, Unique: true}))
		old := b.addSync("nodes", "title", "old", "code", "milk")
		b.offDel("nodes", old)
		want := sm(b.add("nodes", "title", "new", "code", "milk"), "milk")
		for i := range maxOps {
			code := fmt.Sprint("n", i)
			want[b.add("nodes", "title", "x", "code", code)] = code
		}
		b.onSyncOK()
		wantRows(t, s, "nodes", "code", want)
	})
	t.Run("all a request holds is refused", func(t *testing.T) {
		s, b := pAna(t, owned("nodes", nil, nil, schema.Field{Name: "code", Type: schema.String, Unique: true}, schema.Field{Name: "text", Type: schema.Text}))
		first, second := b.add("nodes", "title", "a", "code", "c1"), b.add("nodes", "title", "b", "code", "c2")
		b.sync()
		b.offline()
		long := strings.Repeat("x", maxOpBytes*2/3)
		b.mod("nodes", first, "code", "tmp", "text", long)
		b.mod("nodes", second, "code", "c3", "text", long)
		b.mod("nodes", first, "code", "c2")
		b.onSyncOK()
		wantRows(t, s, "nodes", "code", sm(first, "c2", second, "c3"))
	})
}

func TestDeletedRowLetsGoOfItsValues(t *testing.T) {
	s, b := pAna(t)
	phone := signedIn(t, s, ana, variant{})
	list := b.add("lists", "name", "L")
	there := b.addSync("tasks", "title", "there", "slug", "bread", "listId", list)
	b.offDel("tasks", there)
	b.remove("tasks", b.add("tasks", "title", "a try", "slug", "milk", "listId", list))
	b.onSyncOK()
	s.exec(t, `UPDATE tasks SET slug = NULL`)
	want := map[string]string{}
	for _, slug := range []string{"milk", "bread"} {
		want[phone.add("tasks", "title", "new", "slug", slug)] = slug
	}
	phone.sync()
	b.syncOK()
	wantRows(t, b.copy, "tasks", "slug", want)
	b.remove("lists", list)
}

func TestRowThatFitsBesideNothingIsReported(t *testing.T) {
	s, b := pAna(t)
	b.copy.exec(t, `UPDATE _localfirst_state SET value = '1' WHERE key = 'applying';
		INSERT INTO tasks (id, title, slug, status, user_id) VALUES ('stray', 'x', 'milk', 'todo', 'nobody');
		UPDATE _localfirst_state SET value = '0' WHERE key = 'applying'`)
	phone := signedIn(t, s, ana, variant{})
	phone.addSync("tasks", "title", "Milk", "slug", "milk")
	chk(t, b.syncErr() != nil, "sync succeeded despite stray row")
}

func signing(field string) variant {
	return variant{more: func(app *framework.App, browser bool) {
		if !browser {
			n := 0
			framework.OnAfterList(app, "tasks", func(_ context.Context, p *hook.ListPayload) error {
				for _, r := range p.Results {
					n++
					r[field] = fmt.Sprintf("https://files.example/x?n=%d", n)
				}
				return nil
			})
		}
	}}
}

func TestSyncEndsThoughRowsNeverAgree(t *testing.T) {
	t.Parallel()
	const rows = 700
	for name, field := range map[string]string{"a key that is no field": "link", "a field": "title"} {
		t.Run(name, func(t *testing.T) {
			s, b := pAna(t, signing(field))
			for i := range rows {
				s.addTask(t, b, testID(i), pad(i, 13<<10))
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			noErr(t, b.copy.b.Sync(ctx))
			chk(t, len(b.copy.rows(t, "tasks", "title")) == rows, "rows=%d, want %d", len(b.copy.rows(t, "tasks", "title")), rows)
			posts := b.net.posts.Load()
			b.sync()
			n := b.net.posts.Load() - posts
			chk(t, (n == 1) == (field == "link"), "idle sync took %d requests", n)
		})
	}
}

func TestLinkToAnIntegerKey(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"boards", "cards"}, more: func(app *framework.App, _ bool) {
		bCfg := ownRows(schema.Field{Name: "num", Type: schema.Int, Required: true})
		bCfg.PrimaryKey = []string{"num"}
		app.Entity("boards", bCfg)
		app.Entity("cards", ownRows(schema.Field{Name: "board_id", Type: schema.Relation, To: "boards"}))
	}}
	onBothWith(t, v, func(t *testing.T, s *half) {
		register(t, s, ana)
		b := signedIn(t, s, ana, v)
		card := b.offAdd("cards", "title", "c")
		for i := range maxOps {
			b.add("cards", "title", fmt.Sprint(i))
		}
		st, row := b.api("POST", "/boards", kv("num", 7, "title", "x"))
		req(t, st == http.StatusCreated, "%d %v", st, row)
		b.mod("cards", card, "boardId", "7")
		b.online()
		b.expectNoRefusalOnPost(t)
		b.syncOK()
		chk(t, s.rows(t, "cards", "board_id")[card] == "7", "board_id=%q, want 7", s.rows(t, "cards", "board_id")[card])
	})
}

func TestDeepValueHoldsUpNoOther(t *testing.T) {
	s, b := pAna(t, tasksWith(schema.Field{Name: "extra", Type: schema.JSON}))
	id, other := b.add("tasks", "title", "x"), b.add("tasks", "title", "y")
	b.sync()
	for _, n := range []int{9990, 9996, 9997, 9998, 9999} {
		title := fmt.Sprint("beside one that is ", n, " deep")
		b.patch("tasks", id, kv("extra", json.RawMessage(strings.Repeat("[", n)+strings.Repeat("]", n))))
		b.modSync("tasks", other, "title", title)
		waiting, _ := b.unsent()
		chk(t, waiting == 0, "%d deep: %d waiting", n, waiting)
		chk(t, s.rows(t, "tasks", "title")[other] == title, "%d deep: other=%q", n, s.rows(t, "tasks", "title")[other])
	}
	b.wantUnsent(0, 1)
}

func TestEmptyNewRowIsSent(t *testing.T) {
	s, b := pAna(t, owned("nodes", nil, nil))
	id := b.addSync("nodes")
	_, ok := s.rows(t, "nodes", "title")[id]
	chk(t, ok, "empty new row did not reach server")
}
