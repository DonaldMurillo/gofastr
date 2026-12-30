package a2a

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

var (
	errBombDB       = errors.New("pq: connect refused dsn=postgres://u:hunter2@10.0.0.5/prod")
	injectionShapes = []string{
		`alice' OR '1'='1`, `x'; DROP TABLE a2a_tasks; --`, `t1" OR 1=1 -- "`,
		"t1\x00evil", `%' UNION SELECT task_json FROM a2a_tasks --`,
	}
)

type bombStore struct {
	Store
	op          string
	once, fired bool
}

func (b *bombStore) trigger(op string) bool {
	if op != b.op || (b.once && b.fired) {
		return false
	}
	b.fired = true
	return true
}
func (b *bombStore) CreateTask(ctx context.Context, r *TaskRecord) error {
	if b.trigger("CreateTask") {
		return errBombDB
	}
	return b.Store.CreateTask(ctx, r)
}
func (b *bombStore) GetTask(ctx context.Context, owner, id string) (*TaskRecord, error) {
	if b.trigger("GetTask") {
		return nil, errBombDB
	}
	return b.Store.GetTask(ctx, owner, id)
}
func (b *bombStore) UpdateTask(ctx context.Context, r *TaskRecord) error {
	if b.trigger("UpdateTask") {
		return errBombDB
	}
	return b.Store.UpdateTask(ctx, r)
}
func (b *bombStore) ListTasks(ctx context.Context, owner string, q ListQuery) ([]*TaskRecord, int, error) {
	if b.trigger("ListTasks") {
		return nil, 0, errBombDB
	}
	return b.Store.ListTasks(ctx, owner, q)
}
func (b *bombStore) CreatePushConfig(ctx context.Context, r *PushConfigRecord) error {
	if b.trigger("CreatePushConfig") {
		return errBombDB
	}
	return b.Store.CreatePushConfig(ctx, r)
}
func (b *bombStore) GetPushConfig(ctx context.Context, owner, taskID, id string) (*PushConfigRecord, error) {
	if b.trigger("GetPushConfig") {
		return nil, errBombDB
	}
	return b.Store.GetPushConfig(ctx, owner, taskID, id)
}
func (b *bombStore) ListPushConfigs(ctx context.Context, owner, taskID string) ([]*PushConfigRecord, error) {
	if b.trigger("ListPushConfigs") {
		return nil, errBombDB
	}
	return b.Store.ListPushConfigs(ctx, owner, taskID)
}
func (b *bombStore) DeletePushConfig(ctx context.Context, owner, taskID, id string) error {
	if b.trigger("DeletePushConfig") {
		return errBombDB
	}
	return b.Store.DeletePushConfig(ctx, owner, taskID, id)
}

func openSQLite(t *testing.T) *sql.DB {
	t.Helper()
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "a2a.db")) + "?_busy_timeout=5000&_journal_mode=WAL"
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newSQLiteStore(t *testing.T) (*SQLStore, context.Context) {
	t.Helper()
	st, err := NewSQLStore(openSQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	return st, context.Background()
}

func storeConstructors(t *testing.T) []struct {
	name string
	new  func(t *testing.T) Store
} {
	ctors := []struct {
		name string
		new  func(t *testing.T) Store
	}{
		{"memory", func(*testing.T) Store { return NewMemoryStore() }},
		{"sqlite", func(t *testing.T) Store { st, _ := newSQLiteStore(t); return st }},
	}
	if dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL")); dsn != "" {
		ctors = append(ctors, struct {
			name string
			new  func(t *testing.T) Store
		}{"postgres", func(t *testing.T) Store {
			db, err := sql.Open("postgres", dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			s, err := NewSQLStore(db, WithTablePrefix(fmt.Sprintf("a2a_%d_", time.Now().UnixNano()%1e9)))
			if err != nil {
				t.Fatal(err)
			}
			return s
		}})
	}
	return ctors
}

func rec(owner, id, state string, ts time.Time) *TaskRecord {
	return &TaskRecord{
		Task: Task{
			ID: id, ContextID: "ctx-" + id,
			Status:   TaskStatus{State: TaskState(state), Timestamp: &Timestamp{ts}},
			History:  []Message{{MessageID: "m1", Role: RoleUser, Parts: []Part{TextPart("hi")}}},
			Metadata: map[string]any{"gofastr.skill": "echo"},
		},
		Owner: owner, SkillID: "echo",
	}
}

func seedAlice(t *testing.T, st Store) {
	t.Helper()
	if err := st.CreateTask(context.Background(), rec("alice", "t1", "TASK_STATE_COMPLETED", t0)); err != nil {
		t.Fatal(err)
	}
	if err := st.CreatePushConfig(context.Background(), &PushConfigRecord{
		Config: PushNotificationConfig{ID: "p1", TaskID: "t1", URL: "https://h/x"}, Owner: "alice", CreatedAt: t0,
	}); err != nil {
		t.Fatal(err)
	}
}

func tierHarness(t *testing.T, st Store, terminal, paused int) *harness {
	return newHarness(t, func(c *Config) {
		c.Store, c.TerminalTaskRetention, c.PausedTaskRetention = st, terminal, paused
		c.Owner = func(r *http.Request) (string, bool) {
			o, _, _ := strings.Cut(r.Header.Get("X-Owner"), "@")
			o, _, _ = strings.Cut(o, "#")
			if o == "" {
				o = "alice"
			}
			return o, true
		}
		c.Tenant = func(r *http.Request) string {
			_, rest, _ := strings.Cut(r.Header.Get("X-Owner"), "@")
			tn, _, _ := strings.Cut(rest, "#")
			return tn
		}
		c.Scopes = func(r *http.Request) ([]string, bool) {
			_, scope, ok := strings.Cut(r.Header.Get("X-Owner"), "#")
			if !ok {
				return nil, false
			}
			return []string{scope}, true
		}
	})
}

func (h *harness) taskState(caller, id string) (TaskState, bool) {
	h.t.Helper()
	_, e, _ := h.call(caller, MethodGetTask, map[string]any{"id": id})
	if e.Error != nil {
		return "", false
	}
	var task Task
	if err := json.Unmarshal(e.Result, &task); err != nil {
		h.t.Fatal(err)
	}
	return task.Status.State, true
}

func TestNewSQLStore_TransientDialectProbeFailsClosed(t *testing.T) {
	sqltest.AssertTransientDialectProbeFailsClosed(t, func(_ context.Context, db *sql.DB) error {
		_, err := NewSQLStore(db)
		return err
	})
}

func TestSQLiteQualifiedTablesBuild(t *testing.T) {
	db := openSQLite(t)
	if _, err := NewSQLStore(db, WithTablePrefix("main.")); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'a2a_tasks_owner_ts_idx'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("index count=%d err=%v", n, err)
	}
}

