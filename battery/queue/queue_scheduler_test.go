package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/cron"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

type recordQueue struct {
	mu   sync.Mutex
	jobs []Job
}

func (r *recordQueue) Enqueue(_ context.Context, j Job) error {
	r.mu.Lock()
	r.jobs = append(r.jobs, j)
	r.mu.Unlock()
	return nil
}
func (r *recordQueue) Dequeue(_ context.Context, _ ...string) (Job, error) { return Job{}, ErrNoJob }
func (r *recordQueue) Ack(_ context.Context, _ Job) error                  { return nil }
func (r *recordQueue) Nack(_ context.Context, _ Job) error                 { return nil }
func (r *recordQueue) Close() error                                        { return nil }
func (r *recordQueue) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.jobs)
}
func (r *recordQueue) capturedJobs() []Job {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.jobs)
}

type timedQueue struct {
	recordQueue
	at []time.Time
}

func (q *timedQueue) Enqueue(ctx context.Context, j Job) error {
	q.mu.Lock()
	q.at = append(q.at, time.Now())
	q.mu.Unlock()
	return q.recordQueue.Enqueue(ctx, j)
}

type editingQueue struct{ Queue }

func (editingQueue) Enqueue(_ context.Context, job Job) error { job.Payload[0] = '!'; return nil }

func newTestSched(t *testing.T, qs ...Queue) *Scheduler {
	t.Helper()
	s := NewScheduler(qs...)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func readScheduleOptions(t *testing.T, db *sql.DB, q *DBQueue, id string) (lane string, priority, maxAttempts int) {
	t.Helper()
	mustf(t, db.QueryRow("SELECT lane, priority, max_attempts FROM "+q.schedulerSchedulesTable()+" WHERE id=$1", id).Scan(&lane, &priority, &maxAttempts), "read schedule %q", id)
	return
}

func scheduleTableColumns(t *testing.T, db *sql.DB, q *DBQueue) map[string]struct{} {
	t.Helper()
	rows := mustVal(db.Query("PRAGMA table_info(" + q.schedulerSchedulesTable() + ")"))(t)
	defer rows.Close()
	out := map[string]struct{}{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dflt any
		must(t, rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk))
		out[name] = struct{}{}
	}
	must(t, rows.Err())
	return out
}

func TestCatchUpKeepsOnlyLimitTicks(t *testing.T) {
	parsed := mustVal(cron.Parse("* * * * *"))(t)
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	for _, limit := range []int{1, 3, 5} {
		ticks := mustVal(firesInRange(parsed, time.UTC, now.Add(-10*24*time.Hour), now, limit))(t)
		wantEq(t, len(ticks), limit, "ticks len")
		wantTrue(t, cap(ticks) <= limit, "cap=%d > limit=%d", cap(ticks), limit)
		for i, tk := range ticks {
			wantTrue(t, tk.Equal(now.Add(-time.Duration(limit-1-i)*time.Minute)), "tick %d = %v", i, tk)
		}
	}
	ticks := mustVal(firesInRange(parsed, time.UTC, now.Add(-2*time.Minute), now, 5))(t)
	wantTrue(t, len(ticks) == 3 && ticks[0].Equal(now.Add(-2*time.Minute)) && ticks[2].Equal(now), "short range: %v", ticks)
}

func TestWildcardCronRunsThroughDST(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skipf("zone: %v", err)
	}
	utc := func(mo time.Month, d, h, m int) time.Time { return time.Date(2026, mo, d, h, m, 0, 0, time.UTC) }
	for _, c := range []struct {
		spec     string
		from, to time.Time
		want     []time.Time
	}{
		{"*/30 * * * *", utc(11, 1, 4, 0), utc(11, 1, 7, 30), []time.Time{utc(11, 1, 4, 0), utc(11, 1, 4, 30), utc(11, 1, 5, 0), utc(11, 1, 5, 30), utc(11, 1, 6, 0), utc(11, 1, 6, 30), utc(11, 1, 7, 0), utc(11, 1, 7, 30)}},
		{"*/30 1 * * *", utc(11, 1, 4, 0), utc(11, 1, 7, 30), []time.Time{utc(11, 1, 5, 0), utc(11, 1, 5, 30), utc(11, 1, 6, 0), utc(11, 1, 6, 30)}},
		{"15 * * * *", utc(3, 8, 6, 0), utc(3, 8, 8, 0), []time.Time{utc(3, 8, 6, 15), utc(3, 8, 7, 15)}},
	} {
		parsed := mustVal(cron.Parse(c.spec))(t)
		got := mustVal(firesInRange(parsed, loc, c.from, c.to, 100))(t)
		checkTrue(t, slices.EqualFunc(got, c.want, time.Time.Equal), "%q fires %v, want %v", c.spec, got, c.want)
	}
}

