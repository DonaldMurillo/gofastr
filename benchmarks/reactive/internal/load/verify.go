package load

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/fixture"
	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib" // registers "sqlite3"
)

// stored is the database's state at the end of a run.
type stored struct {
	issues    map[int]rowView
	members   map[[2]int]bool
	revisions map[int]int
}

// verify compares what every client shows with the database, read
// directly from the SUT's file rather than through the SUT. A list client
// must show every issue of its project exactly as stored, open-blocker
// counts included, or show nothing when it lost access. A document client
// must show the stored revision.
func (r *run) verify(ctx context.Context) {
	truth, err := readStored(ctx, filepath.Join(r.o.Work, r.sc.Name, "bench.db"))
	if err != nil {
		r.result.Errors = append(r.result.Errors, "verify: "+err.Error())
		return
	}
	cv := &r.result.Convergence
	for _, c := range r.clients {
		cv.Clients++
		ok := c.converged(truth, cv)
		switch {
		case ok:
			cv.Converged++
		case c.slow:
			cv.NotConvergedSlow++
		default:
			cv.NotConverged++
		}
	}
}

func readStored(ctx context.Context, path string) (*stored, error) {
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(path)+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	t := &stored{issues: map[int]rowView{}, members: map[[2]int]bool{}, revisions: map[int]int{}}
	err = queryEach(ctx, db, `SELECT i.id, i.version, i.status, i.priority, i.assignee,
		(SELECT count(*) FROM issue_links l JOIN issues b ON b.id = l.blocker WHERE l.blocked = i.id AND b.status <> 'done')
		FROM issues i`, func(rows *sql.Rows) error {
		var id int
		var v rowView
		if err := rows.Scan(&id, &v.Version, &v.Status, &v.Priority, &v.Assignee, &v.Blocked); err != nil {
			return err
		}
		t.issues[id] = v
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = queryEach(ctx, db, `SELECT team, member FROM memberships`, func(rows *sql.Rows) error {
		var team, user int
		err := rows.Scan(&team, &user)
		t.members[[2]int{team, user}] = err == nil
		return err
	})
	if err != nil {
		return nil, err
	}
	return t, queryEach(ctx, db, `SELECT id, revision FROM documents`, func(rows *sql.Rows) error {
		var id, rev int
		err := rows.Scan(&id, &rev)
		t.revisions[id] = rev
		return err
	})
}

// queryEach runs query and hands every row to scan, stopping at the first
// error.
func queryEach(ctx context.Context, db *sql.DB, query string, scan func(*sql.Rows) error) error {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// converged reports whether c shows what t stores, adding examples of the
// first differences to cv.
func (c *client) converged(t *stored, cv *Convergence) bool {
	example := func(format string, args ...any) {
		if len(cv.Examples) < 25 {
			cv.Examples = append(cv.Examples, fmt.Sprintf(format, args...))
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.kind == "issue" {
		return c.recordMatches(t, example)
	}
	if c.kind == "doc" {
		want := t.revisions[c.doc]
		if c.docRev != want {
			example("user %d doc %d: shows revision %d, stored %d", c.user, c.doc, c.docRev, want)
		}
		return c.docRev == want
	}
	if !t.members[[2]int{fixture.ProjectTeam(c.project), c.user}] {
		ok := len(c.rows) == 0 && (c.state == wire.ScreenRevoked || c.state == wire.ScreenDenied)
		if !ok {
			example("user %d lost project %d but shows %d rows, state %q", c.user, c.project, len(c.rows), c.state)
		}
		return ok
	}
	ok := c.state == wire.ScreenOK || c.state == wire.ScreenRefresh
	if !ok {
		example("user %d project %d: state %q", c.user, c.project, c.state)
	}
	return c.rowsMatch(t, cv, example) && ok
}

// recordMatches compares the live fields an issue client shows with the
// stored row.
func (c *client) recordMatches(t *stored, example func(string, ...any)) bool {
	want := t.issues[c.issue]
	r := c.live.recs["issues#"+itoa(c.issue)]
	if r == nil {
		example("user %d issue %d: shows no record", c.user, c.issue)
		return false
	}
	status, priority := r.slot("status").html, r.slot("priority").html
	if r.v == "w"+itoa(want.Version) && status == want.Status && priority == want.Priority {
		return true
	}
	example("user %d issue %d: shows %s %s/%s, stored w%d %s/%s", c.user, c.issue, r.v, status, priority, want.Version, want.Status, want.Priority)
	return false
}

// rowsMatch compares every issue of c's project with the stored row.
func (c *client) rowsMatch(t *stored, cv *Convergence, example func(string, ...any)) bool {
	ok := true
	for k := 1; k <= fixture.IssuesPerProject; k++ {
		id := fixture.IssueID(c.project, k)
		want, got := t.issues[id], c.rows[id]
		if want.Version == got.Version && want.Status == got.Status && want.Priority == got.Priority &&
			want.Assignee == got.Assignee && want.Blocked == got.Blocked {
			continue
		}
		ok = false
		cv.MismatchedRows++
		example("user %d issue %d: shows v%d %s/%s blocked %d, stored v%d %s/%s blocked %d",
			c.user, id, got.Version, got.Status, got.Priority, got.Blocked, want.Version, want.Status, want.Priority, want.Blocked)
	}
	return ok
}