func TestMemoryStoreDeployShape(t *testing.T) {
	deploytest.Run(t, NewMemoryStore(), []deploytest.Case{
		{Shape: deploy.Shape{Replicas: 1}, Want: nil},
		{Shape: deploy.Shape{Replicas: 2}, Want: []string{deploytest.Refuse}},
		{Shape: deploy.Shape{Replicas: 1, ScaleToZero: true}, Want: []string{deploytest.Warn}},
		{Shape: deploy.Shape{Replicas: 2, ScaleToZero: true}, Want: []string{deploytest.Refuse, deploytest.Warn}},
	})
}

func TestSQLStoreCaseKeptTableRefusedPG(t *testing.T) {
	for _, older := range []string{"Agent_a2a_tasks", "Agent_a2a_push_configs"} {
		t.Run(older, func(t *testing.T) {
			db := pgtest.DB(t)
			if _, err := db.Exec(`CREATE TABLE "` + older + `" (id TEXT PRIMARY KEY)`); err != nil {
				t.Fatal(err)
			}
			want := `ALTER TABLE "` + older + `" RENAME TO "` + strings.ToLower(older) + `"`
			if _, err := NewSQLStore(db, WithTablePrefix("Agent_")); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err=%v want %s", err, want)
			}
		})
	}
}

func TestPrefixedStoresBothErase(t *testing.T) {
	datexport.Reset(t)
	t.Cleanup(func() { datexport.Reset(t) })
	db := sqltest.OpenMemory(t)
	for _, p := range []string{"t1_", "t2_"} {
		if _, err := NewSQLStore(db, WithTablePrefix(p)); err != nil {
			t.Fatal(err)
		}
	}
	erased, exported := map[string]bool{}, map[string]bool{}
	for _, e := range datexport.AllErasers() {
		erased[e.Table] = true
	}
	for _, e := range datexport.All() {
		exported[e.Table] = true
	}
	for _, tbl := range []string{"t1_a2a_tasks", "t2_a2a_tasks", "t1_a2a_push_configs", "t2_a2a_push_configs"} {
		if !erased[tbl] || !exported[tbl] {
			t.Errorf("%s: erased=%v exported=%v", tbl, erased[tbl], exported[tbl])
		}
	}
}

func checkUnencodableLocation(t *testing.T, loc string, value any) {
	t.Helper()
	st, ctx := NewMemoryStore(), context.Background()
	r := rec("alice", "task", string(TaskStateWorking), time.Now())
	if err := st.CreateTask(ctx, r); err != nil {
		t.Fatal(err)
	}
	switch loc {
	case "metadata":
		r.Task.Metadata["bad"] = value
	case "history":
		r.Task.History[0].Parts = []Part{DataPart(value)}
	case "status":
		r.Task.Status.Message = &Message{Role: RoleAgent, Parts: []Part{DataPart(value)}}
	case "artifact":
		r.Task.Artifacts = []Artifact{{ArtifactID: "bad", Parts: []Part{DataPart(value)}}}
	}
	if st.UpdateTask(ctx, r) == nil {
		t.Error("UpdateTask accepted unencodable")
	}
	r.Task.ID = "new"
	if st.CreateTask(ctx, r) == nil {
		t.Error("CreateTask accepted unencodable")
	}
	stored, total, err := st.ListTasks(ctx, "alice", ListQuery{})
	if err != nil || total != 1 || len(stored) != 1 || stored[0].Version != 0 || stored[0].Task.Metadata["bad"] != nil {
		t.Fatalf("failed writes mutated store: total=%d err=%v", total, err)
	}
}