func TestDurableCronRareSpecRegisters(t *testing.T) {
	s := dstScheduler(t, "rare")
	must(t, s.Cron("leap-sunday", "0 0 29 2 */7").Job("job", nil).RegisterAt(time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC)))
	var next time.Time
	must(t, s.queue.db.QueryRow("SELECT next_run FROM "+s.queue.schedulerSchedulesTable()).Scan(&next))
	wantTrue(t, next.Equal(time.Date(2032, 2, 29, 0, 0, 0, 0, time.UTC)), "next_run=%s", next)
}

func TestSchedulerCronFiresAtNextTick(t *testing.T) {
	rq := &recordQueue{}
	sched := newTestSched(t, rq)
	must(t, sched.Cron("0 2 * * *").Job("nightly", nil).RegisterAt(time.Date(2026, 6, 8, 1, 30, 0, 0, time.UTC)))
	for _, step := range []struct {
		at   time.Time
		want int
	}{
		{time.Date(2026, 6, 8, 1, 59, 0, 0, time.UTC), 0},
		{time.Date(2026, 6, 8, 2, 0, 0, 0, time.UTC), 1},
		{time.Date(2026, 6, 8, 23, 0, 0, 0, time.UTC), 1},
		{time.Date(2026, 6, 9, 2, 0, 0, 0, time.UTC), 2},
	} {
		sched.dispatchDue(context.Background(), step.at)
		wantEq(t, rq.count(), step.want, step.at.String())
	}
}

func TestSchedulerCronRejectsBadSpec(t *testing.T) {
	wantTrue(t, newTestSched(t, &recordQueue{}).Cron("not a cron").Job("x", nil).Register() != nil, "expected error")
}

func TestSchedulerEveryStillWorks(t *testing.T) {
	rq := &recordQueue{}
	sched := newTestSched(t, rq)
	must(t, sched.Every(time.Hour).Job("hourly", nil).Register())
	sched.dispatchDue(context.Background(), time.Now().Add(2*time.Hour))
	wantEq(t, rq.count(), 1)
}

func TestCronThatNeverFiresIsRefused(t *testing.T) {
	rq := &recordQueue{}
	sched := newTestSched(t, rq)
	wantTrue(t, sched.Cron("0 0 30 2 *").Job("never", nil).Register() != nil, "accepted never-firing spec")
	sched.dispatchDue(context.Background(), time.Now())
	wantEq(t, rq.count(), 0)
}

func TestDurableCronNeverFiringRefused(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q := newDurableTestQueue(t, db)
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "never"}))(t)
	wantTrue(t, s.Cron("never", "0 0 30 2 *").Job("email", nil).RegisterAt(time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)) != nil, "accepted never-firing spec")
	var count int
	must(t, db.QueryRow("SELECT COUNT(*) FROM "+q.schedulerSchedulesTable()).Scan(&count))
	wantEq(t, count, 0)
}

func TestCronLongGapKeepsNextRun(t *testing.T) {
	rq := &recordQueue{}
	sched := newTestSched(t, rq)
	must(t, sched.Cron("0 0 29 2 *").Job("leap", nil).RegisterAt(time.Date(2096, 1, 1, 0, 0, 0, 0, time.UTC)))
	fire := time.Date(2096, 2, 29, 0, 0, 0, 0, time.UTC)
	sched.dispatchDue(context.Background(), fire)
	sched.dispatchDue(context.Background(), fire.Add(time.Minute))
	wantEq(t, rq.count(), 1)
	sched.mu.Lock()
	next := sched.schedules[0].NextRun
	sched.mu.Unlock()
	wantTrue(t, next.Equal(time.Date(2104, 2, 29, 0, 0, 0, 0, time.UTC)), "NextRun=%s", next)
}

func TestIntervalAtZeroTimeStillFires(t *testing.T) {
	rq := &recordQueue{}
	sched := newTestSched(t, rq)
	must(t, sched.Every(0).Job("tick", nil).RegisterAt(time.Time{}))
	sched.dispatchDue(context.Background(), time.Now())
	wantEq(t, rq.count(), 1)
}

