package framework

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"

	"github.com/DonaldMurillo/gofastr/framework/internal/livehub"
)

// Live data never carries a row the viewer cannot read: not in a frame,
// which holds only addresses, commit ids and opaque record tags, and not
// in a sync or mutation answer, which renders as the viewer. Canary
// strings sit in rows u1 may not read, and in a row u1 loses mid-stream.

func assertNoCanary(t *testing.T, where, body string) {
	t.Helper()
	if strings.Contains(body, "CANARY") {
		t.Fatalf("%s carried a canary: %s", where, body)
	}
}

// assertMutationsRefuse checks that a mutation on u2's record, a
// conflict answer for it and a tampered descriptor answer u1 nothing of it.
func assertMutationsRefuse(t *testing.T, f *liveFixture, secret string) {
	t.Helper()
	for _, m := range []string{f.ent + "set", f.ent + "conflict"} {
		rec := f.postJSON("u1", livehub.MutationPath(m)+"?e="+f.ent, map[string]any{"id": secret, "field": "title", "value": "x"}, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s on u2's record: %d %s", m, rec.Code, rec.Body)
		}
		assertNoCanary(t, m+" answer", rec.Body.String())
	}
	d2, _ := f.desc("u2", "a")
	_, body := f.sync("u1", map[string]any{"regions": []map[string]any{{"i": 9, "d": d2}}})
	assertNoCanary(t, "sync with u2's descriptor", body)
}

// setOwner moves a row to owner with plain SQL, out of the CRUD path.
func setOwner(t *testing.T, db *sql.DB, dialect Dialect, table, id, owner string) {
	t.Helper()
	q := "UPDATE " + table + " SET owner_id = ? WHERE id = ?"
	if dialect == DialectPostgres {
		q = "UPDATE " + table + " SET owner_id = $1 WHERE id = $2"
	}
	if _, err := db.Exec(q, owner, id); err != nil {
		t.Fatal(err)
	}
}

func TestLiveCanaryNeverReachesAnotherViewer(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		f := newLiveFixture(t, db)
		f.create("u1", "a", "mine")
		secret := f.create("u2", "a", "CANARY-u2-secret")
		moving := f.create("u1", "a", "CANARY-moving")

		c := f.open("u1", "a")
		d, _ := f.desc("u1", "a")
		req := map[string]any{
			"regions": []map[string]any{{"i": 1, "d": d, "tag": "stale"}},
			"recs":    map[string]map[string]string{f.ent: {secret: "", moving: ""}},
			"fields":  map[string][]string{f.ent: {"title"}},
		}
		out, body := f.sync("u1", req)
		if strings.Contains(body, "CANARY-u2") {
			t.Fatalf("first sync carried u2's row: %s", body)
		}
		if !slices.Contains(out.Lost[f.ent], secret) {
			t.Fatalf("u2's record was not lost to u1: %s", body)
		}
		assertMutationsRefuse(t, f, secret)

		// u1 loses the moving row mid-stream, through app SQL.
		setOwner(t, db, dialect, f.ent, moving, "u2")
		if err := f.app.Live().Changed(context.Background(), f.ent, moving, nil); err != nil {
			t.Fatal(err)
		}
		c.mu.Lock()
		bumps := c.bumps
		c.mu.Unlock()
		if len(bumps) != 1 || bumps[0].Addr != f.addr("a") || bumps[0].Tags != nil {
			t.Fatalf("losing a row bumped %+v, want group a, unkeyed", bumps)
		}
		c.take()
		out, body = f.sync("u1", req)
		assertNoCanary(t, "sync after losing the row", body)
		if !slices.Contains(out.Lost[f.ent], moving) {
			t.Fatalf("the row u1 lost was not listed lost: %s", body)
		}
	})
}