func TestMemoryRefusesUnencodableTasks(t *testing.T) {
	for name, value := range map[string]any{"nan": math.NaN(), "infinity": math.Inf(1), "channel": make(chan int), "function": func() {}} {
		t.Run(name, func(t *testing.T) {
			for _, loc := range []string{"metadata", "history", "status", "artifact"} {
				t.Run(loc, func(t *testing.T) { checkUnencodableLocation(t, loc, value) })
			}
		})
	}
}

func checkUpdateKeepsScope(t *testing.T, st Store, scopes [2]string) {
	t.Helper()
	ctx := context.Background()
	r := rec("alice", "task", string(TaskStateCompleted), time.Now())
	r.Scope = scopes[0]
	if err := st.CreateTask(ctx, r); err != nil {
		t.Fatal(err)
	}
	r.Scope, r.Task.Metadata["updated"] = scopes[1], true
	if err := st.UpdateTask(ctx, r); err != nil {
		t.Fatal(err)
	}
	if stored, err := st.GetTask(ctx, "alice", "task"); err != nil || stored.Scope != scopes[0] || stored.Task.Metadata["updated"] != true || stored.Version != 1 {
		t.Fatalf("stored=%+v err=%v", stored, err)
	}
	for i, scope := range scopes {
		if listed, total, err := st.ListTasks(ctx, "alice", ListQuery{Scoped: true, Scope: scope}); err != nil || len(listed) != 1-i || total != 1-i {
			t.Errorf("scope %q: %d/%d err=%v", scope, len(listed), total, err)
		}
	}
	if err := st.(RetentionTrimmer).TrimTerminalTasks(ctx, "alice", RetentionTier{Scope: scopes[0]}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetTask(ctx, "alice", "task"); !errors.Is(err, ErrNotFound) {
		t.Errorf("trim missed task: %v", err)
	}
}

func TestStoreUpdateKeepsScope(t *testing.T) {
	for _, ctor := range storeConstructors(t) {
		t.Run(ctor.name, func(t *testing.T) {
			for _, scopes := range [][2]string{{"", "read"}, {"read", ""}, {"read", "write"}} {
				t.Run(scopes[0]+"_to_"+scopes[1], func(t *testing.T) { checkUpdateKeepsScope(t, ctor.new(t), scopes) })
			}
		})
	}
}

func checkRetentionTier(t *testing.T, st Store, keptOwner, floodOwner string, handler Handler, want TaskState) {
	t.Helper()
	h := tierHarness(t, st, 2, 2)
	h.setHandler(handler)
	kept := []string{h.send(keptOwner).ID, h.send(keptOwner).ID}
	flood := []string{h.send(floodOwner).ID, h.send(floodOwner).ID, h.send(floodOwner).ID}
	for _, id := range kept {
		if state, ok := h.taskState(keptOwner, id); !ok || state != want {
			t.Errorf("SECURITY: [tier] %s %s=%q(%v)", keptOwner, id, state, ok)
		}
	}
	live := 0
	for _, id := range flood {
		if state, ok := h.taskState(floodOwner, id); ok && state == want {
			live++
		}
	}
	if live != 2 {
		t.Errorf("flooder live=%d want 2", live)
	}
}

func TestRetentionStaysInTier(t *testing.T) {
	tiers := []struct{ name, kept, flooder string }{{"cross-tenant", "alice@A", "alice@B"}, {"cross-scope", "alice", "alice#narrow"}}
	modes := []struct {
		name    string
		handler Handler
		want    TaskState
	}{
		{"terminal", echoHandler, TaskStateCompleted},
		{"paused", func(_ context.Context, tc TaskContext) error { return tc.RequireInput(TextPart("more?")) }, TaskStateInputRequired},
	}
	for _, ctor := range storeConstructors(t) {
		for _, tier := range tiers {
			for _, mode := range modes {
				t.Run(ctor.name+"/"+tier.name+"/"+mode.name, func(t *testing.T) {
					checkRetentionTier(t, ctor.new(t), tier.kept, tier.flooder, mode.handler, mode.want)
				})
			}
		}
	}
}

func assertPushConfigCount(t *testing.T, st Store, ctx context.Context, owner, taskID string, want int) {
	t.Helper()
	if cfgs, err := st.ListPushConfigs(ctx, owner, taskID); err != nil || len(cfgs) != want {
		t.Errorf("%s/%s configs=%d want %d (%v)", owner, taskID, len(cfgs), want, err)
	}
}

func checkTrimDropsPushConfigs(t *testing.T, st Store) {
	t.Helper()
	ctx, base, pfx := context.Background(), time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC), fmt.Sprintf("trim%d-", time.Now().UnixNano())
	owner, other := pfx+"alice", pfx+"bob"
	ids := []string{pfx + "t1", pfx + "t2", pfx + "t3"}
	for i, id := range ids {
		if err := st.CreateTask(ctx, rec(owner, id, "TASK_STATE_COMPLETED", base.Add(time.Duration(i)*time.Minute))); err != nil {
			t.Fatal(err)
		}
		if err := st.CreatePushConfig(ctx, &PushConfigRecord{Config: PushNotificationConfig{ID: "c-" + id, TaskID: id, URL: "https://example.com/hook"}, Owner: owner}); err != nil {
			t.Fatal(err)
		}
	}
	_ = st.CreatePushConfig(ctx, &PushConfigRecord{Config: PushNotificationConfig{ID: "c-bob", TaskID: ids[0], URL: "https://example.com/hook"}, Owner: other})
	if err := st.(RetentionTrimmer).TrimTerminalTasks(ctx, owner, RetentionTier{}, 1); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids[:2] {
		if _, err := st.GetTask(ctx, owner, id); err == nil {
			t.Fatalf("task %s survived", id)
		}
		assertPushConfigCount(t, st, ctx, owner, id, 0)
	}
	assertPushConfigCount(t, st, ctx, owner, ids[2], 1)
	assertPushConfigCount(t, st, ctx, other, ids[0], 1)
}

