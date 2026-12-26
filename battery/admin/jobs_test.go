package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/queue"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

type jobsEnv struct {
	*env
	q      *queue.MemoryQueue
	policy *access.RolePolicy
	mu     sync.Mutex
	roles  map[string][]string
}

func buildJobsEnv(t *testing.T, posts int) *jobsEnv {
	t.Helper()
	return buildJobsEnvWith(t, posts, lockedPosts())
}

func buildJobsEnvWith(t *testing.T, posts int, postsCfg entity.EntityConfig) *jobsEnv {
	t.Helper()
	policy := access.NewRolePolicy()
	mustNoErr(t, policy.Grant("editor", "posts:read", "posts:write"))
	j := &jobsEnv{q: queue.NewMemoryQueue(1), policy: policy, roles: map[string][]string{}}
	jobs, err := NewBulkJobs(j.q, j.principal)
	mustNoErr(t, err)
	db := newDB(t)
	mustNoErr(t, framework.EnsureAuditTable(db, ""))
	app := framework.NewUIHostApp(uihost.New(appui.NewApp("admin-test")), framework.WithDB(db), framework.WithoutDefaultMiddleware())
	app.Entity("posts", postsCfg)
	app.Entity("notes", notesConfig())
	mustNoErr(t, framework.AutoMigrate(db, app.Registry))
	app.WithAuditLog(framework.AuditConfig{})
	ui := app.EntityUI(entityui.Extensions{Jobs: jobs})
	b := New(Config{Entities: []string{"posts"}, UI: ui, BulkJobs: jobs})
	j.env = &env{t: t, db: db, app: app, b: b, h: app.Router()}
	t.Cleanup(func() { _ = j.q.Close() })
	for i := range posts {
		j.env.insert("posts", map[string]any{"id": fmt.Sprintf("p%03d", i), "title": fmt.Sprintf("Post %d", i), "status": "draft"})
	}
	return j
}

func (j *jobsEnv) init(t *testing.T) { t.Helper(); mustNoErr(t, j.env.b.Init(j.env.app)) }

func newJobsEnv(t *testing.T, posts int) *jobsEnv {
	t.Helper()
	j := buildJobsEnv(t, posts)
	j.init(t)
	return j
}

func (j *jobsEnv) principal(ctx context.Context, userID, tenantID string) (context.Context, error) {
	roles, ok := j.principalRolesOK(userID)
	if !ok {
		return nil, fmt.Errorf("no user %q", userID)
	}
	c := access.WithRoles(access.WithPolicy(handler.SetUser(ctx, roleUser{id: userID, roles: roles}), j.policy), roles)
	if tenantID != "" {
		c = tenant.SetTenantID(c, tenantID)
	}
	return c, nil
}

func (j *jobsEnv) asUser(id string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		roles, _ := j.principalRolesOK(id)
		ctx := r.Context()
		if roles != nil {
			ctx = handler.SetUser(ctx, roleUser{id: id, roles: roles})
		}
		j.h.ServeHTTP(w, r.WithContext(access.WithRoles(access.WithPolicy(ctx, j.policy), roles)))
	})
}

func (j *jobsEnv) setRoles(id string, roles ...string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.roles[id] = roles
}

func (j *jobsEnv) forgetUser(id string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	delete(j.roles, id)
}

func (j *jobsEnv) principalRolesOK(id string) ([]string, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	roles, ok := j.roles[id]
	return roles, ok
}