func TestSchedulerDeployShape(t *testing.T) {
	deploytest.Run(t, NewScheduler(), deploytest.Grid(
		[]string{deploytest.Refuse},
		[]string{deploytest.Warn},
		[]string{deploytest.Refuse, deploytest.Warn},
	))
}

func TestSchedulerAsksItsQueues(t *testing.T) {
	q := newTestMemQueue(t, 1)
	deploytest.Run(t, NewScheduler(q), []deploytest.Case{
		{Shape: deploy.Shape{Replicas: 1, ScaleToZero: true}, Want: []string{deploytest.Warn, deploytest.Refuse}},
		{Shape: deploy.Shape{Replicas: 1, Disk: deploy.Persistent}, Want: nil},
	})
}

func TestInMemorySchedulerCronAcrossDST(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skipf("tzdata unavailable: %v", err)
	}
	lh, err := time.LoadLocation("Australia/Lord_Howe")
	if err != nil {
		t.Skipf("tzdata unavailable: %v", err)
	}
	utc := func(mo time.Month, d, h, m int) time.Time { return time.Date(2026, mo, d, h, m, 0, 0, time.UTC) }
	for _, c := range []struct {
		name, spec string
		loc        *time.Location
		start, end time.Time
		want       []time.Time
	}{
		{"NY fall-back", "30 1 * * *", ny, utc(11, 1, 4, 0), utc(11, 1, 9, 0), []time.Time{utc(11, 1, 5, 30)}},
		{"NY spring-forward", "30 2 * * *", ny, utc(3, 8, 5, 0), utc(3, 8, 9, 0), []time.Time{utc(3, 8, 7, 0)}},
		{"Lord Howe fall-back", "45 1 * * *", lh, utc(4, 4, 13, 0), utc(4, 4, 17, 0), []time.Time{utc(4, 4, 14, 45)}},
		{"Lord Howe spring-forward", "15 2 * * *", lh, utc(10, 3, 14, 0), utc(10, 3, 17, 0), []time.Time{utc(10, 3, 15, 30)}},
		{"UTC", "30 1 * * *", time.UTC, utc(11, 1, 0, 0), utc(11, 2, 0, 0), []time.Time{utc(11, 1, 1, 30)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rq := &recordQueue{}
			s := newTestSched(t, rq)
			must(t, s.Cron(c.spec).Job("j", nil).RegisterAt(c.start.In(c.loc)))
			var fired []time.Time
			for now := c.start; now.Before(c.end); now = now.Add(time.Minute) {
				before := rq.count()
				s.dispatchDue(context.Background(), now.In(c.loc))
				if rq.count() != before {
					fired = append(fired, now)
				}
			}
			checkTrue(t, slices.EqualFunc(fired, c.want, time.Time.Equal), "%s fired %v, want %v", c.spec, fired, c.want)
		})
	}
}

type eraseParitySite struct {
	register  func(id, user string, base time.Time) error
	tick      func(now time.Time) error
	schedules func() []string
}

func openEraseParitySite(t *testing.T, name string, q *DBQueue) eraseParitySite {
	if name == "memory" {
		s := newTestSched(t, q)
		return eraseParitySite{
			register: func(_, user string, base time.Time) error {
				return s.Every(time.Minute).Job("digest", map[string]string{"to": user}).UserID(user).RegisterAt(base)
			},
			tick: func(now time.Time) error { s.dispatchDue(context.Background(), now); return nil },
			schedules: func() []string {
				s.mu.Lock()
				defer s.mu.Unlock()
				var users []string
				for _, sch := range s.schedules {
					users = append(users, sch.UserID)
				}
				slices.Sort(users)
				return users
			},
		}
	}
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "erase-parity"}))(t)
	return eraseParitySite{
		register: func(id, user string, base time.Time) error {
			return s.Every(id, time.Minute).Job("digest", map[string]string{"to": user}).UserID(user).RegisterAt(base)
		},
		tick: func(now time.Time) error { return s.RunOnce(context.Background(), now) },
		schedules: func() []string {
			return sqltest.Column(t, q.db, "SELECT user_id FROM "+q.schedulerSchedulesTable()+" ORDER BY user_id")
		},
	}
}