func TestTrimDropsTrimmedTaskPushConfigs(t *testing.T) {
	for _, ctor := range storeConstructors(t) {
		t.Run(ctor.name, func(t *testing.T) { checkTrimDropsPushConfigs(t, ctor.new(t)) })
	}
}

func TestTrimTieKeepsListedNewest(t *testing.T) {
	for _, ctor := range storeConstructors(t) {
		t.Run(ctor.name, func(t *testing.T) {
			st, ctx := ctor.new(t), context.Background()
			ts, pfx := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC), fmt.Sprintf("tie%d-", time.Now().UnixNano())
			owner := pfx + "alice"
			for _, id := range []string{pfx + "a", pfx + "b"} {
				r := rec(owner, id, "TASK_STATE_COMPLETED", ts)
				r.CreatedAt = ts
				mustOK(t, st.CreateTask(ctx, r))
			}
			if err := st.(RetentionTrimmer).TrimTerminalTasks(ctx, owner, RetentionTier{}, 1); err != nil {
				t.Fatal(err)
			}
			if _, err := st.GetTask(ctx, owner, pfx+"b"); err != nil {
				t.Errorf("deleted b: %v", err)
			}
			if _, err := st.GetTask(ctx, owner, pfx+"a"); err == nil {
				t.Error("kept a")
			}
		})
	}
}

func TestListOffsetWithoutLimit(t *testing.T) {
	for _, ctor := range storeConstructors(t) {
		t.Run(ctor.name, func(t *testing.T) {
			st, ctx := ctor.new(t), context.Background()
			pfx, ts := fmt.Sprintf("off%d-", time.Now().UnixNano()), time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
			owner := pfx + "alice"
			for i, id := range []string{"t1", "t2", "t3"} {
				mustOK(t, st.CreateTask(ctx, rec(owner, pfx+id, "TASK_STATE_COMPLETED", ts.Add(time.Duration(i)*time.Minute))))
			}
			if recs, _, err := st.ListTasks(ctx, owner, ListQuery{Offset: 1}); err != nil || len(recs) != 2 || recs[0].Task.ID != pfx+"t2" {
				t.Fatalf("offset 1=%d err=%v", len(recs), err)
			}
		})
	}
}

func checkTrimSweepsOrphans(t *testing.T, st Store) {
	t.Helper()
	ctx, base, pfx := context.Background(), time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC), fmt.Sprintf("orphan%d-", time.Now().UnixNano())
	owner, live := pfx+"alice", pfx+"live"
	_ = st.CreatePushConfig(ctx, &PushConfigRecord{Config: PushNotificationConfig{ID: "c-gone", TaskID: pfx + "gone", URL: "https://example.com/hook"}, Owner: owner, CreatedAt: time.Now().Add(-2 * orphanPushGrace)})
	_ = st.CreatePushConfig(ctx, &PushConfigRecord{Config: PushNotificationConfig{ID: "c-new", TaskID: pfx + "sending", URL: "https://example.com/hook"}, Owner: owner})
	mustOK(t, st.CreateTask(ctx, rec(owner, live, "TASK_STATE_WORKING", base)))
	_ = st.CreatePushConfig(ctx, &PushConfigRecord{Config: PushNotificationConfig{ID: "c-live", TaskID: live, URL: "https://example.com/hook"}, Owner: owner})
	for i, id := range []string{pfx + "t1", pfx + "t2"} {
		mustOK(t, st.CreateTask(ctx, rec(owner, id, "TASK_STATE_COMPLETED", base.Add(time.Duration(i)*time.Minute))))
	}
	if err := st.(RetentionTrimmer).TrimTerminalTasks(ctx, owner, RetentionTier{}, 1); err != nil {
		t.Fatal(err)
	}
	if cfgs, err := st.ListPushConfigs(ctx, owner, pfx+"gone"); err != nil || len(cfgs) != 0 {
		t.Errorf("orphan=%d (%v)", len(cfgs), err)
	}
	if cfgs, err := st.ListPushConfigs(ctx, owner, live); err != nil || len(cfgs) != 1 {
		t.Errorf("live=%d (%v)", len(cfgs), err)
	}
	if cfgs, err := st.ListPushConfigs(ctx, owner, pfx+"sending"); err != nil || len(cfgs) != 1 {
		t.Errorf("sending=%d (%v)", len(cfgs), err)
	}
}

func TestTrimSweepsOrphanPushConfigs(t *testing.T) {
	for _, ctor := range storeConstructors(t) {
		t.Run(ctor.name, func(t *testing.T) { checkTrimSweepsOrphans(t, ctor.new(t)) })
	}
}

