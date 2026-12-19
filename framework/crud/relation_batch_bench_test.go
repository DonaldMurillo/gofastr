package crud

import (
	"fmt"
	"strings"
	"testing"
)

// benchTracker is the reader fixture at a page's size: 320 issues, about 250
// of them readable to alice, a 100-issue page of readable ids, and 75 links
// whose blocked issue is on the page and whose blocker is any issue. The link
// table carries both (blocked, blocker) and (blocker, blocked) indexes, as an
// app's would.
func benchTracker(b testing.TB) (*readerFixture, []string, []string) {
	b.Helper()
	f := newReaderFixture(b, scopedIssuesConfig(), readerLinksConfig())
	f.hideClosed()
	f.exec(b, `CREATE INDEX issue_links_blocked ON issue_links (blocked_id, blocker_id)`)
	f.exec(b, `CREATE INDEX issue_links_blocker ON issue_links (blocker_id, blocked_id)`)
	var all, page []string
	var rows []string
	for i := range 320 {
		id := fmt.Sprintf("b%03d", i)
		status := "open"
		switch {
		case i%7 == 3:
			status = "closed"
		case i%11 == 5:
			status = "draft"
		}
		all = append(all, id)
		if status == "open" && len(page) < 100 {
			page = append(page, id)
		}
		rows = append(rows, fmt.Sprintf("('%s', 'alice', 't1', '%s', NULL, NULL)", id, status))
	}
	f.exec(b, "INSERT INTO issues (id, owner, tenant_id, status, secret, deleted_at) VALUES "+strings.Join(rows, ", "))
	rows = rows[:0]
	var links []string
	for k := range 75 {
		id := fmt.Sprintf("bl%02d", k)
		links = append(links, id)
		rows = append(rows, fmt.Sprintf("('%s', '%s', '%s', 'alice', 't1', NULL)", id, all[(k*37+5)%len(all)], page[k]))
	}
	f.exec(b, "INSERT INTO issue_links (id, blocker_id, blocked_id, owner, tenant_id, deleted_at) VALUES "+strings.Join(rows, ", "))
	return f, page, links
}

// BenchmarkCountRelated counts each relation shape over one 100-id page.
// The query plans the relation counts expect on SQLite, from EXPLAIN QUERY
// PLAN:
//
//	many_to_many  SEARCH issue_links USING COVERING INDEX issue_links_blocked
//	              (blocked_id=?), then CORRELATED SCALAR SUBQUERY: SEARCH
//	              issues USING INDEX (id=?) once per link row.
//	many_to_one   SEARCH issue_links USING INDEX (id=?), then the same
//	              correlated issues probe per row.
//	has_many      SEARCH issue_links USING INDEX issue_links_blocker
//	              (blocker_id=?), parents checked by LIST SUBQUERY.
//
// A target gate rendered as "fk IN (SELECT key FROM target WHERE ...)"
// instead plans a LIST SUBQUERY over every readable target and seeks the
// link index once per (page id, readable target) pair.
func BenchmarkCountRelated(b *testing.B) {
	f, page, links := benchTracker(b)
	cases := []struct {
		name, relation string
		parent         *CrudHandler
		ids            []string
	}{
		{"many_to_many", "blocked_by", f.handler(f.issues), page},
		{"many_to_one", "blocker", f.handler(f.links), links},
		{"has_many", "outgoing", f.handler(f.issues), page},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			r := c.parent.Reader(aliceT1())
			b.ReportAllocs()
			for b.Loop() {
				if _, err := r.CountRelated(c.relation, c.ids, ListOptions{}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// TestCountRelatedProbesTargetsByKey: on SQLite a relation count reaches its
// target by key per related row and never scans the target table, which is
// what kept a 100-id many_to_many page under 2 ms in BenchmarkCountRelated.
func TestCountRelatedProbesTargetsByKey(t *testing.T) {
	f, page, links := benchTracker(t)
	for _, c := range []struct {
		relation string
		parent   *CrudHandler
		ids      []string
	}{
		{"blocked_by", f.handler(f.issues), page},
		{"blocks", f.handler(f.issues), page},
		{"blocker", f.handler(f.links), links},
	} {
		r := c.parent.Reader(aliceT1())
		rr, err := r.resolveRelated("CountRelated", c.relation, ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		stmt, args, _, err := rr.countQuery(r.ctx, c.parent, c.ids)
		if err != nil {
			t.Fatal(err)
		}
		plan := queryPlan(t, f, stmt, args)
		if strings.Contains(plan, "SCAN issues") {
			t.Errorf("%s scans the target table:\n%s", c.relation, plan)
		}
	}
}

// queryPlan is EXPLAIN QUERY PLAN's detail column, one step per line.
func queryPlan(t *testing.T, f *readerFixture, stmt string, args []any) string {
	t.Helper()
	rows, err := f.db.Query("EXPLAIN QUERY PLAN "+stmt, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		b.WriteString(detail + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}
