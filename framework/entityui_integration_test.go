package framework

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/openapi"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func notesPublicCfg(table string) entity.EntityConfig {
	return entity.EntityConfig{Table: table, Fields: []schema.Field{reqStr("title")}, Exposure: pubExp()}.WithTimestamps(false)
}

func entityUIBootApp(t *testing.T, db *sql.DB) *App {
	t.Helper()
	a := entityUIAuditApp(t, db, "notes", false)
	a.EntityUI(entityui.Extensions{})
	return a
}

func versionedNotesUIApp(t *testing.T, versions ...string) *App {
	t.Helper()
	db := memDB(t)
	a := newSQLApp(t, db, WithoutDefaultMiddleware())
	for _, v := range versions {
		if v == "" {
			a.Entity("notes", notesPublicCfg("notes"))
		} else {
			a.GroupEntity(a.Group(v), "notes", notesPublicCfg("notes"))
		}
	}
	mustAutoMigrate(t, db, a)
	a.EntityUI(entityui.Extensions{})
	return a
}

func mustBulkStore(t *testing.T, db *sql.DB) *sqlBulkStore {
	t.Helper()
	s, err := newSQLBulkStore(context.Background(), db)
	must(t, err)
	return s
}

func claimLease(t *testing.T, s *sqlBulkStore, id, runner string, now, until time.Time) bool {
	t.Helper()
	ok, err := s.Claim(context.Background(), id, runner, now, until)
	must(t, err)
	return ok
}

func openAPIPaths(t *testing.T, a *App) map[string]map[string]any {
	t.Helper()
	p, ok := openapi.EntityOpenAPIWithBulk(a.Registry, "t", "1", a.entityCRUDEnabled, a.entityUIMounted, a.apiPrefix()).Build()["paths"].(map[string]map[string]any)
	wantTruef(t, ok, "spec paths are %T", p)
	return p
}

func mustTrail(t *testing.T, a *App, ctx context.Context, ent, id string, limit int) []entityui.AuditEntry {
	t.Helper()
	reader := entityUIHost{a: a}.Audit()
	wantFalse(t, reader == nil, "no AuditReader")
	got, err := reader.Trail(ctx, ent, id, limit)
	mustf(t, err, "Trail")
	return got
}

func putAuditRows(t *testing.T, db *sql.DB, ent, recID string, t0 time.Time, ops ...string) {
	t.Helper()
	for i, op := range ops {
		putAuditRow(t, db, fmt.Sprintf("aud_%d", i), ent, op, recID, t0.Add(time.Duration(i)*time.Minute))
	}
}

func TestBulkResumeOnlyExpiredLeases(t *testing.T) {
	db, ctx := openTestDB(t, DialectSQLite), context.Background()
	store, now := mustBulkStore(t, db), time.Now().UTC()
	for _, s := range []struct {
		id      string
		until   any
		created time.Time
		status  string
	}{
		{"abandoned", now.Add(-2 * time.Minute), now.Add(-10 * time.Minute), entityui.BulkQueued},
		{"live", now.Add(time.Minute), now.Add(-10 * time.Minute), entityui.BulkQueued},
		{"recent-expiry", now.Add(-30 * time.Second), now.Add(-10 * time.Minute), entityui.BulkQueued},
		{"never-started", nil, now.Add(-10 * time.Minute), entityui.BulkQueued},
		{"young", now.Add(-2 * time.Minute), now, entityui.BulkQueued},
		{"finished", now.Add(-2 * time.Minute), now.Add(-10 * time.Minute), entityui.BulkDone},
	} {
		must(t, err2(store.Create(ctx, bulkStoreJob(s.id, s.id, 1), []string{"row"})))
		must(t, err2(db.Exec(`UPDATE gofastr_bulk_jobs SET enqueued = 1, lease_until = ?, created_at = ?, status = ? WHERE id = ?`, s.until, s.created, s.status, s.id)))
	}
	jobs, err := store.Unenqueued(ctx, now.Add(-time.Minute))
	must(t, err)
	ids := make([]string, len(jobs))
	for i, j := range jobs {
		ids[i] = j.ID
	}
	wantTruef(t, slices.Equal(ids, []string{"abandoned"}), "resume candidates=%v, want only abandoned", ids)
}

// recordingJobs is a JobRunner that records what it was handed.
type recordingJobs struct{ got []string }

func (r *recordingJobs) Enqueue(_ context.Context, job entityui.BulkJob) error {
	r.got = append(r.got, job.ID)
	return nil
}

func (r *recordingJobs) Principal(ctx context.Context, _ entityui.BulkJob) (context.Context, error) {
	return ctx, nil
}

// App start hands the runner the job a crash left unenqueued and drops
// a finished job past the retention window.
func TestEntityUIStartResumesAndPrunes(t *testing.T) {
	db, ctx := memDB(t), context.Background()
	s := mustBulkStore(t, db)
	for _, j := range []entityui.BulkJob{bulkStoreJob("orphan", "k1", 1), bulkStoreJob("old", "k2", 1)} {
		must(t, err2(s.Create(ctx, j, []string{"a"})))
	}
	long := time.Now().Add(-entityui.BulkRetention - time.Hour).UTC()
	wantTrue(t, claimLease(t, s, "old", "r1", long, long.Add(time.Minute)), "claim old")
	must(t, s.Finish(ctx, "old", "r1", entityui.BulkDone, long))
	must(t, err2(db.Exec(`UPDATE `+query.QuoteIdent(bulkJobsTable)+` SET created_at = $1`, long)))
	a, runner := entityUIAuditApp(t, db, "notes", false), &recordingJobs{}
	a.EntityUI(entityui.Extensions{Jobs: runner})
	must(t, a.runStartHooks())
	wantTruef(t, slices.Equal(runner.got, []string{"orphan"}), "start enqueued %v, want [orphan]", runner.got)
	wantErr(t, err2(s.Job(ctx, "old")), "start kept the finished job past retention")
	j, err := s.Job(ctx, "orphan")
	must(t, err)
	wantEq(t, j.Status, entityui.BulkQueued)
}

