package sut

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/fixture"
	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/procstat"
	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/dsl"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("encode response", "err", err)
	}
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := handler.DecodeStrict(http.MaxBytesReader(w, r.Body, 64<<10), v); err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return false
	}
	return true
}

const memberOfProject = `SELECT 1 FROM projects p JOIN memberships m ON m.team = p.team WHERE p.id = ? AND m.member = ?`

// mutateIssue changes one property under optimistic concurrency: the
// write names the version it saw and fails with 409 when another write
// got there first. A status change that opens or closes a blocker also
// changes the rows it blocks, which the delivery path re-sends.
func (s *Server) mutateIssue(w http.ResponseWriter, r *http.Request) {
	s.http.mutations.Add(1)
	user, ok := userOf(r.Context())
	id, err := pathID(r)
	var body struct {
		Field   string `json:"field"`
		Value   string `json:"value"`
		Version int    `json:"version"`
	}
	if !ok || err != nil || !decode(w, r, &body) {
		s.http.mutationErrors.Add(1)
		if !ok || err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
		}
		return
	}
	valid := body.Field == "priority" && slices.Contains(fixture.Priorities, body.Value) ||
		body.Field == "status" && slices.Contains(fixture.Statuses, body.Value)
	if !valid {
		s.http.mutationErrors.Add(1)
		http.Error(w, "bad field", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	project, version, affected, status, err := s.applyIssue(ctx, user, id, body.Field, body.Value, body.Version)
	switch {
	case errors.Is(err, errConflict):
		s.http.conflicts.Add(1)
		http.Error(w, "version conflict", status)
		return
	case err != nil:
		s.http.mutationErrors.Add(1)
		if status == 0 {
			status = http.StatusInternalServerError
			slog.Error("mutate", "err", err)
		}
		http.Error(w, http.StatusText(status), status)
		return
	}
	seq := s.seq.Add(1)
	rows, err := s.rows(ctx, []int{id})
	if err != nil || len(rows) != 1 {
		s.http.mutationErrors.Add(1)
		http.Error(w, "read back", http.StatusInternalServerError)
		return
	}
	s.Delivery.IssuesChanged(ctx, IssueChange{Issue: id, Project: project, Version: version, Affected: affected, Origin: r.Header.Get(wire.SessionHeader)})
	writeJSON(w, http.StatusOK, map[string]string{"html": string(RenderRow(rows[0], seq, itoa(id)+":"+itoa(version)))})
}

var errConflict = errors.New("conflict")

func (s *Server) applyIssue(ctx context.Context, user, id int, field, value string, seen int) (project, version int, affected []int, status int, err error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, nil, 0, err
	}
	defer tx.Rollback()
	var old string
	err = tx.QueryRowContext(ctx, `SELECT i.project, i.version, i.status FROM issues i
		JOIN projects p ON p.id = i.project JOIN memberships m ON m.team = p.team
		WHERE i.id = ? AND m.member = ?`, id, user).Scan(&project, &version, &old)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, nil, http.StatusNotFound, err
	}
	if err != nil {
		return 0, 0, nil, 0, err
	}
	if version != seen {
		return 0, 0, nil, http.StatusConflict, errConflict
	}
	column := "priority"
	if field == "status" {
		column = "status"
	}
	if _, err = tx.ExecContext(ctx, `UPDATE issues SET `+column+` = ?, version = version + 1, updated_at = ? WHERE id = ?`,
		value, time.Now().Unix(), id); err != nil {
		return 0, 0, nil, 0, err
	}
	affected = []int{id}
	if field == "status" && fixture.Open(old) != fixture.Open(value) {
		blocked, err := blockedBy(ctx, tx, id)
		if err != nil {
			return 0, 0, nil, 0, err
		}
		affected = append(affected, blocked...)
	}
	if err = tx.Commit(); err != nil {
		return 0, 0, nil, 0, err
	}
	return project, version + 1, affected, 0, nil
}