func TestSchedulerEraseParity(t *testing.T) {
	base := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	for _, name := range []string{"memory", "durable"} {
		t.Run(name, func(t *testing.T) {
			db := openDurableSchedulerDB(t)
			q := newDurableTestQueue(t, db)
			site := openEraseParitySite(t, name, q)
			owners := func() []string { return sqltest.Column(t, db, "SELECT user_id FROM "+q.qt()+" ORDER BY user_id") }
			for _, user := range []string{"u1", "u2"} {
				must(t, site.register("digest-"+user, user, base))
			}
			must(t, site.tick(base.Add(time.Minute)))
			wantTrue(t, slices.Equal(owners(), []string{"u1", "u2"}), "owners=%v", owners())
			_ = mustVal(framework.NewApp(framework.WithDB(db)).EraseUserData(context.Background(), "u1"))(t)
			checkTrue(t, slices.Equal(owners(), []string{"u2"}), "owners=%v", owners())
			checkTrue(t, slices.Equal(site.schedules(), []string{"u2"}), "schedules=%v", site.schedules())
			must(t, site.tick(base.Add(2*time.Minute)))
			got := owners()
			checkTrue(t, !slices.Contains(got, "u1") && slices.Contains(got, "u2"), "owners=%v", got)
		})
	}
}

func TestSchedulesExportPayload(t *testing.T) {
	for _, table := range []string{"queue_jobs", "export_jobs"} {
		t.Run(table, func(t *testing.T) {
			_, q := openDBQueueOpts(t, WithWorkers(0), WithTable(table))
			s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{}))(t)
			must(t, s.Every("mail", time.Hour).Job("mail", map[string]any{"email": "person@example.com"}).UserID("alice").Register())
			dir := t.TempDir()
			must(t, framework.NewApp(framework.WithDB(q.db)).ExportData(context.Background(), dir))
			name := datexport.ScopedName("queue_scheduler_schedules", q.schedulerName("_scheduler_schedules"))
			data := string(mustVal(os.ReadFile(filepath.Join(dir, name+".ndjson")))(t))
			wantContains(t, data, "person@example.com")
			wantContains(t, data, "alice")
		})
	}
}

func TestSchedulerRefusesSubMillisecondInterval(t *testing.T) {
	for _, d := range []time.Duration{time.Nanosecond, 5, time.Microsecond, time.Millisecond - 1, -time.Second} {
		rq := &recordQueue{}
		s := newTestSched(t, rq)
		checkTrue(t, s.Every(d).Job("tick", nil).Register() != nil, "Every(%s) registered", d)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		s.Start(ctx)
		cancel()
		checkEq(t, rq.count(), 0, d.String())
	}
	s := newTestSched(t, &recordQueue{})
	for _, d := range []time.Duration{0, time.Millisecond, time.Second} {
		checkEq(t, s.Every(d).Job("ok", nil).Register(), nil, d.String())
	}
}

func TestSchedulerFiresEveryIntervalOnTime(t *testing.T) {
	for _, tc := range []struct {
		name      string
		intervals []time.Duration
		span      time.Duration
	}{
		{"90s alone", []time.Duration{90 * time.Second}, 30 * time.Minute},
		{"61s alone", []time.Duration{61 * time.Second}, 61 * time.Minute},
		{"60s beside 45s", []time.Duration{time.Minute, 45 * time.Second}, 30 * time.Minute},
		{"5m alone", []time.Duration{5 * time.Minute}, time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rq := &timedQueue{}
				s := newTestSched(t, rq)
				start, types := time.Now(), []string{"watched", "other"}
				for i, iv := range tc.intervals {
					must(t, s.Every(iv).Job(types[i], nil).Register())
				}
				go s.Start(t.Context())
				time.Sleep(tc.span + time.Second)
				synctest.Wait()
				got := 0
				rq.mu.Lock()
				for i, j := range rq.jobs {
					if j.Type == "watched" {
						got++
						checkEq(t, rq.at[i].Sub(start), time.Duration(got)*tc.intervals[0], "fire time")
					}
				}
				rq.mu.Unlock()
				wantEq(t, got, int(tc.span/tc.intervals[0]), "fire count")
			})
		})
	}
}

func TestNextIntervalRunSkipsMissedRuns(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range [][2]time.Duration{{0, 90 * time.Second}, {time.Second, 90 * time.Second}, {90 * time.Second, 180 * time.Second}, {200 * time.Second, 270 * time.Second}} {
		checkEq(t, nextIntervalRun(base, 90*time.Second, base.Add(tc[0])).Sub(base), tc[1])
	}
	now := base.Add(time.Hour)
	checkTrue(t, nextIntervalRun(base, 0, now).Equal(now), "zero interval")
}