// EntityUI mounts the bulk bar's route beside the entity's write routes:
// a delete posted to /api/notes/_bulk removes the row and writes the
// run's summary row to the audit log under WithAuditLog's actor.
func TestEntityUIBulkRouteAudits(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		a := entityUIBootApp(t, db)
		id := createNote(t, a, "notes", context.Background(), map[string]any{"title": "first"})
		wantStatus(t, serveReq(t, a.Router(), http.MethodPost, a.entityMountPath("notes")+"/_bulk", `{"action":"delete","scope":"selected","ids":"`+id+`"}`, withJSON()), http.StatusOK)
		wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM notes`), 0)
		var actor, diff string
		mustf(t, db.QueryRow(`SELECT actor_id, diff FROM audit_log WHERE op = 'bulk'`).Scan(&actor, &diff), "bulk audit row")
		wantEq(t, actor, "alice")
		wantContains(t, diff, `"done":1`)
	})
}

// The export route serves the list's rows as CSV, beside /{id} rather
// than read as an id.
func TestEntityUIExportRoute(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		a := entityUIBootApp(t, db)
		createNote(t, a, "notes", context.Background(), map[string]any{"title": "first"})
		rec := serveReq(t, a.Router(), http.MethodGet, a.entityMountPath("notes")+"/_export.csv", nil)
		wantStatus(t, rec, http.StatusOK)
		wantTruef(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv"), "Content-Type = %q", rec.Header().Get("Content-Type"))
		wantContains(t, rec.Body.String(), "first")
	})
}

// An entity registered after EntityUI still gets its bulk and export
// routes: the screens draw the bar for it, so the routes must answer.
func TestEntityUILateEntityGetsRoutes(t *testing.T) {
	db := memDB(t)
	a := entityUIBootApp(t, db)
	a.Entity("memos", notesPublicCfg("memos"))
	mustAutoMigrate(t, db, a)
	wantStatus(t, serveReq(t, a.Router(), http.MethodGet, a.entityMountPath("memos")+"/_export.csv", nil), http.StatusOK)
}

// A second EntityUI on one app panics instead of mounting the routes
// twice.
func TestEntityUISecondCallPanics(t *testing.T) {
	a := entityUIBootApp(t, memDB(t))
	mustPanicContains(t, "already called", func() { a.EntityUI(entityui.Extensions{}) })
}

// The bulk answer is JSON the bar's form reads.
func TestEntityUIBulkRouteRefusalIsJSON(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		a := entityUIBootApp(t, db)
		rec := serveReq(t, a.Router(), http.MethodPost, a.entityMountPath("notes")+"/_bulk", `{"action":"nope","scope":"page"}`, withJSON())
		wantStatus(t, rec, http.StatusForbidden)
		out := decodeJSON[struct {
			Success bool   `json:"success"`
			Code    int    `json:"code"`
			Error   string `json:"error"`
			Reason  string `json:"reason"`
		}](t, rec)
		wantFalsef(t, out.Success || out.Code != http.StatusForbidden || out.Error == "" || out.Reason == "", "unknown action = %+v", out)
	})
}

// A grouped entity's bulk and export routes mount inside its group, behind
// the group's middleware, and its screens post to the group's path. A
// route beside /api/<table> would skip a guard only the group carries.
func TestEntityUIGroupedRoutesKeepGroupGuard(t *testing.T) {
	db := memDB(t)
	a := newSQLApp(t, db, WithoutDefaultMiddleware())
	g := a.Group("/v1")
	g.Use(func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "group guard", http.StatusTeapot) })
	})
	a.GroupEntity(g, "notes", notesPublicCfg("notes"))
	mustAutoMigrate(t, db, a)
	a.EntityUI(entityui.Extensions{})
	ent, err := a.Registry.Get("notes")
	must(t, err)
	base, ok := (entityUIHost{a: a}).APIPath(ent)
	wantTruef(t, ok && base == "/v1/notes", "APIPath = %q, %v; want /v1/notes", base, ok)
	for _, tc := range [][2]string{{http.MethodPost, "/v1/notes/_bulk"}, {http.MethodGet, "/v1/notes/_export.csv"}} {
		checkStatus(t, serveReq(t, a.Router(), tc[0], tc[1], `{}`), http.StatusTeapot)
	}
	wantNoBulkRoutes(t, a, a.entityMountPath("notes"))
}

// The OpenAPI document lists the bulk and export routes once EntityUI
// mounted them, and not before.
func TestEntityUIRoutesInOpenAPI(t *testing.T) {
	a := entityUIAuditApp(t, memDB(t), "notes", false)
	base := a.entityMountPath("notes")
	p := openAPIPaths(t, a)
	wantFalsef(t, p[base] == nil || p[base+"/_bulk"] != nil || p[base+"/_export.csv"] != nil, "before EntityUI spec should hold %s only: %v", base, p)
	a.EntityUI(entityui.Extensions{})
	p = openAPIPaths(t, a)
	checkTruef(t, p[base+"/_bulk"]["post"] != nil, "missing POST %s/_bulk", base)
	checkTruef(t, p[base+"/_export.csv"]["get"] != nil, "missing GET %s/_export.csv", base)
}

// The EntityUI routes beside a CRUD mount name the mount's resource, so
// a scope gate reads the table from the route, not from the path.
func TestEntityUIRoutesNameTheirResource(t *testing.T) {
	a := entityUIBootApp(t, memDB(t))
	got := map[string]string{}
	a.Use(func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got[r.URL.Path], _ = router.RouteResource(r.Context())
			w.WriteHeader(http.StatusNoContent)
		})
	})
	base := a.entityMountPath("notes")
	for _, rt := range [][2]string{{http.MethodPost, base + "/_bulk"}, {http.MethodGet, base + "/_export.csv"}, {http.MethodPost, base + "/_pick"}, {http.MethodPost, base + "/_batch"}} {
		serveReq(t, a.Router(), rt[0], rt[1], nil)
		checkEq(t, got[rt[1]], "notes", rt[0]+" "+rt[1])
	}
}

func bulkStoreJob(id, key string, count int) entityui.BulkJob {
	return entityui.BulkJob{ID: id, Entity: "notes", Action: "delete", Count: count, Creator: "u1", FilterHash: "h", Key: key}
}

// claimed creates a store, writes job with ids, and takes its lease for
// runner "r1".
func claimed(t *testing.T, db *sql.DB, job entityui.BulkJob, ids []string) (*sqlBulkStore, time.Time) {
	t.Helper()
	ctx, s := context.Background(), mustBulkStore(t, db)
	must(t, err2(s.Create(ctx, job, ids)))
	now := time.Now()
	wantTrue(t, claimLease(t, s, job.ID, "r1", now, now.Add(time.Minute)), "first claim")
	return s, now
}

// The snapshot store keeps a job and its ids, hands back the unsettled
// ids in confirm order, keeps an id's first outcome, and on finish keeps
// the tally on the job and drops the ids.
func TestSQLBulkStoreRoundTrip(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ctx, ids := context.Background(), make([]string, bulkInsertBatch+3)
		for i := range ids {
			ids[i] = "r" + string(rune('a'+i%26)) + strings.Repeat("x", i/26)
		}
		s, _ := claimed(t, db, bulkStoreJob("j1", "k1", len(ids)), ids)
		mustf(t, err2(newSQLBulkStore(ctx, db)), "second ensure")
		got, err := s.Job(ctx, "j1")
		wantTruef(t, err == nil && got.Status == entityui.BulkQueued && got.Creator == "u1" && got.Count == len(ids) && got.Key == "k1", "job = %+v, %v", got, err)
		first, err := s.Pending(ctx, "j1", 2)
		wantTruef(t, err == nil && slices.Equal(first, ids[:2]), "pending = %v, %v; want %v", first, err, ids[:2])
		must(t, s.Settle(ctx, "j1", "r1", map[string]string{ids[0]: entityui.BulkRowDone, ids[1]: entityui.BulkRowSkipped}))
		must(t, s.Settle(ctx, "j1", "r1", map[string]string{ids[0]: entityui.BulkRowFailed}))
		tally, err := s.Tally(ctx, "j1")
		wantTruef(t, err == nil && len(tally) == 2 && tally[entityui.BulkRowDone] == 1 && tally[entityui.BulkRowSkipped] == 1, "tally = %v, %v", tally, err)
		rest, err := s.Pending(ctx, "j1", len(ids))
		wantTruef(t, err == nil && len(rest) == len(ids)-2 && rest[0] == ids[2], "pending after settle = %d ids, %v", len(rest), err)
		wantErr(t, s.Settle(ctx, "j1", "r1", map[string]string{ids[2]: "maybe"}), "unknown outcome settled")
		wantErr(t, s.Finish(ctx, "j1", "r1", "paused", time.Now()), "unknown status written")
		wantErr(t, s.Finish(ctx, "j1", "r1", entityui.BulkQueued, time.Now()), "Finish wrote queued")
		must(t, s.Finish(ctx, "j1", "r1", entityui.BulkDone, time.Now()))
		got, err = s.Job(ctx, "j1")
		wantTruef(t, err == nil && got.Status == entityui.BulkDone && got.Done == 1 && got.Skipped == 1 && got.Failed == 0, "finished job = %+v, %v", got, err)
		wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM `+bulkItemsTable+` WHERE job_id = 'j1'`), 0)
		wantErrIs(t, err2(s.Job(ctx, "nope")), errBulkJobUnknown)
		wantErrIs(t, s.Finish(ctx, "nope", "r1", entityui.BulkDone, time.Now()), errBulkJobUnknown)
		wantErrIs(t, s.Enqueued(ctx, "nope"), errBulkJobUnknown)
	})
}

