package framework

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/internal/livehub"
	"github.com/DonaldMurillo/gofastr/framework/live"
)

// Live data never carries a row the viewer cannot read: not in a frame,
// which holds only subscription numbers, and not in a sync or mutation
// answer, which renders as the viewer. Canary strings sit in rows u1 may
// not read, and in a row u1 loses mid-stream.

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
	_, body := f.sync("u1", map[string]any{"c": "c1", "subs": []map[string]any{{"i": 9, "d": d2}}})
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

		c := f.open("c1", "u1")
		d, _ := f.desc("u1", "a")
		req := map[string]any{
			"c":      "c1",
			"subs":   []map[string]any{{"i": 1, "d": d, "tag": "stale"}},
			"recs":   map[string]map[string]string{f.ent: {secret: "", moving: ""}},
			"fields": map[string][]string{f.ent: {"title"}},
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
		live.Changed(f.app.withLive(context.Background()), f.ent, moving, nil)
		if got := c.take(); !slices.Contains(got, 0) || !slices.Contains(got, 1) {
			t.Fatalf("losing a row marked %v, want the region and held records", got)
		}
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