func TestLiveRefusesCrossSiteWrites(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		f := newLiveFixture(t, db)
		n1 := f.create("u1", "a", "one")
		action := livehub.MutationPath(f.ent+"set") + "?" + url.Values{"e": {f.ent}, "id": {n1}, "field": {"title"}}.Encode()
		for name, h := range map[string][2]string{
			"fetch metadata": {"Sec-Fetch-Site", "cross-site"},
			"origin":         {"Origin", "https://evil.example"},
		} {
			req := httptest.NewRequest(http.MethodPost, action, strings.NewReader("value=pwned"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set(h[0], h[1])
			if rec := f.send("u1", req); rec.Code != http.StatusForbidden {
				t.Fatalf("%s: cross-site form post answered %d", name, rec.Code)
			}
			req = httptest.NewRequest(http.MethodPost, livehub.SyncPath, strings.NewReader(`{}`))
			req.Header.Set(h[0], h[1])
			if rec := f.send("u1", req); rec.Code != http.StatusForbidden {
				t.Fatalf("%s: cross-site sync answered %d", name, rec.Code)
			}
		}
		if row, _ := f.ch.GetOne(liveAs("u1"), n1, nil); row["title"] != "one" {
			t.Fatalf("a cross-site post wrote %v", row["title"])
		}
	})
}

// Security F1 (review round 2): more ids of one entity than an IN list
// takes is refused before anything is read, and a held id the read would
// refuse is answered lost unread, so neither answer carries a record u1
// cannot read. A write to a record u1 cannot read reaches u1's stream
// only as its channel's address and an opaque record tag.
func TestLiveRefusedSyncReadsNothing(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		f := newLiveFixture(t, db)
		nums := f.intKeyedEntity(t, db)
		secret := f.create("u2", "a", "CANARY-u2")
		c := f.open("u1", "a")
		junk := map[string]string{}
		for i := range filter.MaxINListEntries + 1 {
			junk[strconv.Itoa(i)] = ""
		}
		for name, tc := range map[string]struct {
			held map[string]string
			want int
		}{
			"more ids than an IN list takes": {junk, http.StatusRequestEntityTooLarge},
			"an id the key cannot hold":      {map[string]string{"x1": ""}, http.StatusOK},
		} {
			rec := f.postJSON("u1", livehub.SyncPath, map[string]any{
				"recs":   map[string]map[string]string{f.ent: {secret: ""}, nums: tc.held},
				"fields": map[string][]string{f.ent: {"title"}, nums: {"title"}}}, nil)
			if rec.Code != tc.want {
				t.Errorf("%s: sync answered %d, want %d", name, rec.Code, tc.want)
			}
			var lost struct{ Lost map[string][]string }
			if rec.Code == http.StatusOK && (json.Unmarshal(rec.Body.Bytes(), &lost) != nil || len(lost.Lost[nums]) != 1 || len(lost.Lost[f.ent]) != 1) {
				t.Errorf("%s: answer %s, want the bad id and u2's record lost", name, rec.Body)
			}
			assertNoCanary(t, name, rec.Body.String())
		}
		f.update("u2", secret, "CANARY-y")
		assertBumpsHideRecord(t, c, secret)
	})
}

// assertBumpsHideRecord fails when a bump c got spells secret or the
// canary in a tag, or carries a patch.
func assertBumpsHideRecord(t *testing.T, c *liveConn, secret string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, b := range c.bumps {
		for _, tag := range b.Tags {
			if strings.Contains(tag, secret) || strings.Contains(tag, "CANARY") {
				t.Fatalf("a bump tag spells the record: %+v", b)
			}
		}
		if b.Patch != nil {
			t.Fatalf("a record write carried a patch: %+v", b)
		}
	}
}

// intKeyedEntity registers a second holdable entity keyed on an integer
// column.
func (f *liveFixture) intKeyedEntity(t *testing.T, db *sql.DB) string {
	t.Helper()
	nums := "zzlivenums" + strconv.Itoa(int(liveSeq.Add(1)))
	f.app.Entity(nums, entity.EntityConfig{Table: nums, PrimaryKey: []string{"n"}, Fields: []schema.Field{
		{Name: "n", Type: schema.Int},
		{Name: "title", Type: schema.String},
	}})
	if err := AutoMigrate(db, f.app.Registry); err != nil {
		t.Fatal(err)
	}
	f.app.Live().Field(nums, "title", func(context.Context, map[string]any) render.HTML { return "" })
	return nums
}

func (f *liveFixture) update(uid, id, title string) {
	f.t.Helper()
	if _, err := f.ch.UpdateOne(liveAs(uid), id, map[string]any{"title": title}); err != nil {
		f.t.Fatal(err)
	}
}