// blockedBy lists the issues id blocks: their open-blocker count moves
// when id opens or closes.
func blockedBy(ctx context.Context, tx *sql.Tx, id int) ([]int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT blocked FROM issue_links WHERE blocker = ? ORDER BY blocked`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var b int
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ListedIssue is one row of the relational list query.
type ListedIssue struct {
	Row
	Blocks    []int `json:"blocks"`
	BlockedBy []int `json:"blocked_by"`
}

// listIssues is the permission-aware relational list: one project's
// issues under a named view, paginated after scope and filter, with
// blocks / blocked-by resolved for the page in one batched query.
func (s *Server) listIssues(w http.ResponseWriter, r *http.Request) {
	s.http.lists.Add(1)
	user, ok := userOf(r.Context())
	q := r.URL.Query()
	project := toInt(q.Get("project"))
	if !ok || project < 1 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	ctx, opts, err := s.viewOptions(r.Context(), q.Get("view"), project, user)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	list, err := s.issues.ListAll(scoped(ctx), opts)
	if err != nil {
		http.Error(w, "list", http.StatusInternalServerError)
		return
	}
	total, err := s.issues.CountAll(scoped(ctx), opts)
	if err != nil {
		http.Error(w, "count", http.StatusInternalServerError)
		return
	}
	out := make([]ListedIssue, len(list))
	for i, m := range list {
		out[i] = ListedIssue{Row: rowFromMap(m), Blocks: []int{}, BlockedBy: []int{}}
	}
	if err := s.resolveLinks(ctx, out); err != nil {
		http.Error(w, "links", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "issues": out})
}

// viewOptions turns a named view into list options. The blocked view is a
// subquery the read hook adds, so it travels in the context.
func (s *Server) viewOptions(ctx context.Context, view string, project, user int) (context.Context, framework.ListOptions, error) {
	where := "project = " + itoa(project)
	order := "id ASC"
	switch view {
	case "blocked":
		ctx = context.WithValue(ctx, blockedOnlyKey{}, true)
	case "priority":
		order = "priority DESC, id ASC"
	case "open":
		where += ` and status in ["todo", "doing"]`
	case "mine":
		where += " and assignee = " + itoa(user)
	}
	pred, err := dsl.ParsePredicate(where, s.fields)
	if err != nil {
		return ctx, framework.ListOptions{}, err
	}
	sorts, err := dsl.ParseSort(order, s.fields)
	if err != nil {
		return ctx, framework.ListOptions{}, err
	}
	return ctx, framework.ListOptions{Where: pred, Sorts: sorts, Limit: 25}, nil
}

// resolveLinks fills blocks, blocked-by and the open-blocker count of
// every row in one query.
func (s *Server) resolveLinks(ctx context.Context, out []ListedIssue) error {
	if len(out) == 0 {
		return nil
	}
	ids := make([]int, len(out))
	index := make(map[int]int, len(out))
	for i := range out {
		ids[i] = out[i].ID
		index[out[i].ID] = i
	}
	args := append(intArgs(ids), intArgs(ids)...)
	rows, err := s.DB.QueryContext(ctx, `SELECT l.blocker, l.blocked, b.status FROM issue_links l JOIN issues b ON b.id = l.blocker
		WHERE l.blocker IN (`+placeholders(len(ids))+`) OR l.blocked IN (`+placeholders(len(ids))+`) ORDER BY l.blocker, l.blocked`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var blocker, blocked int
		var st string
		if err := rows.Scan(&blocker, &blocked, &st); err != nil {
			return err
		}
		if i, ok := index[blocker]; ok {
			out[i].Blocks = append(out[i].Blocks, blocked)
		}
		if i, ok := index[blocked]; ok {
			out[i].BlockedBy = append(out[i].BlockedBy, blocker)
			out[i].Blocked += boolInt(fixture.Open(st))
		}
	}
	return rows.Err()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *Server) readDoc(w http.ResponseWriter, r *http.Request) {
	s.http.docReads.Add(1)
	id, err := pathID(r)
	if _, ok := userOf(r.Context()); !ok || err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	m, err := s.docs.GetOne(scoped(r.Context()), itoa(id), nil)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "title": toString(m["title"]), "body": toString(m["body"]), "revision": toInt(m["revision"])})
}

// writeDoc stores a whole snapshot when the writer saw the current
// revision.
func (s *Server) writeDoc(w http.ResponseWriter, r *http.Request) {
	s.http.mutations.Add(1)
	user, ok := userOf(r.Context())
	id, err := pathID(r)
	var body struct {
		Body     string `json:"body"`
		Revision int    `json:"revision"`
	}
	if !ok || err != nil || !decode(w, r, &body) {
		s.http.mutationErrors.Add(1)
		if !ok || err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
		}
		return
	}
	ctx := r.Context()
	res, err := s.DB.ExecContext(ctx, `UPDATE documents SET body = ?, revision = revision + 1
		WHERE id = ? AND revision = ? AND project IN (SELECT p.id FROM projects p JOIN memberships m ON m.team = p.team WHERE m.member = ?)`,
		body.Body, id, body.Revision, user)
	if err != nil {
		s.http.mutationErrors.Add(1)
		http.Error(w, "write", http.StatusInternalServerError)
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		s.http.conflicts.Add(1)
		http.Error(w, "revision conflict", http.StatusConflict)
		return
	}
	revision := body.Revision + 1
	s.Delivery.DocChanged(ctx, DocChange{Doc: id, Revision: revision, Origin: r.Header.Get(wire.SessionHeader)})
	writeJSON(w, http.StatusOK, map[string]int{"revision": revision})
}

func (s *Server) cursor(w http.ResponseWriter, r *http.Request) {
	s.http.cursorPosts.Add(1)
	user, ok := userOf(r.Context())
	var body struct {
		Doc int `json:"doc"`
		Pos int `json:"pos"`
		Seq int `json:"seq"`
	}
	if !ok || !decode(w, r, &body) {
		if !ok {
			http.Error(w, "bad request", http.StatusBadRequest)
		}
		return
	}
	err := s.Delivery.CursorMoved(r.Context(), CursorMove{Doc: body.Doc, User: user, Seq: body.Seq, Pos: body.Pos, Origin: r.Header.Get(wire.SessionHeader)})
	if errors.Is(err, ErrDenied) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "cursor", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// membership is a trusted admin edit, as a team owner's screen would make.
func (s *Server) membership(w http.ResponseWriter, r *http.Request) {
	s.http.membership.Add(1)
	var body struct {
		User   int  `json:"user"`
		Team   int  `json:"team"`
		Member bool `json:"member"`
	}
	if !decode(w, r, &body) {
		return
	}
	var err error
	if body.Member {
		_, err = s.DB.ExecContext(r.Context(), `INSERT OR IGNORE INTO memberships (team, member) VALUES (?, ?)`, body.Team, body.User)
	} else {
		_, err = s.DB.ExecContext(r.Context(), `DELETE FROM memberships WHERE team = ? AND member = ?`, body.Team, body.User)
	}
	if err != nil {
		http.Error(w, "membership", http.StatusInternalServerError)
		return
	}
	s.Delivery.MembershipChanged(r.Context(), MembershipChange{User: body.User, Team: body.Team, Member: body.Member})
	w.WriteHeader(http.StatusNoContent)
}

var pauseMetric = []metrics.Sample{{Name: "/sched/pauses/total/gc:seconds"}}

// Stats reads every counter the load generator diffs.
func (s *Server) Stats() wire.Stats {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	samples := slices.Clone(pauseMetric)
	metrics.Read(samples)
	var hist wire.Histogram
	if samples[0].Value.Kind() == metrics.KindFloat64Histogram {
		h := samples[0].Value.Float64Histogram()
		hist = wire.Histogram{Counts: slices.Clone(h.Counts), Buckets: slices.Clone(h.Buckets)}
		// JSON has no infinities; a pause is never negative or a day long.
		for i, b := range hist.Buckets {
			hist.Buckets[i] = min(max(b, 0), 86400)
		}
	}
	proc, _ := procstat.Self()
	h := &s.http
	return wire.Stats{
		Delivery: s.name, GOMAXPROCS: runtime.GOMAXPROCS(0), GOMEMLIMIT: debug.SetMemoryLimit(-1), NumCPU: runtime.NumCPU(),
		HeapAlloc: ms.HeapAlloc, HeapInuse: ms.HeapInuse, Sys: ms.Sys, TotalAlloc: ms.TotalAlloc, Mallocs: ms.Mallocs,
		NumGC: ms.NumGC, PauseTotalNs: ms.PauseTotalNs, Goroutines: runtime.NumGoroutine(), GCPauses: hist,
		DB: s.db.snapshot(), Push: s.Delivery.Stats(), Process: proc,
		HTTP: wire.HTTPStats{
			Mutations: h.mutations.Load(), MutationErrors: h.mutationErrors.Load(), Conflicts: h.conflicts.Load(),
			Lists: h.lists.Load(), DocReads: h.docReads.Load(), CursorPosts: h.cursorPosts.Load(),
			Pages: h.pages.Load(), MembershipEdits: h.membership.Load(),
			LiveSyncs: h.liveSyncs.Load(), LiveSyncBytes: h.liveSyncBytes.Load(), LiveSyncNanos: h.liveSyncNanos.Load(), LiveMutations: h.liveMutations.Load(),
		},
	}
}

func (s *Server) statsHandler(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.Stats())
}

// PID is reported so the load generator can sample this process.
func PID() int { return os.Getpid() }