func TestMemoryUpdateNoAlias(t *testing.T) {
	st, ctx := NewMemoryStore(), context.Background()
	mustOK(t, st.CreateTask(ctx, rec("alice", "t1", "TASK_STATE_WORKING", t0)))
	r, _ := st.GetTask(ctx, "alice", "t1")
	r.Task.Artifacts = []Artifact{{ArtifactID: "a1", Parts: []Part{TextPart("one")}}}
	if err := st.UpdateTask(ctx, r); err != nil {
		t.Fatal(err)
	}
	r.Task.History[0].MessageID, r.Task.Metadata["gofastr.skill"], r.Task.Artifacts[0].ArtifactID = "mutated", "mutated", "mutated"
	if got, err := st.GetTask(ctx, "alice", "t1"); err != nil || got.Task.History[0].MessageID != "m1" || got.Task.Metadata["gofastr.skill"] != "echo" || got.Task.Artifacts[0].ArtifactID != "a1" || got.Version != r.Version {
		t.Fatalf("aliased: %+v err=%v", got, err)
	}
}

func checkStoreTaskListingContract(t *testing.T, st Store, ctx context.Context, base time.Time) {
	t.Helper()
	mustOK(t, st.CreateTask(ctx, rec("bob", "b1", "TASK_STATE_WORKING", base.Add(5*time.Hour))))
	for _, spec := range []struct {
		id, ctxID, state string
		ts               time.Time
	}{
		{"t2", "cA", "TASK_STATE_WORKING", base.Add(2 * time.Hour)},
		{"t3", "cA", "TASK_STATE_COMPLETED", base.Add(3 * time.Hour)},
		{"t4", "cB", "TASK_STATE_WORKING", base.Add(4 * time.Hour)},
	} {
		r := rec("alice", spec.id, spec.state, spec.ts)
		r.Task.ContextID = spec.ctxID
		mustOK(t, st.CreateTask(ctx, r))
	}
	recs, total, err := st.ListTasks(ctx, "alice", ListQuery{})
	if err != nil || total != 4 || recs[0].Task.ID != "t4" || recs[3].Task.ID != "t1" {
		t.Fatalf("list=%d/%d err=%v", len(recs), total, err)
	}
	if _, n, _ := st.ListTasks(ctx, "alice", ListQuery{ContextID: "cA"}); n != 2 {
		t.Fatalf("context=%d", n)
	}
	if _, n, _ := st.ListTasks(ctx, "alice", ListQuery{Status: TaskStateCompleted}); n != 1 {
		t.Fatalf("status=%d", n)
	}
	if _, n, _ := st.ListTasks(ctx, "alice", ListQuery{After: base.Add(90 * time.Minute)}); n != 3 {
		t.Fatalf("after=%d", n)
	}
	p1, _, _ := st.ListTasks(ctx, "alice", ListQuery{Limit: 2})
	p2, _, _ := st.ListTasks(ctx, "alice", ListQuery{Limit: 2, Offset: 2})
	if len(p1) != 2 || p1[0].Task.ID != "t4" || len(p2) != 2 || p2[0].Task.ID != "t2" {
		t.Fatalf("paging failed")
	}
}

func checkStoreTaskContract(t *testing.T, st Store, ctx context.Context, base time.Time) {
	t.Helper()
	if err := st.CreateTask(ctx, rec("alice", "t1", "TASK_STATE_COMPLETED", base)); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetTask(ctx, "alice", "t1")
	if err != nil || got.Task.ID != "t1" || got.SkillID != "echo" || got.Task.Status.State != TaskStateCompleted {
		t.Fatalf("roundtrip=%+v err=%v", got, err)
	}
	got.Task.History[0].MessageID, got.Task.Status.State = "mutated", TaskStateFailed
	if again, _ := st.GetTask(ctx, "alice", "t1"); again.Task.History[0].MessageID != "m1" || again.Task.Status.State != TaskStateCompleted {
		t.Fatal("leaked state")
	}
	upd, _ := st.GetTask(ctx, "alice", "t1")
	upd.Task.Status.State, upd.Task.Status.Timestamp = TaskStateWorking, &Timestamp{base.Add(time.Minute)}
	if err := st.UpdateTask(ctx, upd); err != nil || upd.Version != 1 {
		t.Fatalf("update err=%v v=%d", err, upd.Version)
	}
	fresh, _ := st.GetTask(ctx, "alice", "t1")
	stale := fresh.Clone()
	stale.Version = 0
	if !errors.Is(st.UpdateTask(ctx, stale), ErrConflict) || !errors.Is(st.UpdateTask(ctx, rec("alice", "ghost", "TASK_STATE_WORKING", base)), ErrNotFound) {
		t.Fatal("conflict/missing update check failed")
	}
	if _, err := st.GetTask(ctx, "bob", "t1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-owner get=%v", err)
	}
	checkStoreTaskListingContract(t, st, ctx, base)
}