func TestSchedulerFiresJobsRegisteredAfterStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := &recordQueue{}
		sched := newTestSched(t, q)
		go sched.Start(t.Context())
		time.Sleep(30 * time.Millisecond)
		must(t, sched.Every(20*time.Millisecond).Job("late", nil).Register())
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if q.count() > 0 {
				return
			}
		}
		t.Fatal("job registered after Start never fired")
	})
}

func TestSchedulerNextWakeBounds(t *testing.T) {
	sched := newTestSched(t, &recordQueue{})
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	wantEq(t, sched.nextWake(now), time.Minute)
	must(t, sched.Every(24*time.Hour).Job("slow", nil).RegisterAt(now))
	wantEq(t, sched.nextWake(now), time.Minute)
	must(t, sched.Every(5*time.Second).Job("fast", nil).RegisterAt(now))
	wantEq(t, sched.nextWake(now), 5*time.Second)
	wantEq(t, sched.nextWake(now.Add(time.Hour)), minSchedulerWake)
	sched2 := newTestSched(t, &recordQueue{})
	must(t, sched2.Every(0).Job("each-pass", nil).RegisterAt(now))
	wantEq(t, sched2.nextWake(now), time.Minute)
}

func TestSchedulePayloadMarshalError(t *testing.T) {
	for name, payload := range map[string]any{"nan": map[string]float64{"ratio": math.NaN()}, "channel": make(chan int)} {
		t.Run(name, func(t *testing.T) {
			s := NewScheduler()
			wantTrue(t, s.Every(time.Minute).Job("report", payload).Register() != nil, "accepted unmarshalable payload")
			wantEq(t, len(s.schedules), 0)
		})
	}
	must(t, NewScheduler().Every(time.Minute).Job("report", math.NaN()).Job("report", map[string]int{"n": 1}).Register())
}

func TestSecondJobCallWithNilPayloadClearsTheFirst(t *testing.T) {
	s := NewScheduler()
	must(t, s.Every(time.Minute).Job("report", map[string]int{"n": 1}).Job("cleanup", nil).RegisterAt(time.Now()))
	wantEq(t, len(s.schedules), 1)
	wantEq(t, len(s.schedules[0].Payload), 0)
}

func TestScheduledPayloadIsIndependentAcrossQueuesAndRuns(t *testing.T) {
	rec := &recordQueue{}
	s := newTestSched(t, editingQueue{}, rec)
	base := time.Now()
	must(t, s.Every(time.Second).Job("mail", `"queued"`).RegisterAt(base))
	s.dispatchDue(t.Context(), base.Add(time.Second))
	s.dispatchDue(t.Context(), base.Add(2*time.Second))
	wantEq(t, len(rec.jobs), 2)
	for _, j := range rec.jobs {
		wantEq(t, string(j.Payload), `"queued"`)
	}
}

func TestSchedulerCopiesPayloadOnRegister(t *testing.T) {
	const want = `{"value":"original"}`
	for _, name := range []string{"bytes", "raw-message"} {
		t.Run(name, func(t *testing.T) {
			buf := []byte(want)
			var payload any = buf
			if name == "raw-message" {
				payload = json.RawMessage(buf)
			}
			q := &recordQueue{}
			s := newTestSched(t, q)
			must(t, s.Every(time.Minute).Job("email", payload).Register())
			copy(buf, `{"value":"modified"}`)
			s.dispatchDue(context.Background(), time.Now().Add(time.Minute))
			wantEq(t, len(q.jobs), 1)
			wantEq(t, string(q.jobs[0].Payload), want)
		})
	}
}

func TestSchedulerAcceptsEmptyAndNonJSONPayloads(t *testing.T) {
	base := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		payload any
		want    json.RawMessage
	}{
		{name: "nil"},
		{name: "nil-bytes", payload: []byte(nil)},
		{name: "nil-raw-message", payload: json.RawMessage(nil)},
		{name: "empty-bytes", payload: []byte{}, want: json.RawMessage{}},
		{name: "empty-raw-message", payload: json.RawMessage{}, want: json.RawMessage{}},
		{name: "empty-string", payload: "", want: json.RawMessage{}},
		{name: "non-json-bytes", payload: []byte("not JSON"), want: json.RawMessage("not JSON")},
		{name: "non-json-raw-message", payload: json.RawMessage("not JSON"), want: json.RawMessage("not JSON")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &recordQueue{}
			s := newTestSched(t, q)
			must(t, s.Every(time.Minute).Job("email", tc.payload).RegisterAt(base))
			s.dispatchDue(context.Background(), base.Add(time.Minute))
			wantEq(t, len(q.jobs), 1)
			got := q.jobs[0].Payload
			wantTrue(t, string(got) == string(tc.want) && (got == nil) == (tc.want == nil), "got=%#v want=%#v", got, tc.want)
		})
	}
}