// One runner holds a job at a time. A second runner is refused while the
// lease is live, takes it once it runs out, and the first runner can then
// neither settle nor finish. A finished job cannot be claimed.
func TestSQLBulkStoreLeaseFencesWriters(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ctx := context.Background()
		s, now := claimed(t, db, bulkStoreJob("j1", "k1", 2), []string{"a", "b"})
		wantFalse(t, claimLease(t, s, "j1", "r2", now.Add(30*time.Second), now.Add(time.Hour)), "SECURITY: second runner took live lease")
		wantTrue(t, claimLease(t, s, "j1", "r1", now.Add(30*time.Second), now.Add(2*time.Minute)), "holder could not renew")
		wantErrIs(t, s.Settle(ctx, "j1", "r2", map[string]string{"a": entityui.BulkRowDone}), entityui.ErrBulkLeaseLost)
		later := now.Add(2 * time.Minute) // exactly the renewed lease's expiry
		wantTrue(t, claimLease(t, s, "j1", "r2", later, later.Add(time.Minute)), "expired lease not taken over")
		wantErrIs(t, s.Settle(ctx, "j1", "r1", map[string]string{"a": entityui.BulkRowDone}), entityui.ErrBulkLeaseLost)
		wantErrIs(t, s.Finish(ctx, "j1", "r1", entityui.BulkDone, later), entityui.ErrBulkLeaseLost)
		tally, _ := s.Tally(ctx, "j1")
		wantEq(t, len(tally), 0, "SECURITY: refused settles wrote tally")
		must(t, s.Finish(ctx, "j1", "r2", entityui.BulkDone, later))
		wantFalse(t, claimLease(t, s, "j1", "r3", later.Add(time.Hour), later.Add(2*time.Hour)), "finished job was claimed")
		ok, err := s.Claim(ctx, "j1", "", later, later)
		wantTrue(t, err != nil && !ok, "claim with no runner token was accepted")
	})
}