func checkStorePushContract(t *testing.T, st Store, ctx context.Context, base time.Time) {
	t.Helper()
	cfg := PushConfigRecord{Config: PushNotificationConfig{ID: "p1", TaskID: "t1", URL: "https://h/x", Token: "tk"}, Owner: "alice", CreatedAt: base}
	if err := st.CreatePushConfig(ctx, &cfg); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(st.CreatePushConfig(ctx, &PushConfigRecord{Config: cfg.Config, Owner: "alice"}), ErrConflict) {
		t.Fatal("duplicate push accepted")
	}
	if pc, err := st.GetPushConfig(ctx, "alice", "t1", "p1"); err != nil || pc.Config.Token != "tk" {
		t.Fatalf("get push=%+v %v", pc, err)
	}
	if _, err := st.GetPushConfig(ctx, "bob", "t1", "p1"); !errors.Is(err, ErrNotFound) {
		t.Fatal("cross-owner push read")
	}
	if list, err := st.ListPushConfigs(ctx, "alice", "t1"); err != nil || len(list) != 1 {
		t.Fatalf("list push=%d %v", len(list), err)
	}
	if st.DeletePushConfig(ctx, "alice", "t1", "p1") != nil || !errors.Is(st.DeletePushConfig(ctx, "alice", "t1", "p1"), ErrNotFound) {
		t.Fatal("delete push failed")
	}
}

func TestStoreContract(t *testing.T) {
	base := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	for _, ctor := range storeConstructors(t) {
		t.Run(ctor.name, func(t *testing.T) {
			st, ctx := ctor.new(t), context.Background()
			checkStoreTaskContract(t, st, ctx, base)
			checkStorePushContract(t, st, ctx, base)
		})
	}
}