func (j *jobsEnv) confirmBulk(t *testing.T, id string, n int) (int, map[string]any) {
	t.Helper()
	ids := make([]string, n)
	for i := range n {
		ids[i] = fmt.Sprintf("p%03d", i)
	}
	body, _ := json.Marshal(map[string]any{"action": "delete", "scope": "selected", "ids": ids})
	req := httptest.NewRequest(http.MethodPost, "/admin/api/posts/_bulk", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	rr := serve(j.asUser(id), req)
	out := map[string]any{}
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	return rr.Code, out
}

func (j *jobsEnv) mustConfirmBulk(t *testing.T, id string, n int) string {
	t.Helper()
	code, out := j.confirmBulk(t, id, n)
	jobID, _ := out["job"].(string)
	if code != http.StatusAccepted || jobID == "" {
		t.Fatalf("confirm = %d %v, want 202 with job", code, out)
	}
	return jobID
}

func (j *jobsEnv) countPosts(t *testing.T) int {
	t.Helper()
	var n int
	mustNoErr(t, j.db.QueryRow(`SELECT COUNT(*) FROM posts`).Scan(&n))
	return n
}

func (j *jobsEnv) bulkJobStatus(t *testing.T, id string) string {
	t.Helper()
	var status string
	mustNoErr(t, j.db.QueryRow(`SELECT status FROM gofastr_bulk_jobs WHERE id = ?`, id).Scan(&status))
	return status
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestBulkOverCapQueuedThenRunByDrain(t *testing.T) {
	j := newJobsEnv(t, 120)
	j.setRoles("u1", "admin", "editor")
	code, out := j.confirmBulk(t, "u1", 120)
	jobID, _ := out["job"].(string)
	if code != http.StatusAccepted || jobID == "" || out["count"] != float64(120) {
		t.Fatalf("confirm = %d %v", code, out)
	}
	if j.countPosts(t) != 120 || j.bulkJobStatus(t, jobID) != entityui.BulkQueued {
		t.Fatal("job ran inline or was not queued")
	}
	j.q.Start()
	waitFor(t, "drain finish", func() bool { return j.bulkJobStatus(t, jobID) == entityui.BulkDone })
	if j.countPosts(t) != 0 {
		t.Fatalf("drained run left %d rows", j.countPosts(t))
	}
	deletes := 0
	for _, op := range j.auditOps("posts") {
		if op == "delete" {
			deletes++
		}
	}
	if deletes != 120 {
		t.Fatalf("audit wrote %d deletes, want 120", deletes)
	}
}

func TestBulkQueuedRunsOnCRUDOffEntity(t *testing.T) {
	cfg := lockedPosts()
	no := false
	cfg.Exposure.CRUD = &no
	j := buildJobsEnvWith(t, 120, cfg)
	j.init(t)
	j.setRoles("u1", "admin", "editor")
	jobID := j.mustConfirmBulk(t, "u1", 120)
	j.q.Start()
	waitFor(t, "drain settle", func() bool { return j.bulkJobStatus(t, jobID) != entityui.BulkQueued })
	if j.bulkJobStatus(t, jobID) != entityui.BulkDone || j.countPosts(t) != 0 {
		t.Fatalf("status=%q posts=%d", j.bulkJobStatus(t, jobID), j.countPosts(t))
	}
}

func TestBulkQueuedRunsOnAppOnlyEntity(t *testing.T) {
	j := newJobsEnv(t, 0)
	j.setRoles("u1", "editor")
	ids := make([]string, 120)
	for i := range ids {
		ids[i] = fmt.Sprintf("n%03d", i)
		j.env.insert("notes", map[string]any{"id": ids[i], "text": "note"})
	}
	body, _ := json.Marshal(map[string]any{"action": "delete", "scope": "selected", "ids": ids})
	req := httptest.NewRequest(http.MethodPost, "/notes/_bulk", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	rr := serve(j.asUser("u1"), req)
	out := map[string]any{}
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("confirm = %d %v", rr.Code, out)
	}
	jobID, _ := out["job"].(string)
	j.q.Start()
	waitFor(t, "drain settle", func() bool { return j.bulkJobStatus(t, jobID) != entityui.BulkQueued })
	var n int
	mustNoErr(t, j.db.QueryRow(`SELECT COUNT(*) FROM notes`).Scan(&n))
	if j.bulkJobStatus(t, jobID) != entityui.BulkDone || n != 0 {
		t.Fatalf("status=%q notes=%d", j.bulkJobStatus(t, jobID), n)
	}
}

func TestBulkJobsUnboundRefusals(t *testing.T) {
	if _, err := NewBulkJobs(nil, func(context.Context, string, string) (context.Context, error) { return nil, nil }); err == nil {
		t.Error("accepted nil queue")
	}
	q := queue.NewMemoryQueue(1)
	t.Cleanup(func() { _ = q.Close() })
	if _, err := NewBulkJobs(q, nil); err == nil {
		t.Error("accepted nil principal")
	}
	jobs, err := NewBulkJobs(q, func(context.Context, string, string) (context.Context, error) { return context.Background(), nil })
	mustNoErr(t, err)
	if err := jobs.Enqueue(context.Background(), entityui.BulkJob{ID: "j1", Entity: "posts"}); !errors.Is(err, errBulkJobsUnbound) {
		t.Fatalf("Enqueue before Bind = %v", err)
	}
	if stats, _ := q.Stats(context.Background()); len(stats) != 0 {
		t.Errorf("unbound Enqueue left stats: %v", stats)
	}
}

func TestBulkJobPayloadDecodesStrictly(t *testing.T) {
	j := newJobsEnv(t, 1)
	for _, c := range []struct{ payload, reason string }{
		{`{"id":"j1","ids":["p000"]}`, handler.ReasonJSONUnknownField.Key()},
		{`["j1"]`, handler.ReasonInvalidJSON.Key()},
	} {
		err := j.env.b.cfg.BulkJobs.run(context.Background(), queue.Job{Type: bulkJobType, Payload: []byte(c.payload)})
		if decodeErr, ok := errors.AsType[*handler.Error](err); !ok || decodeErr.Reason.Key() != c.reason {
			t.Errorf("payload %s: err=%v want %s", c.payload, err, c.reason)
		}
	}
	if err := j.env.b.cfg.BulkJobs.run(context.Background(), queue.Job{Type: bulkJobType, Payload: []byte(`{}`)}); err == nil || err.Error() != "admin: bulk job payload carries no id" {
		t.Errorf("payload {}: err=%v", err)
	}
}

func TestAuthPrincipalBuildsCurrentContext(t *testing.T) {
	store := &stubUserStore{users: map[string]*auth.BasicUser{"u1": {ID: "u1", Email: "u1@example.com", Roles: []string{"admin"}}}}
	p := AuthPrincipal(auth.New(auth.AuthConfig{JWTSecret: "test-secret", UserStore: store}), AnyTenant)
	store.setRoles("u1", "editor")
	ctx, err := p(context.Background(), "u1", "t9")
	mustNoErr(t, err)
	u, ok := handler.GetUser(ctx)
	if !ok || u.(interface{ GetID() string }).GetID() != "u1" || len(access.GetRoles(ctx)) != 1 || access.GetRoles(ctx)[0] != "editor" || tenant.GetTenantID(ctx) != "t9" {
		t.Fatalf("rebuilt ctx mismatch")
	}
	store.remove("u1")
	if _, err := p(context.Background(), "u1", ""); err == nil {
		t.Fatal("deleted user rebuilt ctx")
	}
	if _, err := AuthPrincipal(nil, AnyTenant)(context.Background(), "u1", ""); err == nil {
		t.Fatal("nil manager rebuilt ctx")
	}
}

func TestAuthPrincipalChecksTenantMember(t *testing.T) {
	store := &stubUserStore{users: map[string]*auth.BasicUser{"u1": {ID: "u1", Email: "u1@example.com", Roles: []string{"admin"}}}}
	am := auth.New(auth.AuthConfig{JWTSecret: "test-secret", UserStore: store})
	var members sync.Map
	members.Store("u1/t9", true)
	p := AuthPrincipal(am, func(_ context.Context, userID, tenantID string) (bool, error) {
		if tenantID == "broken" {
			return true, errors.New("membership store down")
		}
		_, ok := members.Load(userID + "/" + tenantID)
		return ok, nil
	})
	ctx, err := p(context.Background(), "u1", "t9")
	mustNoErr(t, err)
	if tenant.GetTenantID(ctx) != "t9" {
		t.Fatalf("tenant = %q", tenant.GetTenantID(ctx))
	}
	members.Delete("u1/t9")
	for _, tid := range []string{"t9", "broken"} {
		if _, err := p(context.Background(), "u1", tid); err == nil {
			t.Fatalf("SECURITY: admitted %s", tid)
		}
	}
	_, err = p(context.Background(), "u1", "")
	mustNoErr(t, err)
	if _, err := AuthPrincipal(am, nil)(context.Background(), "u1", "t9"); err == nil {
		t.Fatal("SECURITY: nil membership check stamped tenant")
	}
	_, err = AuthPrincipal(am, nil)(context.Background(), "u1", "")
	mustNoErr(t, err)
}

func TestBulkInitResumesOrphanJob(t *testing.T) {
	j := buildJobsEnv(t, 2)
	j.setRoles("u1", "admin", "editor")
	_, _ = j.db.Exec(`INSERT INTO gofastr_bulk_jobs (id, entity, action, count, creator, tenant, filter_hash, run_key, status, enqueued, created_at) VALUES ('orphan1', 'posts', 'delete', 2, 'u1', '', 'h', 'k', 'queued', 0, ?)`, time.Now().UTC().Add(-2*time.Minute))
	_, _ = j.db.Exec(`INSERT INTO gofastr_bulk_items (job_id, record_id, seq) VALUES ('orphan1', 'p000', 0), ('orphan1', 'p001', 1)`)
	j.init(t)
	j.q.Start()
	waitFor(t, "orphan finish", func() bool { return j.bulkJobStatus(t, "orphan1") == entityui.BulkDone })
	if j.countPosts(t) != 0 {
		t.Fatalf("resumed run left %d rows", j.countPosts(t))
	}
}

type stubUserStore struct {
	mu    sync.Mutex
	users map[string]*auth.BasicUser
}

func (s *stubUserStore) setRoles(id string, roles ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.users[id]; ok {
		u.Roles = roles
	}
}

func (s *stubUserStore) remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.users, id)
}