// A run key holds one queued job: creating it again answers the queued
// job and writes nothing; once that job finishes, the key is free.
func TestSQLBulkStoreRunKeyOneQueued(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ctx := context.Background()
		s, now := claimed(t, db, bulkStoreJob("j1", "same", 1), []string{"a"})
		got, err := s.Create(ctx, bulkStoreJob("j2", "same", 1), []string{"a"})
		wantTruef(t, err == nil && got.ID == "j1", "second create = %+v, %v; want j1", got, err)
		wantErrIs(t, err2(s.Job(ctx, "j2")), errBulkJobUnknown)
		wantErr(t, err2(s.Create(ctx, bulkStoreJob("j3", "", 1), []string{"a"})), "job with no run key created")
		must(t, s.Finish(ctx, "j1", "r1", entityui.BulkDone, now))
		got, err = s.Create(ctx, bulkStoreJob("j4", "same", 1), []string{"a"})
		wantTruef(t, err == nil && got.ID == "j4", "create after finish = %+v, %v; want j4", got, err)
	})
}

// Unenqueued lists the queued jobs no Enqueued call marked, created
// before the cutoff; Prune drops finished jobs past it and keeps the rest.
func TestSQLBulkStoreResumeAndPrune(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ctx := context.Background()
		s, now := claimed(t, db, bulkStoreJob("done", "k1", 1), []string{"a"})
		must(t, s.Finish(ctx, "done", "r1", entityui.BulkDone, now))
		for _, j := range []entityui.BulkJob{bulkStoreJob("orphan", "k2", 1), bulkStoreJob("handed", "k3", 1)} {
			must(t, err2(s.Create(ctx, j, []string{"a"})))
		}
		must(t, s.Enqueued(ctx, "handed"))
		cut := time.Now().Add(time.Minute)
		jobs, err := s.Unenqueued(ctx, cut)
		wantTruef(t, err == nil && len(jobs) == 1 && jobs[0].ID == "orphan", "Unenqueued = %+v, %v", jobs, err)
		early, _ := s.Unenqueued(ctx, now.Add(-time.Hour))
		wantEq(t, len(early), 0)
		n, err := s.Prune(ctx, now.Add(-time.Second))
		wantTruef(t, err == nil && n == 0, "Prune before finish = %d, %v", n, err)
		n, err = s.Prune(ctx, cut)
		wantTruef(t, err == nil && n == 1, "Prune = %d, %v", n, err)
		for _, id := range []string{"orphan", "handed"} {
			mustf(t, err2(s.Job(ctx, id)), "Prune dropped queued job %s", id)
		}
	})
}