func TestEmptyPayloadMeansNull(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload any
	}{{"nil-bytes", []byte(nil)}, {"empty-bytes", []byte{}}, {"empty-string", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			db := openDurableSchedulerDB(t)
			q := newDurableTestQueue(t, db)
			s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "empty-payload"}))(t)
			must(t, s.Every("empty-payload", time.Minute).Job("email", tc.payload).RegisterAt(time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)))
			var payload string
			must(t, db.QueryRow("SELECT payload FROM "+q.schedulerSchedulesTable()+" WHERE id=$1", "empty-payload").Scan(&payload))
			wantEq(t, payload, "null")
		})
	}
}

func TestSchedulerDispatchOwnsPayload(t *testing.T) {
	first, second := &recordQueue{}, &recordQueue{}
	s := newTestSched(t, first, second)
	const want = `{"v":"A"}`
	base := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	must(t, s.Every(time.Minute).Job("email", want).RegisterAt(base))
	s.dispatchDue(t.Context(), base.Add(time.Minute))
	wantTrue(t, len(first.jobs) == 1 && len(second.jobs) == 1, "first=%d second=%d", len(first.jobs), len(second.jobs))
	first.jobs[0].Payload[6] = 'Z'
	t.Run("other-queue", func(t *testing.T) { wantEq(t, string(second.jobs[0].Payload), want) })
	t.Run("next-tick", func(t *testing.T) {
		s.dispatchDue(t.Context(), base.Add(2*time.Minute))
		wantEq(t, len(first.jobs), 2)
		wantEq(t, string(first.jobs[1].Payload), want)
	})
}

func TestInMemorySchedulerCarriesOptionsToJob(t *testing.T) {
	rq := &recordQueue{}
	base := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	s := newTestSched(t, rq)
	must(t, s.Every(time.Minute).Job("digest", nil).Lane("bulk").Priority(7).MaxAttempts(5).RegisterAt(base))
	s.dispatchDue(context.Background(), base.Add(time.Minute))
	jobs := rq.capturedJobs()
	wantEq(t, len(jobs), 1)
	checkEq(t, jobs[0].Lane, "bulk")
	checkEq(t, jobs[0].Priority, 7)
	checkEq(t, jobs[0].MaxAttempts, 5)
}

func TestInMemorySchedulerOmittedOptionsDefault(t *testing.T) {
	rq := &recordQueue{}
	base := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	s := newTestSched(t, rq)
	must(t, s.Every(time.Minute).Job("digest", nil).RegisterAt(base))
	s.dispatchDue(context.Background(), base.Add(time.Minute))
	jobs := rq.capturedJobs()
	wantEq(t, len(jobs), 1)
	checkEq(t, jobs[0].Lane, "")
	checkEq(t, jobs[0].Priority, 0)
	checkEq(t, jobs[0].MaxAttempts, 3)
}

func TestDurableSchedulerCarriesOptionsToJob(t *testing.T) {
	db := sqltest.OpenMemory(t)
	q := mustVal(NewDBQueue(db))(t)
	base := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "opts", LeaseDuration: time.Minute}))(t)
	must(t, s.Every("digest", time.Minute).Job("send-digest", nil).Lane("bulk").Priority(9).MaxAttempts(2).RegisterAt(base))
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute)))
	jobs := pendingJobs(t, q)
	wantEq(t, len(jobs), 1)
	checkEq(t, jobs[0].Lane, "bulk")
	checkEq(t, jobs[0].Priority, 9)
	checkEq(t, jobs[0].MaxAttempts, 2)
	lane, pri, maxA := readScheduleOptions(t, db, q, "digest")
	checkTrue(t, lane == "bulk" && pri == 9 && maxA == 2, "persisted=%s/%d/%d", lane, pri, maxA)
}