func (s *stubUserStore) FindByEmail(_ context.Context, email string) (auth.User, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.users[email]; ok {
		return u, "", nil
	}
	return nil, "", auth.ErrUserNotFound
}

func (s *stubUserStore) FindByID(_ context.Context, id string) (auth.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.users[id]; ok {
		return u, nil
	}
	return nil, auth.ErrUserNotFound
}

func (s *stubUserStore) CreateUser(_ context.Context, _, _ string, _ []string) (auth.User, error) {
	return nil, auth.ErrEmailTaken
}

func (s *stubUserStore) UpdateRoles(_ context.Context, _ string, _ []string) error {
	return auth.ErrUserNotFound
}

func TestBulkInitLeavesAYoungUnenqueuedJob(t *testing.T) {
	j := buildJobsEnv(t, 2)
	j.setRoles("u1", "admin", "editor")
	for id, age := range map[string]time.Duration{"young": 10 * time.Second, "old": 2 * time.Minute} {
		_, _ = j.db.Exec(`INSERT INTO gofastr_bulk_jobs (id, entity, action, count, creator, tenant, filter_hash, run_key, status, enqueued, created_at) VALUES (?, 'posts', 'delete', 2, 'u1', '', 'h', ?, 'queued', 0, ?)`, id, "k-"+id, time.Now().UTC().Add(-age))
	}
	j.init(t)
	for id, want := range map[string]int{"young": 0, "old": 1} {
		var enqueued int
		mustNoErr(t, j.db.QueryRow(`SELECT enqueued FROM gofastr_bulk_jobs WHERE id = ?`, id).Scan(&enqueued))
		if enqueued != want {
			t.Errorf("%s enqueued=%d want %d", id, enqueued, want)
		}
	}
}