// Create is all or nothing: a reused job id or a repeated record id
// leaves no partial job behind. Pending with no room returns nothing.
func TestSQLBulkStoreCreateRollsBack(t *testing.T) {
	db, ctx := memDB(t), context.Background()
	s := mustBulkStore(t, db)
	must(t, err2(s.Create(ctx, bulkStoreJob("j1", "k1", 1), []string{"a"})))
	wantErr(t, err2(s.Create(ctx, bulkStoreJob("j1", "k9", 1), []string{"b"})), "reused job id created")
	wantErr(t, err2(s.Create(ctx, bulkStoreJob("j2", "k2", 2), []string{"a", "a"})), "duplicate record id created")
	wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM `+bulkJobsTable+` WHERE id = 'j2'`), 0)
	got, err := s.Pending(ctx, "j1", 0)
	wantTruef(t, err == nil && got == nil, "Pending limit 0 = %v, %v", got, err)
}

// Every store call reports a database it cannot reach rather than
// answering as if the job were empty, settled or free.
func TestSQLBulkStoreReportsDBErrors(t *testing.T) {
	db, ctx := memDB(t), context.Background()
	s, now := mustBulkStore(t, db), time.Now()
	_ = db.Close()
	for _, err := range []error{
		err2(s.Create(ctx, bulkStoreJob("j1", "k1", 1), []string{"a"})),
		err2(s.Claim(ctx, "j1", "r1", now, now)),
		err2(s.Pending(ctx, "j1", 10)),
		s.Settle(ctx, "j1", "r1", map[string]string{"a": entityui.BulkRowDone}),
		s.Finish(ctx, "j1", "r1", entityui.BulkDone, now),
		s.Enqueued(ctx, "j1"),
		err2(s.Unenqueued(ctx, now)),
		err2(s.Prune(ctx, now)),
		err2(newSQLBulkStore(ctx, db)),
	} {
		checkErr(t, err, "store call on closed database succeeded")
	}
}

func checkUIEndpointRefusal(t *testing.T, ep entity.Endpoint, reg func(*App, entity.EntityConfig) error) {
	t.Helper()
	base := entity.EntityConfig{Fields: strFields("title")}
	withEP := base
	withEP.Endpoints = []entity.Endpoint{ep}
	// UI registered first: entity registration refused cleanly, then succeeds without colliding endpoint.
	a1 := sqlTestApp(t, memDB(t), "clean", base)
	a1.EntityUI(entityui.Extensions{})
	before1 := len(a1.router.Routes())
	wantErrContains(t, reg(a1, withEP), "EntityUI")
	wantErr(t, err2(a1.Registry.Get("notes")), "refused entity published")
	wantEq(t, len(a1.router.Routes()), before1, "refused entity left routes published")
	mustf(t, reg(a1, base), "corrected registration failed")
	// Entity registered first: EntityUI panics and leaves app.entityUI and routes untouched.
	a2 := sqlTestApp(t, memDB(t), "clean", base)
	must(t, reg(a2, withEP))
	before2 := len(a2.router.Routes())
	mustPanic(t, func() { a2.EntityUI(entityui.Extensions{}) })
	wantTrue(t, a2.entityUI == nil && len(a2.router.Routes()) == before2, "refused EntityUI left pointer or routes published")
}

func TestUIEndpointRefusalIsAtomic(t *testing.T) {
	groupReg := func(a *App, c entity.EntityConfig) (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("%v", r)
			}
		}()
		a.GroupEntity(a.Group("/v1"), "notes", c)
		return nil
	}
	regs := map[string]func(*App, entity.EntityConfig) error{
		"root":  func(a *App, c entity.EntityConfig) error { return a.TryEntity("notes", c) },
		"group": groupReg,
	}
	for _, ep := range []entity.Endpoint{
		{Method: "POST", Path: "_bulk", Handler: http.HandlerFunc(noContent)},
		{Method: "GET", Path: "_export.csv", Handler: http.HandlerFunc(noContent)},
		{Method: "POST", Path: "_pick", Handler: http.HandlerFunc(noContent)},
	} {
		for name, fn := range regs {
			t.Run(ep.Path+"/"+name, func(t *testing.T) { checkUIEndpointRefusal(t, ep, fn) })
		}
	}
}

func TestUIPageCollisionIsAtomic(t *testing.T) {
	a := newSQLApp(t, memDB(t), WithoutDefaultMiddleware())
	a.EntityUI(entityui.Extensions{})
	a.Router().Post("/notes/_bulk", http.HandlerFunc(noContent))
	before := len(a.router.Routes())
	wantErr(t, a.TryEntity("notes", entity.EntityConfig{Fields: strFields("title")}))
	wantEq(t, len(a.router.Routes()), before)
	wantErr(t, err2(a.Registry.Get("notes")), "page collision published the entity")
}

func TestUIUnownedVersionKeepsEndpoint(t *testing.T) {
	a, cfg := newSQLApp(t, memDB(t), WithoutDefaultMiddleware()), entity.EntityConfig{Fields: strFields("title")}
	a.EntityUI(entityui.Extensions{})
	a.GroupEntity(a.Group("/v1"), "notes", cfg)
	cfg.Endpoints = []entity.Endpoint{{Method: "POST", Path: "_bulk", Handler: http.HandlerFunc(noContent)}}
	a.GroupEntity(a.Group("/v2"), "notes", cfg)
	must(t, err2(a.Registry.GetVersioned("notes", "/v2")))
}

func memDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	must(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// Queued runs keep their selection in the database, so Jobs on an app
// with none is a boot error, not a 500 on the first big selection.
func TestEntityUIJobsNeedDatabase(t *testing.T) {
	mustPanicContains(t, "needs a database", func() { NewApp(WithoutDefaultMiddleware()).EntityUI(entityui.Extensions{Jobs: &recordingJobs{}}) })
}

// With Jobs, EntityUI creates the snapshot tables; without, it creates
// none and the host offers no store.
func TestEntityUIJobsCreateSnapshotTables(t *testing.T) {
	db := memDB(t)
	a := entityUIAuditApp(t, db, "notes", false)
	wantTrue(t, (entityUIHost{a: a}).BulkStore() == nil, "a host with no store offered one")
	a.EntityUI(entityui.Extensions{Jobs: &recordingJobs{}})
	for _, table := range []string{bulkJobsTable, bulkItemsTable} {
		_ = queryInt(t, db, `SELECT COUNT(*) FROM `+table)
	}
}

// A bad extension name is a boot panic that names the framework call.
func TestEntityUIBadExtensionPanics(t *testing.T) {
	a := entityUIAuditApp(t, memDB(t), "notes", false)
	msg := fmt.Sprint(mustPanic(t, func() { a.EntityUI(entityui.Extensions{Entities: map[string]entityui.Extension{"ghost": {}}}) }))
	wantContains(t, msg, "framework: EntityUI")
	wantContains(t, msg, "ghost")
}

// An entity with CRUD turned off has no write routes, so EntityUI mounts
// no bulk or export route for it.
func TestEntityUISkipsEntityWithoutCRUD(t *testing.T) {
	a := sqlTestApp(t, memDB(t), "logs", entity.EntityConfig{Table: "logs", Fields: strFields("line"), Exposure: &entity.ExposureConfig{Public: true, CRUD: new(false)}}.WithTimestamps(false))
	a.EntityUI(entityui.Extensions{})
	logs, err := a.Registry.Get("logs")
	must(t, err)
	wantFalse(t, a.entityUIMounted(logs), "entityUIMounted reports a CRUD-off entity")
	wantNeq(t, serveReq(t, a.Router(), http.MethodGet, "/api/logs/_export.csv", nil).Code, http.StatusOK)
}

// A view mounts read routes only, so it gets no bulk or export route.
func TestEntityUISkipsReadOnlyView(t *testing.T) {
	a := newSQLApp(t, memDB(t), WithoutDefaultMiddleware())
	a.View(migrate.View{Name: "events_view", Select: "SELECT 'a' AS id", Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}}})
	a.EntityUI(entityui.Extensions{})
	view, err := a.Registry.Get("events_view")
	must(t, err)
	wantFalse(t, a.entityUIMounted(view), "entityUIMounted reports a read-only view")
	wantNeq(t, serveReq(t, a.Router(), http.MethodGet, "/api/events_view/_export.csv", nil).Code, http.StatusOK)
}

// With no audit log the host reads no trail and writes no bulk row.
func TestEntityUIHostWithoutAuditLog(t *testing.T) {
	h := entityUIHost{a: newSQLApp(t, memDB(t), WithoutDefaultMiddleware())}
	wantTrue(t, h.Audit() == nil, "an app with no audit log exposed an AuditReader")
	mustf(t, h.AuditEvent(context.Background(), "notes", "bulk", "", map[string]any{"done": 1}), "AuditEvent with no audit log")
}

// The trail refuses an unsafe table name, clamps a limit outside 1..200,
// and reports a diff it cannot parse instead of dropping it.
func TestAuditTrailEdges(t *testing.T) {
	db, ctx := memDB(t), context.Background()
	a := entityUIAuditApp(t, db, "notes", false)
	id := createNote(t, a, "notes", ctx, map[string]any{"title": "first"})
	wantErr(t, err2((auditTrail{db: db, table: "audit log; --"}).Trail(ctx, "notes", id, 10)), "unsafe audit table queried")
	wantEq(t, len(mustTrail(t, a, ctx, "notes", id, 0)), 1)
	must(t, err2(db.Exec(`UPDATE audit_log SET diff = 'not json' WHERE record_id = $1`, id)))
	wantErrContains(t, err2(entityUIHost{a: a}.Audit().Trail(ctx, "notes", id, 10)), "diff")
}

// TestAuditTrailKeepsBigIntegers: a diff number past 2^53 reaches the
// record's activity with its stored digits, not a rounded float64.
func TestAuditTrailKeepsBigIntegers(t *testing.T) {
	db, ctx := memDB(t), context.Background()
	a := entityUIAuditApp(t, db, "notes", false)
	id := createNote(t, a, "notes", ctx, map[string]any{"title": "first"})
	must(t, err2(db.Exec(`UPDATE audit_log SET diff = $1 WHERE record_id = $2`, `{"old":{"n":9007199254740993},"new":{"n":3}}`, id)))
	got := mustTrail(t, a, ctx, "notes", id, 10)
	wantEq(t, len(got), 1)
	wantEq(t, string(mustMarshalJSON(t, map[string]any{"old": got[0].Before, "new": got[0].After})), `{"new":{"n":3},"old":{"n":9007199254740993}}`)
}

// AppendAuditEvent writes to audit_log when no table is named, and
// refuses a detail map it cannot encode instead of writing a NULL diff.
func TestAppendAuditEventDefaultsAndRefusals(t *testing.T) {
	db, ctx := memDB(t), context.Background()
	must(t, EnsureAuditTable(db, "audit_log"))
	mustf(t, AppendAuditEvent(ctx, db, "", "notes", "bulk", "", "alice", map[string]any{"done": 1}), "default table")
	wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM audit_log WHERE op = 'bulk'`), 1)
	wantErrContains(t, AppendAuditEvent(ctx, db, "", "notes", "bulk", "", "alice", map[string]any{"bad": make(chan int)}), "marshal diff")
}