func TestDurableSchedulerOmittedOptionsDefault(t *testing.T) {
	db := sqltest.OpenMemory(t)
	q := mustVal(NewDBQueue(db))(t)
	base := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "default-opts", LeaseDuration: time.Minute}))(t)
	must(t, s.Every("digest", time.Minute).Job("send-digest", nil).RegisterAt(base))
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute)))
	jobs := pendingJobs(t, q)
	wantEq(t, len(jobs), 1)
	checkEq(t, jobs[0].Lane, "")
	checkEq(t, jobs[0].Priority, 0)
	checkEq(t, jobs[0].MaxAttempts, 3)
}

func TestDurableSchedulerReregisterUpdatesOptionsKeepsWatermark(t *testing.T) {
	db := sqltest.OpenMemory(t)
	q := mustVal(NewDBQueue(db))(t)
	base := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "rereg", LeaseDuration: time.Minute}))(t)
	must(t, s.Every("digest", time.Minute).Job("send-digest", nil).Lane("bulk").Priority(1).MaxAttempts(2).RegisterAt(base))
	must(t, s.Every("digest", time.Minute).Job("send-digest", nil).Lane("urgent").Priority(8).MaxAttempts(6).RegisterAt(base.Add(2*time.Hour)))
	lane, pri, maxA := readScheduleOptions(t, db, q, "digest")
	wantTrue(t, lane == "urgent" && pri == 8 && maxA == 6, "got=%s/%d/%d", lane, pri, maxA)
	var nextRaw any
	must(t, db.QueryRow("SELECT next_run FROM "+q.schedulerSchedulesTable()+" WHERE id=$1", "digest").Scan(&nextRaw))
	nextRun := mustVal(query.ParseDBTime(nextRaw))(t)
	wantTrue(t, nextRun.UTC().Equal(base.Add(time.Minute).UTC()), "next_run=%s", nextRun)
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute)))
	jobs := pendingJobs(t, q)
	wantEq(t, len(jobs), 1)
	checkTrue(t, jobs[0].Lane == "urgent" && jobs[0].Priority == 8 && jobs[0].MaxAttempts == 6, "job=%+v", jobs[0])
}

func TestDurableSchedulerMigratesScheduleOptionsColumns(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q := newDurableTestQueue(t, db)
	must(t, err2(db.Exec(`CREATE TABLE queue_scheduler_schedules (
		id TEXT PRIMARY KEY, job_type TEXT NOT NULL, payload TEXT NOT NULL,
		interval_ns BIGINT NOT NULL DEFAULT 0, cron_spec TEXT NOT NULL DEFAULT '',
		next_run DATETIME NOT NULL, updated_at DATETIME NOT NULL, version BIGINT NOT NULL DEFAULT 0)`)))
	_ = mustVal(NewDurableScheduler(q, DurableSchedulerConfig{}))(t)
	cols := scheduleTableColumns(t, db, q)
	for _, want := range []string{"lane", "priority", "max_attempts"} {
		_, ok := cols[want]
		checkTrue(t, ok, "missing column %q", want)
	}
	_ = mustVal(NewDurableScheduler(q, DurableSchedulerConfig{}))(t)
}

func runScheduledBulkLaneCase(t *testing.T, workerLane, ownerID string, window time.Duration) (int32, *DBQueue) {
	t.Helper()
	db := openDurableSchedulerDB(t)
	q := mustVal(NewDBQueue(db, WithWorkers(0), WithDBLaneWorkers(workerLane, 1)))(t)
	ctx, cancel := context.WithTimeout(context.Background(), window)
	defer cancel()
	var ran atomic.Int32
	q.RegisterHandler("reindex", func(context.Context, Job) error { ran.Add(1); return nil })
	q.Start(ctx)
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: ownerID, LeaseDuration: time.Minute}))(t)
	now := time.Now().UTC()
	must(t, s.Every("bulk-reindex", time.Minute).Job("reindex", nil).Lane("bulk").RegisterAt(now.Add(-time.Hour)))
	must(t, s.RunOnce(ctx, now))
	if workerLane == "bulk" {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && ran.Load() == 0; time.Sleep(20 * time.Millisecond) {
		}
	} else {
		<-ctx.Done()
	}
	q.Close()
	return ran.Load(), q
}

func TestScheduledBulkLaneJobClaimedByBulkWorker(t *testing.T) {
	ran, _ := runScheduledBulkLaneCase(t, "bulk", "bulk-lane", 10*time.Second)
	wantEq(t, ran, int32(1), "bulk worker runs")
}