func TestBulkJobPayloadWithAnUnknownFieldRunsNothing(t *testing.T) {
	j := newJobsEnv(t, 120)
	j.setRoles("u1", "admin", "editor")
	jobID := j.mustConfirmBulk(t, "u1", 120)
	if err := j.env.b.cfg.BulkJobs.run(context.Background(), queue.Job{Type: bulkJobType, Payload: []byte(`{"id":"` + jobID + `","ids":["p000"]}`)}); err == nil {
		t.Error("accepted unknown field")
	}
	if j.countPosts(t) != 120 {
		t.Errorf("refused payload ran: %d remain", j.countPosts(t))
	}
}

func TestBulkRunUsesCurrentRoles(t *testing.T) {
	j := newJobsEnv(t, 120)
	j.setRoles("u1", "admin")
	jobID := j.mustConfirmBulk(t, "u1", 120)
	j.setRoles("u1", "viewer")
	j.q.Start()
	waitFor(t, "stop", func() bool { return j.bulkJobStatus(t, jobID) == entityui.BulkStopped })
	if j.countPosts(t) != 120 {
		t.Fatalf("SECURITY: deleted rows under revoked role")
	}
	for _, op := range j.auditOps("posts") {
		if op == "delete" {
			t.Fatal("SECURITY: revoked-role run wrote delete audit")
		}
	}
}

func TestBulkRunStopsForGoneCreator(t *testing.T) {
	j := newJobsEnv(t, 120)
	j.setRoles("u1", "admin", "editor")
	jobID := j.mustConfirmBulk(t, "u1", 120)
	j.forgetUser("u1")
	j.q.Start()
	waitFor(t, "stop", func() bool { return j.bulkJobStatus(t, jobID) == entityui.BulkStopped })
	if j.countPosts(t) != 120 {
		t.Fatalf("SECURITY: deleted rows for gone creator")
	}
}

func TestBulkRunAdminIsElevated(t *testing.T) {
	j := newJobsEnv(t, 120)
	j.setRoles("u1", "admin")
	jobID := j.mustConfirmBulk(t, "u1", 120)
	j.q.Start()
	waitFor(t, "finish", func() bool { return j.bulkJobStatus(t, jobID) == entityui.BulkDone })
	if j.countPosts(t) != 0 {
		t.Fatalf("left %d rows", j.countPosts(t))
	}
}

type bulkRetryCapture struct {
	handlerQueue
	jobs []queue.Job
	err  error
}

func (c *bulkRetryCapture) Enqueue(_ context.Context, job queue.Job) error {
	c.jobs = append(c.jobs, job)
	return c.err
}