// putAuditRow writes one audit row at a fixed time, as the hooks would.
func putAuditRow(t *testing.T, db *sql.DB, id, ent, op, recordID string, at time.Time) {
	t.Helper()
	must(t, err2(db.Exec(`INSERT INTO audit_log (id, entity, op, record_id, created_at) VALUES ($1, $2, $3, $4, $5)`, id, ent, op, recordID, at.UTC())))
}

// A key reused after the first record's hard delete starts a new
// trail: the Activity tab does not show the earlier record's rows.
// The bound is the last end a later row follows, so a deleted key
// still reads its own last life.
func TestAuditTrailStartsAfterDelete(t *testing.T) {
	db, ctx := memDB(t), context.Background()
	a, t0 := entityUIAuditApp(t, db, "notes", false), time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	putAuditRows(t, db, "notes", "x", t0, "create", "update", "delete", "create", "update")
	got := mustTrail(t, a, ctx, "notes", "x", 10)
	wantTruef(t, len(got) == 2 && got[0].Operation == "update" && got[1].Operation == "create", "trail = %+v", got)
	// Once the second record is deleted too, its own life stays readable.
	putAuditRow(t, db, "aud_5", "notes", "delete", "x", t0.Add(5*time.Minute))
	got = mustTrail(t, a, ctx, "notes", "x", 10)
	wantTruef(t, len(got) == 3 && got[0].Operation == "delete" && got[2].Operation == "create", "trail after 2nd delete = %+v", got)
}