func TestScheduledBulkLaneJobNotClaimableByOtherLaneWorker(t *testing.T) {
	ran, q := runScheduledBulkLaneCase(t, "urgent", "no-bulk", 3*time.Second)
	wantEq(t, ran, int32(0), "urgent worker runs")
	stats := mustVal(q.Stats(context.Background()))(t)
	wantTrue(t, stats["pending"] >= 1, "pending=%d", stats["pending"])
}

func TestScheduleUserIDReachesErasure(t *testing.T) {
	ctx := context.Background()
	db := openDurableSchedulerDB(t)
	q := newDurableTestQueue(t, db)
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "erase"}))(t)
	base := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	for _, u := range []string{"u1", "u2"} {
		must(t, s.Every("digest-"+u, time.Minute).Job("digest", map[string]string{"to": u + "@example.com"}).UserID(u).RegisterAt(base))
	}
	must(t, s.RunOnce(ctx, base.Add(time.Minute)))
	wantTrue(t, slices.Equal(sqltest.Column(t, db, "SELECT user_id FROM "+q.qt()+" ORDER BY user_id"), []string{"u1", "u2"}), "setup owners")
	_ = mustVal(framework.NewApp(framework.WithDB(db)).EraseUserData(ctx, "u1"))(t)
	checkTrue(t, slices.Equal(sqltest.Column(t, db, "SELECT user_id FROM "+q.qt()), []string{"u2"}), "remaining jobs")
	checkTrue(t, slices.Equal(sqltest.Column(t, db, "SELECT id FROM "+q.schedulerSchedulesTable()), []string{"digest-u2"}), "remaining schedules")
}

func TestOldScheduleTableGainsUserID(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q := newDurableTestQueue(t, db)
	must(t, err2(db.Exec(`CREATE TABLE `+q.schedulerSchedulesTable()+` (
		id TEXT PRIMARY KEY, job_type TEXT NOT NULL, payload TEXT NOT NULL,
		interval_ns BIGINT NOT NULL DEFAULT 0, cron_spec TEXT NOT NULL DEFAULT '',
		next_run DATETIME NOT NULL, updated_at DATETIME NOT NULL)`)))
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{}))(t)
	must(t, s.Every("digest", time.Minute).Job("digest", nil).UserID("u1").RegisterAt(time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)))
	checkTrue(t, slices.Equal(sqltest.Column(t, db, "SELECT user_id FROM "+q.schedulerSchedulesTable()), []string{"u1"}), "user_id")
}

func TestInMemoryScheduleCarriesUserID(t *testing.T) {
	rq := &recordQueue{}
	s := newTestSched(t, rq)
	base := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	must(t, s.Every(time.Minute).Job("digest", nil).UserID("u1").RegisterAt(base))
	s.dispatchDue(context.Background(), base.Add(time.Minute))
	jobs := rq.capturedJobs()
	wantTrue(t, len(jobs) == 1 && jobs[0].UserID == "u1", "jobs=%+v", jobs)
}

func TestSchedulerEraseSweepsFedDBQueue(t *testing.T) {
	ctx := context.Background()
	db, q := openDBQueue(t, 0)
	s := newTestSched(t, q)
	base := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	for _, u := range []string{"u1", "u2"} {
		must(t, s.Every(time.Minute).Job("digest", map[string]string{"to": u}).UserID(u).RegisterAt(base))
	}
	s.dispatchDue(ctx, base.Add(time.Minute))
	_ = mustVal(s.eraseUser(ctx, "u1", false))(t)
	var u1, u2 int
	must(t, db.QueryRow(`SELECT COALESCE(SUM(CASE WHEN user_id='u1' THEN 1 ELSE 0 END),0), COALESCE(SUM(CASE WHEN user_id='u2' THEN 1 ELSE 0 END),0) FROM queue_jobs`).Scan(&u1, &u2))
	wantTrue(t, u1 == 0 && u2 == 1, "u1=%d u2=%d", u1, u2)
}

func TestRedisStartNegativeIntervalPanics(t *testing.T) {
	defer func() { wantTrue(t, recover() != nil, "expected panic for negative interval") }()
	(&RedisQueue{}).Start(context.Background(), -time.Second)
}

func TestRedisStartZeroIntervalDoesNotPanic(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	(&RedisQueue{}).Start(ctx, 0)
}