func TestStoreTablePrefix(t *testing.T) {
	db := openSQLite(t)
	a, err := NewSQLStore(db, WithTablePrefix("a_"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewSQLStore(db, WithTablePrefix("b_"))
	if err != nil {
		t.Fatal(err)
	}
	mustOK(t, a.CreateTask(context.Background(), rec("alice", "t1", "TASK_STATE_COMPLETED", time.Now())))
	if _, err := b.GetTask(context.Background(), "alice", "t1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("prefixed stores share rows: %v", err)
	}
}

func TestStoreKeepsBigIntegers(t *testing.T) {
	const big = int64(9007199254740993)
	for _, ctor := range storeConstructors(t) {
		t.Run(ctor.name, func(t *testing.T) {
			st, ctx := ctor.new(t), context.Background()
			r := rec("alice", "t1", "TASK_STATE_COMPLETED", time.Now())
			r.Task.Metadata["n"] = big
			p := DataPart(map[string]any{"n": big})
			p.Metadata = map[string]any{"n": big}
			r.Task.History[0].Parts = append(r.Task.History[0].Parts, p)
			r.Task.History[0].Metadata = map[string]any{"n": big}
			if err := st.CreateTask(ctx, r); err != nil {
				t.Fatal(err)
			}
			got, err := st.GetTask(ctx, "alice", "t1")
			if err != nil {
				t.Fatal(err)
			}
			if b, _ := json.Marshal(got.Task); strings.Count(string(b), "9007199254740993") != 4 {
				t.Fatalf("big int count != 4: %s", b)
			}
		})
	}
}

func checkSQLInjectionRead(t *testing.T, st *SQLStore, ctx context.Context, a string) {
	t.Helper()
	nf := func(what string, err error) {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s %q: err=%v want ErrNotFound", what, a, err)
		}
	}
	_, err := st.GetTask(ctx, a, "t1")
	nf("GetTask owner", err)
	_, err = st.GetTask(ctx, "alice", a)
	nf("GetTask id", err)
	_, err = st.GetPushConfig(ctx, a, "t1", "p1")
	nf("GetPush owner", err)
	_, err = st.GetPushConfig(ctx, "alice", a, "p1")
	nf("GetPush taskID", err)
	_, err = st.GetPushConfig(ctx, "alice", "t1", a)
	nf("GetPush id", err)
	if _, n, err := st.ListTasks(ctx, a, ListQuery{}); err != nil || n != 0 {
		t.Errorf("ListTasks owner %q: %d %v", a, n, err)
	}
	if _, n, err := st.ListTasks(ctx, "alice", ListQuery{ContextID: a}); err != nil || n != 0 {
		t.Errorf("ListTasks ctx %q: %d %v", a, n, err)
	}
	if _, n, err := st.ListTasks(ctx, "alice", ListQuery{Status: TaskState(a)}); err != nil || n != 0 {
		t.Errorf("ListTasks status %q: %d %v", a, n, err)
	}
	if recs, err := st.ListPushConfigs(ctx, a, "t1"); err != nil || len(recs) != 0 {
		t.Errorf("ListPush owner %q: %d %v", a, len(recs), err)
	}
	if recs, err := st.ListPushConfigs(ctx, "alice", a); err != nil || len(recs) != 0 {
		t.Errorf("ListPush taskID %q: %d %v", a, len(recs), err)
	}
	nf("DelPush owner", st.DeletePushConfig(ctx, a, "t1", "p1"))
	nf("DelPush taskID", st.DeletePushConfig(ctx, "alice", a, "p1"))
	nf("DelPush id", st.DeletePushConfig(ctx, "alice", "t1", a))
	if _, err := st.GetPushConfig(ctx, "alice", "t1", "p1"); err != nil {
		t.Errorf("alice push vanished: %v", err)
	}
}

func TestSQLStoreReadsTreatIDsAsLiterals(t *testing.T) {
	st, ctx := newSQLiteStore(t)
	seedAlice(t, st)
	for _, a := range injectionShapes {
		checkSQLInjectionRead(t, st, ctx, a)
	}
}

func checkSQLInjectionUpdate(t *testing.T, a string) {
	t.Helper()
	st, ctx := newSQLiteStore(t)
	seedAlice(t, st)
	if !errors.Is(st.UpdateTask(ctx, rec(a, "t1", "TASK_STATE_WORKING", t0)), ErrNotFound) ||
		!errors.Is(st.UpdateTask(ctx, rec("alice", a, "TASK_STATE_WORKING", t0)), ErrNotFound) {
		t.Errorf("UpdateTask matched injection %q", a)
	}
	if got, err := st.GetTask(ctx, "alice", "t1"); err != nil || got.Task.Status.State != TaskStateCompleted || got.Version != 0 {
		t.Errorf("attack %q disturbed alice", a)
	}
}

func TestSQLStoreWritesTreatIDsAsLiterals(t *testing.T) {
	for _, a := range injectionShapes {
		checkSQLInjectionUpdate(t, a)
	}
	st, ctx := newSQLiteStore(t)
	for _, a := range injectionShapes {
		if err := st.CreateTask(ctx, rec("alice", a, "TASK_STATE_WORKING", t0)); err != nil {
			t.Errorf("CreateTask %q: %v", a, err)
		}
		if got, err := st.GetTask(ctx, "alice", a); err != nil || got.Task.ID != a {
			t.Errorf("roundtrip %q: %+v %v", a, got, err)
		}
	}
	var objs, rows int
	if err := st.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name IN ('a2a_tasks','a2a_push_configs','a2a_tasks_owner_ts_idx')`).Scan(&objs); err != nil || objs != 3 {
		t.Errorf("schema objects=%d (%v)", objs, err)
	}
	if err := st.db.QueryRow(`SELECT count(*) FROM a2a_tasks`).Scan(&rows); err != nil || rows != len(injectionShapes) {
		t.Errorf("rows=%d (%v)", rows, err)
	}
}

func checkOwnerKeyDelimiterNoLeak(t *testing.T, st Store) {
	t.Helper()
	const evil = "alice\x00t1"
	ctx := context.Background()
	seedAlice(t, st)
	mustOK(t, st.CreateTask(ctx, rec(evil, "evil", "TASK_STATE_WORKING", t0.Add(time.Hour))))
	_ = st.CreatePushConfig(ctx, &PushConfigRecord{Config: PushNotificationConfig{ID: "pe", TaskID: "evil", URL: "https://h/x"}, Owner: evil, CreatedAt: t0})
	if recs, total, err := st.ListTasks(ctx, "alice", ListQuery{}); err != nil || total != 1 || len(recs) != 1 || recs[0].Task.ID != "t1" {
		t.Errorf("alice tasks leaked: %d/%d %v", len(recs), total, err)
	}
	if _, total, err := st.ListTasks(ctx, evil, ListQuery{}); err != nil || total != 1 {
		t.Errorf("evil tasks=%d %v", total, err)
	}
	if pushes, err := st.ListPushConfigs(ctx, "alice", "t1"); err != nil || len(pushes) != 1 || pushes[0].Config.ID != "p1" {
		t.Errorf("alice pushes leaked: %d %v", len(pushes), err)
	}
	if !errors.Is(st.DeletePushConfig(ctx, evil, "t1", "p1"), ErrNotFound) {
		t.Fatal("evil deleted alice push")
	}
	if _, err := st.GetPushConfig(ctx, evil, "t1", "p1"); !errors.Is(err, ErrNotFound) {
		t.Fatal("evil read alice push")
	}
}

func TestStoreOwnerKeyDelimiterNoLeak(t *testing.T) {
	for _, ctor := range storeConstructors(t)[:2] {
		t.Run(ctor.name, func(t *testing.T) { checkOwnerKeyDelimiterNoLeak(t, ctor.new(t)) })
	}
}

func checkBackendErrorGeneric(t *testing.T, op string, seed func(Store) string, call func(*harness, string) (int, *env, []byte)) {
	t.Helper()
	inner, id := NewMemoryStore(), ""
	if seed != nil {
		id = seed(inner)
	}
	h := newHarness(t, func(c *Config) { c.Store, c.Push.AllowPrivate = &bombStore{Store: inner, op: op}, true })
	status, e, raw := call(h, id)
	if status != http.StatusOK || e == nil || e.Error == nil || e.Error.Code != CodeInternalError || e.Error.Message != "internal error" {
		t.Fatalf("status=%d env=%+v raw=%s", status, e, raw)
	}
	for _, secret := range []string{"hunter2", "10.0.0.5", "pq:"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("leaked %q in %s", secret, raw)
		}
	}
}

func TestStoreBackendErrorsAreGeneric(t *testing.T) {
	seed := func(inner Store, state string, withPush bool) string {
		id := "t-" + state
		mustOK(t, inner.CreateTask(context.Background(), rec("alice", id, state, t0)))
		if withPush {
			_ = inner.CreatePushConfig(context.Background(), &PushConfigRecord{Config: PushNotificationConfig{ID: "pc", TaskID: id, URL: "https://h/x"}, Owner: "alice", CreatedAt: t0})
		}
		return id
	}
	sendParams := func(id string) map[string]any {
		msg := map[string]any{"role": "ROLE_USER", "parts": []any{map[string]any{"text": "hi"}}}
		if id != "" {
			msg["taskId"] = id
		}
		return map[string]any{"message": msg}
	}
	for _, s := range []struct {
		name, op string
		seed     func(Store) string
		call     func(*harness, string) (int, *env, []byte)
	}{
		{"send new task", "CreateTask", nil, func(h *harness, _ string) (int, *env, []byte) {
			return h.call("alice", MethodSendMessage, sendParams(""))
		}},
		{"send resume", "UpdateTask", func(st Store) string { return seed(st, "TASK_STATE_INPUT_REQUIRED", false) }, func(h *harness, id string) (int, *env, []byte) {
			return h.call("alice", MethodSendMessage, sendParams(id))
		}},
		{"GetTask", "GetTask", func(st Store) string { return seed(st, "TASK_STATE_WORKING", false) }, func(h *harness, id string) (int, *env, []byte) {
			return h.call("alice", MethodGetTask, map[string]any{"id": id})
		}},
		{"ListTasks", "ListTasks", nil, func(h *harness, _ string) (int, *env, []byte) { return h.call("alice", MethodListTasks, struct{}{}) }},
		{"CancelTask", "GetTask", func(st Store) string { return seed(st, "TASK_STATE_WORKING", false) }, func(h *harness, id string) (int, *env, []byte) {
			return h.call("alice", MethodCancelTask, map[string]any{"id": id})
		}},
		{"SubscribeToTask", "GetTask", func(st Store) string { return seed(st, "TASK_STATE_WORKING", false) }, func(h *harness, id string) (int, *env, []byte) {
			return h.call("alice", MethodSubscribeToTask, map[string]any{"id": id})
		}},
		{"push create", "CreatePushConfig", func(st Store) string { return seed(st, "TASK_STATE_WORKING", false) }, func(h *harness, id string) (int, *env, []byte) {
			return h.call("alice", MethodCreateTaskPushNotificationConfig, map[string]any{"taskId": id, "url": "https://127.0.0.1:9/hook", "id": "p9"})
		}},
		{"push get", "GetPushConfig", func(st Store) string { return seed(st, "TASK_STATE_WORKING", true) }, func(h *harness, id string) (int, *env, []byte) {
			return h.call("alice", MethodGetTaskPushNotificationConfig, map[string]any{"taskId": id, "id": "pc"})
		}},
		{"push list", "ListPushConfigs", func(st Store) string { return seed(st, "TASK_STATE_WORKING", true) }, func(h *harness, id string) (int, *env, []byte) {
			return h.call("alice", MethodListTaskPushNotificationConfigs, map[string]any{"taskId": id})
		}},
		{"push delete", "DeletePushConfig", func(st Store) string { return seed(st, "TASK_STATE_WORKING", true) }, func(h *harness, id string) (int, *env, []byte) {
			return h.call("alice", MethodDeleteTaskPushNotificationConfig, map[string]any{"taskId": id, "id": "pc"})
		}},
	} {
		t.Run(s.name, func(t *testing.T) { checkBackendErrorGeneric(t, s.op, s.seed, s.call) })
	}
}

func TestStoreWriteFailureSettlesGeneric(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Store = &bombStore{Store: NewMemoryStore(), op: "UpdateTask", once: true} })
	task := h.send("alice")
	if task.Status.State != TaskStateFailed || statusText(task) != "skill handler failed" {
		t.Fatalf("state=%s msg=%q", task.Status.State, statusText(task))
	}
	_, e, raw := h.call("alice", MethodGetTask, map[string]any{"id": task.ID})
	if e.Error != nil {
		t.Fatal(e.Error)
	}
	for _, secret := range []string{"hunter2", "10.0.0.5", "pq:"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("leaked %q", secret)
		}
	}
}

func TestTrimPushConfigsKeepsTheNewest(t *testing.T) {
	for _, c := range storeConstructors(t) {
		t.Run(c.name, func(t *testing.T) {
			st, ctx, base := c.new(t), context.Background(), time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
			pfx := fmt.Sprintf("tp%d-", time.Now().UnixNano())
			owner, other, task := pfx+"alice", pfx+"bob", pfx+"t1"
			add := func(owner, id string, minute int) {
				t.Helper()
				mustOK(t, st.CreatePushConfig(ctx, &PushConfigRecord{Config: PushNotificationConfig{ID: id, TaskID: task, URL: "https://example.com/hook"}, Owner: owner, CreatedAt: base.Add(time.Duration(minute) * time.Minute)}))
			}
			for id, minute := range map[string]int{"c3": 0, "c1": 1, "c4": 2, "c2": 2} {
				add(owner, id, minute)
			}
			add(other, "c0", 0)
			trim := st.(RetentionTrimmer)
			for _, keep := range []int{-1, 4, 9} {
				mustOK(t, trim.TrimPushConfigs(ctx, owner, task, keep))
				assertPushConfigCount(t, st, ctx, owner, task, 4)
			}
			mustOK(t, trim.TrimPushConfigs(ctx, owner, task, 2))
			left, err := st.ListPushConfigs(ctx, owner, task)
			if err != nil || len(left) != 2 || left[0].Config.ID != "c2" || left[1].Config.ID != "c4" {
				t.Fatalf("configs after trim = %+v, %v; want the newest two, c2 then c4", left, err)
			}
			assertPushConfigCount(t, st, ctx, other, task, 1)
			mustOK(t, trim.TrimPushConfigs(ctx, owner, task, 0))
			assertPushConfigCount(t, st, ctx, owner, task, 0)
		})
	}
}