// On a soft-delete entity a delete is undone by restore, so the trail
// keeps the rows before it; a purge ends the record.
func TestAuditTrailSoftDeleteKeepsHistory(t *testing.T) {
	db, ctx := memDB(t), context.Background()
	cfg := notesPublicCfg("notes")
	cfg.Scope = &entity.ScopeConfig{SoftDelete: true}
	a := sqlTestApp(t, db, "notes", cfg)
	mustAutoMigrate(t, db, a)
	a.WithAuditLog(AuditConfig{})
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	putAuditRows(t, db, "notes", "x", t0, "create", "delete", "restore", "update")
	wantEq(t, len(mustTrail(t, a, ctx, "notes", "x", 10)), 4)
	putAuditRow(t, db, "aud_p", "notes", "purge", "x", t0.Add(10*time.Minute))
	putAuditRow(t, db, "aud_c", "notes", "create", "x", t0.Add(11*time.Minute))
	got := mustTrail(t, a, ctx, "notes", "x", 10)
	wantTruef(t, len(got) == 1 && got[0].Operation == "create", "trail after purge = %+v", got)
}

type paramScreen struct{ isAgenticScreen }

func (*paramScreen) SetParams(map[string]string) {}

// The entityui host answers HasScreen from the mounted uihost's screen
// router, so a list can warn when its row links lead nowhere (#503).
func TestEntityUIHostHasScreen(t *testing.T) {
	a := NewApp(WithoutDefaultMiddleware())
	_, known := (entityUIHost{a: a}).HasScreen("/orders/1")
	wantFalse(t, known, "no UI host mounted: HasScreen must answer unknown")
	site := app.NewApp("screens")
	site.RegisterScreen(app.NewScreen("/orders", &isAgenticScreen{}), nil)
	site.RegisterScreen(app.NewScreen("/orders/:id", &paramScreen{}), nil)
	a.Mount(uihost.New(site))
	for _, tc := range []struct {
		path string
		want bool
	}{{"/orders/42", true}, {"/issues/42", false}} {
		has, known := (entityUIHost{a: a}).HasScreen(tc.path)
		checkTruef(t, known && has == tc.want, "HasScreen(%s) = %v, %v", tc.path, has, known)
	}
}

// Both halves of the bridge must keep the method set entityui looks for:
// a renamed method compiles fine and silently turns the warning off.
var (
	_ entityui.ScreenHost = entityUIHost{}
	_ entityui.ScreenHost = (*uihost.UIHost)(nil)
)

// entityUIAuditApp boots one App with audit on and the entity's CRUD
// handlers mounted the way a host mounts them.
func entityUIAuditApp(t *testing.T, db *sql.DB, name string, multiTenant bool) *App {
	t.Helper()
	cfg := notesPublicCfg(name)
	if multiTenant {
		cfg.Scope = &entity.ScopeConfig{MultiTenant: true}
	}
	a := newSQLApp(t, db, WithoutDefaultMiddleware())
	a.Entity(name, cfg)
	mustAutoMigrate(t, db, a)
	a.WithAuditLog(AuditConfig{Actor: func(_ context.Context) string { return "alice" }})
	return a
}

// createNote writes one row through the entity's CRUD handler,
// in-process: the same create path the REST route drives, audit hooks
// included. Returns the new id.
func createNote(t *testing.T, a *App, name string, ctx context.Context, body map[string]any) string {
	t.Helper()
	h, err := a.CrudHandler(name)
	mustf(t, err, "crud handler")
	row, err := h.CreateOne(ctx, body)
	mustf(t, err, "create %s", name)
	s, _ := row["id"].(string)
	return s
}

// updateNote rewrites the row through the same handler's update path.
func updateNote(t *testing.T, a *App, name, id string, ctx context.Context, body map[string]any) {
	t.Helper()
	h, err := a.CrudHandler(name)
	mustf(t, err, "crud handler")
	mustf(t, err2(h.UpdateOne(ctx, id, body)), "update %s %s", name, id)
}

// TestEntityUIAuditTrail: creating and updating a record through the
// CRUD handler leaves audit rows the entityui Host's Audit().Trail
// reads back — newest first, with the actor, the operation and the
// before/after diff — on SQLite and on Postgres when it is available.
func TestEntityUIAuditTrail(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		a := entityUIAuditApp(t, db, "notes", false)
		ctx := handler.SetUser(context.Background(), struct{ ID string }{ID: "u1"})
		id := createNote(t, a, "notes", ctx, map[string]any{"title": "first"})
		updateNote(t, a, "notes", id, ctx, map[string]any{"title": "second"})
		// Coarse wall clocks can stamp both writes identically.
		must(t, err2(db.Exec("UPDATE audit_log SET created_at = $1 WHERE record_id = $2 AND op = 'create'", time.Now().UTC().Add(-time.Hour), id)))
		entries := mustTrail(t, a, ctx, "notes", id, 50)
		wantEq(t, len(entries), 2)
		wantTruef(t, entries[0].Operation == "update" && entries[1].Operation == "create", "operations newest-first, got %q then %q", entries[0].Operation, entries[1].Operation)
		wantEq(t, entries[0].Actor, "alice")
		wantFalse(t, entries[0].At.IsZero(), "created_at did not scan into entry time")
		wantAnyEq(t, entries[0].Before["title"], "first")
		wantAnyEq(t, entries[0].After["title"], "second")
		wantAnyEq(t, entries[1].After["title"], "first")
	})
}