func TestBulkLeaseRetriesAreDelayed(t *testing.T) {
	for _, mode := range []string{"busy", "lost", "enqueue-refused"} {
		t.Run(mode, func(t *testing.T) { runBulkLeaseRetryCase(t, mode) })
	}
}

func runBulkLeaseRetryCase(t *testing.T, mode string) {
	j := newJobsEnv(t, 120)
	j.setRoles("u1", "admin", "editor")
	jobID := j.mustConfirmBulk(t, "u1", 120)
	ctx := context.Background()
	job, err := j.q.Dequeue(ctx, bulkJobType)
	mustNoErr(t, err)
	job.Attempts, job.ClaimToken = bulkJobMaxAttempts, job.ID+"-old"
	capture := &bulkRetryCapture{handlerQueue: j.q}
	runner := j.b.cfg.BulkJobs
	runner.q = capture
	refused := errors.New("queue unavailable")
	if mode == "enqueue-refused" {
		capture.err = refused
	}
	if mode == "lost" {
		runner.principal = func(ctx context.Context, userID, tenantID string) (context.Context, error) {
			if _, err := j.db.Exec(`UPDATE gofastr_bulk_jobs SET claim_token = ?, lease_until = ? WHERE id = ?`, job.ID+"-other", time.Now().UTC().Add(5*time.Minute), jobID); err != nil {
				return nil, err
			}
			return j.principal(ctx, userID, tenantID)
		}
	} else {
		_, err = j.db.Exec(`UPDATE gofastr_bulk_jobs SET claim_token = ?, lease_until = ? WHERE id = ?`, job.ID+"-dead", time.Now().UTC().Add(3*time.Minute), jobID)
		mustNoErr(t, err)
	}
	started := time.Now()
	err = runner.run(ctx, job)
	if (capture.err != nil && !errors.Is(err, refused)) || (capture.err == nil && err != nil) {
		t.Errorf("run err = %v", err)
	}
	if len(capture.jobs) != 1 {
		t.Fatalf("followups=%d, want 1", len(capture.jobs))
	}
	next := capture.jobs[0]
	if next.ScheduledAt.Before(started.Add(5*time.Minute)) || next.ID != "" || next.ClaimToken != "" || next.Attempts != 0 || next.MaxAttempts != bulkJobMaxAttempts || next.Type != job.Type || string(next.Payload) != string(job.Payload) || next.UserID != "u1" {
		t.Errorf("retry mismatch: %+v", next)
	}
	if j.bulkJobStatus(t, jobID) != entityui.BulkQueued {
		t.Errorf("status=%s, want queued", j.bulkJobStatus(t, jobID))
	}
}

func TestBulkResumeExpiredEnqueuedJob(t *testing.T) {
	j := buildJobsEnv(t, 2)
	j.setRoles("u1", "admin", "editor")
	old := time.Now().UTC().Add(-2 * time.Minute)
	_, err := j.db.Exec(`INSERT INTO gofastr_bulk_jobs (id, entity, action, count, creator, tenant, filter_hash, run_key, status, enqueued, created_at, claim_token, lease_until) VALUES ('abandoned', 'posts', 'delete', 2, 'u1', '', 'h', 'k', 'queued', 1, ?, 'dead-worker', ?)`, old, old)
	mustNoErr(t, err)
	_, err = j.db.Exec(`INSERT INTO gofastr_bulk_items (job_id, record_id, seq, outcome) VALUES ('abandoned', 'p000', 0, 'done'), ('abandoned', 'p001', 1, NULL)`)
	mustNoErr(t, err)
	_, err = j.db.Exec(`DELETE FROM posts WHERE id = 'p000'`)
	mustNoErr(t, err)
	j.init(t)
	job, err := j.q.Dequeue(context.Background(), bulkJobType)
	mustNoErr(t, err)
	mustNoErr(t, j.b.cfg.BulkJobs.run(context.Background(), job))
	var done int
	mustNoErr(t, j.db.QueryRow(`SELECT done FROM gofastr_bulk_jobs WHERE id = 'abandoned'`).Scan(&done))
	if j.bulkJobStatus(t, "abandoned") != entityui.BulkDone || done != 2 || j.countPosts(t) != 0 {
		t.Fatalf("resumed status=%s done=%d posts=%d", j.bulkJobStatus(t, "abandoned"), done, j.countPosts(t))
	}
	deletes := 0
	for _, op := range j.auditOps("posts") {
		if op == "delete" {
			deletes++
		}
	}
	if deletes != 1 {
		t.Fatalf("resumed deletes=%d, want 1", deletes)
	}
}