// TestEntityUIAuditTrailTenantIsolation: a trail read under tenant A
// never returns tenant B's rows, the scope the audit writer stamped.
func TestEntityUIAuditTrailTenantIsolation(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		a := entityUIAuditApp(t, db, "tnotes", true)
		ids := map[string]string{}
		for _, tn := range []string{"A", "B"} {
			ctx := tenant.SetTenantID(handler.SetUser(context.Background(), struct{ ID string }{ID: "u-" + tn}), tn)
			ids[tn] = createNote(t, a, "tnotes", ctx, map[string]any{"title": "note " + tn})
		}
		ctxA := tenant.SetTenantID(context.Background(), "A")
		wantEq(t, len(mustTrail(t, a, ctxA, "tnotes", ids["B"], 50)), 0, "SECURITY: tenant A trail returned tenant B rows")
		wantEq(t, len(mustTrail(t, a, ctxA, "tnotes", ids["A"], 50)), 1)
	})
}

// An entity registered after EntityUI gets the checks EntityUI ran on the
// ones before it: an input naming no kind, or a view with no where and no
// filter, panics at App.Entity and names the entity, in a group too.
func TestEntityUILateEntityIsChecked(t *testing.T) {
	memo := func(d *entity.DisplayConfig) entity.EntityConfig {
		return entity.EntityConfig{Table: "memos", Fields: []schema.Field{{Name: "title", Type: schema.String}, {Name: "done", Type: schema.Bool}}, Exposure: &entity.ExposureConfig{Public: true}, Display: d}.WithTimestamps(false)
	}
	bad := map[string]*entity.DisplayConfig{"unknown kind": {Fields: map[string]entity.FieldDisplay{"title": {Input: "typo"}}}, "unfiltered view": {Views: []entity.ListView{{Key: "open"}}}}
	for name, d := range bad {
		for _, fn := range []func(*App, entity.EntityConfig){
			func(a *App, c entity.EntityConfig) { a.Entity("memos", c) },
			func(a *App, c entity.EntityConfig) { a.GroupEntity(a.Group("/v2"), "memos", c) },
		} {
			a := entityUIBootApp(t, memDB(t))
			checkContains(t, fmt.Sprint(mustPanic(t, func() { fn(a, memo(d)) })), `"memos"`, name)
			checkErrf(t, err2(a.Registry.Get("memos")), "%s: refused entity registered", name)
		}
	}
	entityUIBootApp(t, memDB(t)).Entity("memos", memo(&entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"title": {Input: "markdown"}}, Views: []entity.ListView{{Key: "open", Where: "done = false"}}}))
}

// serve answers the status a request to path gets.
func serve(app *App, method, path string) int {
	rec := httptest.NewRecorder()
	app.Router().ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(`{"action":"delete","scope":"page","page":"x"}`)))
	return rec.Code
}

func wantNoBulkRoutes(t *testing.T, a *App, base string) {
	t.Helper()
	for _, tc := range [][2]string{{http.MethodPost, base + "/_bulk"}, {http.MethodGet, base + "/_export.csv"}} {
		code := serve(a, tc[0], tc[1])
		checkTruef(t, code == http.StatusNotFound || code == http.StatusMethodNotAllowed, "SECURITY: %s %s = %d", tc[0], tc[1], code)
	}
}

// The entity screens and their bulk handlers resolve an entity by name.
// A version that name does not resolve to must not get bulk and export
// routes: they would run another version's handler, hooks and access
// rules under this version's path and middleware.
func TestEntityUIVersionNotNamedGetsNoRoutes(t *testing.T) {
	a := versionedNotesUIApp(t, "", "/v1")
	wantNoBulkRoutes(t, a, "/v1/notes")
	checkEq(t, serve(a, http.MethodGet, a.entityMountPath("notes")+"/_export.csv"), http.StatusOK)
	v1, err := a.Registry.GetVersioned("notes", "/v1")
	must(t, err)
	checkFalse(t, a.entityUIMounted(v1), "entityUIMounted reports the /v1 version the screens do not draw")
}

// Two versions and no unversioned one: the name is ambiguous, so neither
// version gets routes, and the OpenAPI document lists none.
func TestEntityUIAmbiguousVersionsGetNoRoutes(t *testing.T) {
	a := versionedNotesUIApp(t, "/v1", "/v2")
	wantNoBulkRoutes(t, a, "/v1/notes")
	wantNoBulkRoutes(t, a, "/v2/notes")
	for p := range openAPIPaths(t, a) {
		checkFalsef(t, strings.HasSuffix(p, "/_bulk") || strings.HasSuffix(p, "/_export.csv"), "spec lists %s for an ambiguous entity", p)
	}
}

// A sole version owns the name and keeps its routes until a later
// registration takes the name over: then its routes stop answering.
func TestEntityUIVersionLosesRoutesToLaterOwner(t *testing.T) {
	a := versionedNotesUIApp(t, "/v1")
	wantEq(t, serve(a, http.MethodGet, "/v1/notes/_export.csv"), http.StatusOK)
	a.Entity("notes", notesPublicCfg("notes"))
	wantNoBulkRoutes(t, a, "/v1/notes")
	checkEq(t, serve(a, http.MethodGet, a.entityMountPath("notes")+"/_export.csv"), http.StatusOK)
}
