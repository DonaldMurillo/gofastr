package outbox

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/backoff"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func claimOne(t *testing.T, o *Outbox, who string) claimedDelivery {
	t.Helper()
	got, err := o.claimDeliveries(context.Background())
	if err != nil || len(got) != 1 {
		t.Fatalf("%s claim: %v (len %d), want 1", who, err, len(got))
	}
	return got[0]
}

func storedLease(t *testing.T, db *sql.DB, o *Outbox, id string) *time.Time {
	t.Helper()
	var raw any
	if err := db.QueryRow(fmt.Sprintf(`SELECT claimed_until FROM %s WHERE row_id = $1 AND consumer = 'c'`, o.qd()), id).Scan(&raw); err != nil {
		t.Fatalf("read claimed_until: %v", err)
	}
	ts, err := outboxTimePtr(raw)
	if err != nil {
		t.Fatalf("decode claimed_until: %v", err)
	}
	return ts
}

func parentStatus(t *testing.T, db *sql.DB, o *Outbox, id string) string {
	t.Helper()
	var st string
	if err := db.QueryRow("SELECT status FROM "+o.qt()+" WHERE id = $1", id).Scan(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func runBusySettleArm(t *testing.T, arm, want string) {
	ctx := context.Background()
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(filepath.Join(t.TempDir(), "busy.db"))+"?_busy_timeout=1&_journal_mode=WAL")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(3)
	grace := time.Hour
	if arm == "abandoned" {
		grace = 0
	}
	o, err := New(db, WithHandlerGrace(grace))
	if err != nil {
		t.Fatal(err)
	}
	id := appendCommitted(t, db, o, "t")
	if _, err := o.expandDeliveries(ctx); err != nil {
		t.Fatal(err)
	}
	claim := claimOne(t, o, "worker")
	blocker, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	if _, err := blocker.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	unlocked := make(chan error, 1)
	time.AfterFunc(75*time.Millisecond, func() {
		_, err := blocker.ExecContext(ctx, "ROLLBACK")
		unlocked <- err
	})
	switch arm {
	case "dispatched":
		o.markDeliveryDispatched(ctx, claim)
	case "retry":
		o.markDeliveryFailure(ctx, claim, errors.New("retry"))
	case "dead":
		claim.Attempts = o.maxAttempts
		o.markDeliveryFailure(ctx, claim, errors.New("dead"))
	case "unhandled", "abandoned":
		o.requeueNoHandler(ctx, claim)
	case "release":
		o.releaseUnstarted(ctx, []claimedDelivery{claim})
	}
	if err := <-unlocked; err != nil {
		t.Fatal(err)
	}
	if lease := storedLease(t, db, o, id); lease != nil {
		t.Fatalf("settle left lease active: %v", lease)
	}
	if got := findDelivery(t, mustDeliveries(t, o, id), "c"); got.Status != want {
		t.Fatalf("status=%s, want %s", got.Status, want)
	}
}

func TestDeliverySettlesRetrySQLiteBusy(t *testing.T) {
	arms := []struct{ arm, want string }{
		{"dispatched", "dispatched"},
		{"retry", "pending"},
		{"dead", "dead"},
		{"unhandled", "pending"},
		{"abandoned", "abandoned"},
		{"release", "pending"},
	}
	for _, tc := range arms {
		t.Run(tc.arm, func(t *testing.T) { runBusySettleArm(t, tc.arm, tc.want) })
	}
}

func TestNonPositivePollIntervalKeepsDefault(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Second} {
		_, o := openOutbox(t, WithPollInterval(d))
		if o.pollInterval != time.Second {
			t.Fatalf("WithPollInterval(%s): poll interval %s, want 1s", d, o.pollInterval)
		}
		o.StartRelay(context.Background())()
	}
}

func checkNonPositiveBatchAndAttempts(t *testing.T, open func(*testing.T, ...Option) (*sql.DB, *Outbox), n int) {
	db, o := open(t, WithBatchSize(n), WithMaxAttempts(n))
	if o.batchSize != 100 || o.maxAttempts != 10 {
		t.Errorf("batch %d, max attempts %d; want 100 and 10", o.batchSize, o.maxAttempts)
	}
	fail := true
	o.Consume("c", "t", func(context.Context, event.Event) error {
		if fail {
			fail = false
			return errors.New("transient")
		}
		return nil
	})
	id := appendCommitted(t, db, o, "t")
	ctx := context.Background()
	if got := o.pump(ctx); got != 1 {
		t.Fatalf("pump(%d) claimed %d, want 1", n, got)
	}
	if _, err := db.Exec("UPDATE " + o.qd() + " SET next_attempt_at = NULL"); err != nil {
		t.Fatal(err)
	}
	o.pump(ctx)
	if d := findDelivery(t, mustDeliveries(t, o, id), "c"); d.Status != "dispatched" {
		t.Fatalf("delivery %q after %d attempts (%s), want dispatched", d.Status, d.Attempts, d.LastError)
	}
}

func TestNonPositiveBatchAndAttemptsKeepDefaults(t *testing.T) {
	for _, dl := range outboxDialects {
		for _, n := range []int{0, -1} {
			t.Run(fmt.Sprintf("%s/%d", dl.name, n), func(t *testing.T) { checkNonPositiveBatchAndAttempts(t, dl.open, n) })
		}
	}
}

func checkLeaseCoversLongHandler(t *testing.T, open func(*testing.T, ...Option) (*sql.DB, *Outbox)) {
	db, o := open(t, WithHandlerTimeout(10*time.Minute))
	if min := o.handlerTimeout + o.settleTimeout; o.lease < min {
		t.Errorf("lease %s < budget %s", o.lease, min)
	}
	var mu sync.Mutex
	clock := time.Now().UTC().Truncate(time.Second)
	o.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	ctx := context.Background()
	var reclaimed []claimedDelivery
	runs := 0
	o.Consume("c", "t", func(context.Context, event.Event) error {
		runs++
		mu.Lock()
		clock = clock.Add(6 * time.Minute)
		mu.Unlock()
		var err error
		if reclaimed, err = o.claimDeliveries(ctx); err != nil {
			t.Errorf("concurrent claim: %v", err)
		}
		return nil
	})
	id := appendCommitted(t, db, o, "t")
	if n := o.pump(ctx); n != 1 {
		t.Fatalf("pump claimed %d, want 1", n)
	}
	if len(reclaimed) != 0 {
		t.Errorf("re-claimed %d deliveries mid-budget", len(reclaimed))
	}
	if d := findDelivery(t, mustDeliveries(t, o, id), "c"); d.Status != "dispatched" || d.Attempts != 1 || runs != 1 {
		t.Errorf("delivery %q attempts=%d runs=%d", d.Status, d.Attempts, runs)
	}
}

func TestLeaseCoversLongHandlerBudget(t *testing.T) {
	for _, dl := range outboxDialects {
		t.Run(dl.name, func(t *testing.T) { checkLeaseCoversLongHandler(t, dl.open) })
	}
}

func TestLeaseFloorSaturates(t *testing.T) {
	_, o := openOutbox(t, WithHandlerTimeout(time.Duration(1<<63-1)))
	if o.lease < o.handlerTimeout {
		t.Fatalf("lease %s < handler budget %s", o.lease, o.handlerTimeout)
	}
	if _, def := openOutbox(t); def.lease != 5*time.Minute {
		t.Fatalf("default lease = %s, want 5m", def.lease)
	}
}

func checkParentWaitsForLagging(t *testing.T, open func(*testing.T, ...Option) (*sql.DB, *Outbox)) {
	db, o := open(t)
	var bRuns atomic.Int32
	o.Consume("a", "t", noopHandler)
	o.Consume("b", "t", func(context.Context, event.Event) error {
		bRuns.Add(1)
		return nil
	})
	ctx := context.Background()
	id := appendCommitted(t, db, o, "t")
	if _, err := db.Exec("INSERT INTO "+o.qd()+" (row_id, consumer, status, attempts, created_at) VALUES ($1, 'a', 'pending', 0, $2)", id, o.now().UTC()); err != nil {
		t.Fatal(err)
	}
	o.processDelivery(ctx, claimOne(t, o, "a"))
	if err := o.sweepParents(ctx); err != nil {
		t.Fatal(err)
	}
	if st := parentStatus(t, db, o, id); st != "pending" {
		t.Fatalf("parent %q while b had none, want pending", st)
	}
	for range 3 {
		o.pump(ctx)
	}
	if bRuns.Load() != 1 || parentStatus(t, db, o, id) != "dispatched" {
		t.Fatalf("bRuns=%d parent=%q, want 1/dispatched", bRuns.Load(), parentStatus(t, db, o, id))
	}
}

func TestParentWaitsForLaggingConsumer(t *testing.T) {
	for _, dl := range outboxDialects {
		t.Run(dl.name, func(t *testing.T) { checkParentWaitsForLagging(t, dl.open) })
	}
}

func seedReplayRace(t *testing.T, db *sql.DB, o *Outbox) string {
	t.Helper()
	id := appendCommittedData(t, db, o, "t", nil)
	past := o.now().UTC().Add(-2 * time.Hour)
	if _, err := db.Exec("UPDATE "+o.qt()+" SET created_at=$1 WHERE id=$2", past, id); err != nil {
		t.Fatal(err)
	}
	for _, d := range []struct{ consumer, status string }{{"replayed", "dead"}, {"sibling", "pending"}} {
		if _, err := db.Exec("INSERT INTO "+o.qd()+" (row_id, consumer, status, attempts, last_error, created_at) VALUES ($1,$2,$3,1,'boom',$4)", id, d.consumer, d.status, past); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func assertPurgeKeepsChild(t *testing.T, o *Outbox, id string) {
	t.Helper()
	if err := o.purgeExpired(context.Background()); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if findRowMaybe(mustList(t, o, "", 0), id) == nil {
		t.Fatal("retention purged parent of a pending delivery")
	}
	if d := findDelivery(t, mustDeliveries(t, o, id), "replayed"); d.Status != "pending" {
		t.Fatalf("replayed delivery = %q, want pending", d.Status)
	}
}

func TestPGReplayRaceKeepsLiveChild(t *testing.T) {
	db, o := pgOutbox(t, WithRetention(time.Hour))
	db.SetMaxOpenConns(4)
	id := seedReplayRace(t, db, o)
	ctx := context.Background()
	o.beforeReplayCommit = func() {
		o.beforeReplayCommit = nil
		if _, err := db.Exec(`UPDATE `+o.qd()+` SET status='dispatched' WHERE row_id=$1 AND consumer='sibling'`, id); err != nil {
			t.Errorf("settle sibling: %v", err)
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		o.completeParent(cctx, id, "t")
	}
	if err := o.Replay(ctx, id); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if got := findRow(t, mustList(t, o, "", 0), id).Status; got != "dispatched" {
		t.Fatalf("parent = %q after race, want dispatched", got)
	}
	assertPurgeKeepsChild(t, o, id)
}

func TestPurgeKeepsPendingChild(t *testing.T) {
	db, o := openOutbox(t, WithRetention(time.Hour))
	id := seedReplayRace(t, db, o)
	if _, err := db.Exec("UPDATE "+o.qt()+" SET status='dispatched' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE "+o.qd()+" SET status='pending', attempts=0 WHERE row_id=$1 AND consumer='replayed'", id); err != nil {
		t.Fatal(err)
	}
	assertPurgeKeepsChild(t, o, id)
}

var replaySurfaces = []struct {
	name   string
	replay func(*Outbox, string) error
}{
	{"Replay", func(o *Outbox, id string) error { return o.Replay(context.Background(), id) }},
	{"ReplayConsumer", func(o *Outbox, id string) error { return o.ReplayConsumer(context.Background(), id, "svc") }},
}

func assertReplayRestartsGrace(t *testing.T, db *sql.DB, o *Outbox, replay func(*Outbox, string) error) {
	t.Helper()
	ctx := context.Background()
	id := appendCommittedData(t, db, o, "t", nil)
	past := o.now().UTC().Add(-2 * time.Hour)
	if _, err := db.Exec("UPDATE "+o.qt()+" SET status='dispatched', dispatched_at=$1, created_at=$1 WHERE id=$2", past, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO "+o.qd()+" (row_id, consumer, status, attempts, last_error, created_at) VALUES ($1,'svc','abandoned',1,'no consumer handler within grace',$2)", id, past); err != nil {
		t.Fatal(err)
	}
	if err := replay(o, id); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if n := o.pump(ctx); n != 1 {
		t.Fatalf("pump claimed %d deliveries, want 1", n)
	}
	d := findDelivery(t, mustDeliveries(t, o, id), "svc")
	if d.Status != "pending" || d.NextAttemptAt == nil || d.Attempts != 0 {
		t.Fatalf("replayed delivery = %+v, want pending with scheduled retry and 0 attempts", d)
	}
}

func TestReplayRestartsHandlerGrace(t *testing.T) {
	for _, s := range replaySurfaces {
		t.Run(s.name, func(t *testing.T) {
			db, o := openOutbox(t, WithHandlerGrace(time.Hour))
			assertReplayRestartsGrace(t, db, o, s.replay)
		})
	}
}

func TestPGReplayRestartsHandlerGrace(t *testing.T) {
	for _, s := range replaySurfaces {
		t.Run(s.name, func(t *testing.T) {
			db, o := pgOutbox(t, WithHandlerGrace(time.Hour))
			assertReplayRestartsGrace(t, db, o, s.replay)
		})
	}
}

func TestReplayPositionalBindings(t *testing.T) {
	for _, s := range replaySurfaces {
		t.Run(s.name, func(t *testing.T) {
			db := sqltest.OpenPositional(t)
			o, err := New(db, WithHandlerGrace(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			assertReplayRestartsGrace(t, db, o, s.replay)
		})
	}
}

func scrapeOutboxMetrics(o *Outbox) string {
	var buf bytes.Buffer
	o.MetricsCollector()(&buf)
	return buf.String()
}

func TestOutbox_MetricsCollector(t *testing.T) {
	db, o := openOutbox(t)
	ctx := context.Background()
	o.Consume("orders", "order.placed", noopHandler)
	if _, err := o.Append(ctx, db, "order.placed", map[string]any{"id": 1}); err != nil {
		t.Fatalf("append: %v", err)
	}
	if _, err := o.expandDeliveries(ctx); err != nil {
		t.Fatalf("expand: %v", err)
	}
	insertDelivery(t, db, o, "row-bill", "billing", "dead", 99, "")
	pending, dead, err := o.DeliveryCounts(ctx)
	if err != nil || pending["orders"] != 1 || dead["billing"] != 1 {
		t.Fatalf("DeliveryCounts = pending=%v dead=%v err=%v", pending, dead, err)
	}
	out := scrapeOutboxMetrics(o)
	for _, want := range []string{
		"# TYPE outbox_pending gauge",
		`outbox_pending{consumer="orders"} 1`,
		"# TYPE outbox_dead_letter_deliveries gauge",
		`outbox_dead_letter_deliveries{consumer="billing"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics output missing %q:\n%s", want, out)
		}
	}
}

func TestOutboxDeadLetterMetricIsAGauge(t *testing.T) {
	db, o := openOutbox(t)
	ctx := context.Background()
	insertDelivery(t, db, o, "row-1", "billing", "dead", 99, "")
	insertDelivery(t, db, o, "row-2", "billing", "dead", 99, "")
	out := scrapeOutboxMetrics(o)
	for _, want := range []string{"# TYPE outbox_dead_letter_deliveries gauge", `outbox_dead_letter_deliveries{consumer="billing"} 2`} {
		if !strings.Contains(out, want) {
			t.Fatalf("metrics output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "_total") || strings.Contains(out, " counter") {
		t.Fatalf("metric must be a gauge:\n%s", out)
	}
	if err := o.ReplayConsumer(ctx, "row-1", "billing"); err != nil {
		t.Fatal(err)
	}
	if out := scrapeOutboxMetrics(o); !strings.Contains(out, `outbox_dead_letter_deliveries{consumer="billing"} 1`) {
		t.Fatalf("after replay gauge should read 1:\n%s", out)
	}
}

func drainPump(o *Outbox, ctx context.Context, max int) {
	for range max {
		if o.pump(ctx) == 0 {
			break
		}
	}
}

func checkPumpShutdownRefundsUnstarted(t *testing.T, open func(*testing.T, ...Option) (*sql.DB, *Outbox)) {
	db, o := open(t, WithMaxAttempts(1))
	clock := time.Now().UTC().Truncate(time.Second)
	o.now = func() time.Time { return clock }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := map[string]int{}
	o.Consume("c", "t", func(_ context.Context, ev event.Event) error {
		ran[ev.ID]++
		cancel()
		return nil
	})
	ids := []string{appendCommitted(t, db, o, "t"), appendCommitted(t, db, o, "t"), appendCommitted(t, db, o, "t")}
	if n := o.pump(ctx); n != len(ids) {
		t.Fatalf("pump claimed %d, want %d", n, len(ids))
	}
	started := 0
	for _, id := range ids {
		if ran[id] > 0 {
			started++
		} else if d := findDelivery(t, mustDeliveries(t, o, id), "c"); d.Attempts != 0 || d.Status != "pending" {
			t.Errorf("unstarted %s: %q attempts=%d, want pending/0", id, d.Status, d.Attempts)
		}
	}
	if started != 1 {
		t.Fatalf("started=%d, want 1", started)
	}
	clock = clock.Add(o.lease + time.Second)
	if err := o.deadLetterExpiredExhaustedClaims(context.Background()); err != nil {
		t.Fatal(err)
	}
	drainPump(o, context.Background(), 2*len(ids))
	for _, id := range ids {
		if d := findDelivery(t, mustDeliveries(t, o, id), "c"); ran[id] != 1 || d.Status != "dispatched" || d.Attempts != 1 {
			t.Errorf("event %s: ran=%d status=%q attempts=%d", id, ran[id], d.Status, d.Attempts)
		}
	}
}

func TestPumpShutdownRefundsUnstarted(t *testing.T) {
	for _, dl := range outboxDialects {
		t.Run(dl.name, func(t *testing.T) { checkPumpShutdownRefundsUnstarted(t, dl.open) })
	}
}

func checkPumpShutdownRefundsInterrupted(t *testing.T, open func(*testing.T, ...Option) (*sql.DB, *Outbox)) {
	db, o := open(t, WithMaxAttempts(1))
	clock := time.Now().UTC().Truncate(time.Second)
	o.now = func() time.Time { return clock }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runs := 0
	o.Consume("c", "t", func(hctx context.Context, _ event.Event) error {
		runs++
		if runs == 1 {
			cancel()
			<-hctx.Done()
			return hctx.Err()
		}
		return nil
	})
	id := appendCommitted(t, db, o, "t")
	if n := o.pump(ctx); n != 1 {
		t.Fatalf("pump claimed %d, want 1", n)
	}
	if d := findDelivery(t, mustDeliveries(t, o, id), "c"); d.Status != "pending" || d.Attempts != 0 || d.NextAttemptAt != nil {
		t.Fatalf("after interrupted shutdown: %+v", d)
	}
	drainPump(o, context.Background(), 3)
	if d := findDelivery(t, mustDeliveries(t, o, id), "c"); runs != 2 || d.Status != "dispatched" || d.Attempts != 1 {
		t.Errorf("after restart: runs=%d status=%q attempts=%d", runs, d.Status, d.Attempts)
	}
}

func TestPumpShutdownRefundsInterruptedHandler(t *testing.T) {
	for _, dl := range outboxDialects {
		t.Run(dl.name, func(t *testing.T) { checkPumpShutdownRefundsInterrupted(t, dl.open) })
	}
}

func checkPumpReleasesClaims(t *testing.T, open func(*testing.T, ...Option) (*sql.DB, *Outbox)) {
	db, o := open(t, WithMaxAttempts(1), WithHandlerTimeout(30*time.Second))
	o.lease = time.Minute
	var mu sync.Mutex
	clock := time.Now().UTC().Truncate(time.Second)
	o.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	ctx := context.Background()
	ran := map[string]int{}
	calls := 0
	o.Consume("c", "t", func(_ context.Context, ev event.Event) error {
		mu.Lock()
		clock = clock.Add(25 * time.Second)
		ran[ev.ID]++
		calls++
		third := calls == 3
		mu.Unlock()
		if third {
			if err := o.deadLetterExpiredExhaustedClaims(ctx); err != nil {
				t.Errorf("sweep: %v", err)
			}
		}
		return nil
	})
	const n = 4
	ids := make([]string, n)
	for i := range ids {
		ids[i] = appendCommitted(t, db, o, "t")
	}
	drainPump(o, ctx, 2*n)
	for _, id := range ids {
		if d := findDelivery(t, mustDeliveries(t, o, id), "c"); ran[id] != 1 || d.Status != "dispatched" || d.Attempts != 1 {
			t.Errorf("event %s: ran=%d status=%q attempts=%d", id, ran[id], d.Status, d.Attempts)
		}
	}
}

func TestPumpReleasesClaimsItCannotRun(t *testing.T) {
	for _, dl := range outboxDialects {
		t.Run(dl.name, func(t *testing.T) { checkPumpReleasesClaims(t, dl.open) })
	}
}

func TestPumpShortLeaseStillDelivers(t *testing.T) {
	db, o := openOutbox(t)
	o.lease = 10 * time.Second
	ids := []string{appendCommitted(t, db, o, "t"), appendCommitted(t, db, o, "t")}
	drainPump(o, context.Background(), 4)
	for _, id := range ids {
		if d := findDelivery(t, mustDeliveries(t, o, id), "c"); d.Status != "dispatched" || d.Attempts != 1 {
			t.Errorf("event %s: status=%q attempts=%d, want dispatched/1", id, d.Status, d.Attempts)
		}
	}
}

func TestStaleReleaseKeepsNewClaim(t *testing.T) {
	for _, dl := range outboxDialects {
		t.Run(dl.name, func(t *testing.T) {
			db, o := dl.open(t)
			clock := time.Now().UTC().Truncate(time.Second)
			o.now = func() time.Time { return clock }
			ctx := context.Background()
			id := appendCommitted(t, db, o, "t")
			if _, err := o.expandDeliveries(ctx); err != nil {
				t.Fatal(err)
			}
			a := claimOne(t, o, "first")
			clock = clock.Add(o.lease + time.Second)
			b := claimOne(t, o, "re-claim")
			o.releaseUnstarted(ctx, []claimedDelivery{a})
			if d := findDelivery(t, mustDeliveries(t, o, id), "c"); d.Attempts != 2 {
				t.Fatalf("attempts = %d, want 2", d.Attempts)
			}
			o.markDeliveryDispatched(ctx, b)
			if d := findDelivery(t, mustDeliveries(t, o, id), "c"); d.Status != "dispatched" {
				t.Fatalf("status = %q, want dispatched", d.Status)
			}
		})
	}
}

func TestSlowHandlerStillSettles(t *testing.T) {
	db, o := openOutbox(t, WithHandlerTimeout(5*time.Second))
	o.settleTimeout = 50 * time.Millisecond
	o.Consume("c", "t", func(context.Context, event.Event) error {
		time.Sleep(200 * time.Millisecond)
		return nil
	})
	id := appendCommitted(t, db, o, "t")
	if n := o.pump(context.Background()); n != 1 {
		t.Fatalf("pump processed %d, want 1", n)
	}
	if d := findDelivery(t, mustDeliveries(t, o, id), "c"); d.Status != "dispatched" {
		t.Fatalf("status = %q (err %q), want dispatched", d.Status, d.LastError)
	}
}

type settleFenceArm struct {
	name   string
	grace  time.Duration
	settle func(*Outbox, claimedDelivery)
	want   string
	wait   func(*Outbox, claimedDelivery) time.Duration
	refund int
}

func checkStaleSettleArm(t *testing.T, open func(*testing.T, ...Option) (*sql.DB, *Outbox), arm settleFenceArm) {
	clock := time.Date(2026, 10, 27, 12, 0, 0, 123456789, time.UTC)
	db, o := open(t, WithHandlerGrace(arm.grace), WithMaxAttempts(5))
	o.now = func() time.Time { return clock }
	ctx := context.Background()
	id := appendCommitted(t, db, o, "t")
	if _, err := o.expandDeliveries(ctx); err != nil {
		t.Fatalf("expand: %v", err)
	}
	w1 := claimOne(t, o, "W1")
	clock = clock.Add(o.lease + time.Second)
	w2 := claimOne(t, o, "W2")
	arm.settle(o, w1)

	d := findDelivery(t, mustDeliveries(t, o, id), "c")
	if d.Status != "pending" || d.Attempts != w2.Attempts {
		t.Fatalf("stale settle changed row to %s/%d, want pending/%d", d.Status, d.Attempts, w2.Attempts)
	}
	if lease := storedLease(t, db, o, id); lease == nil || lease.Sub(w2.ClaimedUntil).Abs() > time.Microsecond {
		t.Fatalf("stale settle rewrote W2 lease: %v vs %v", lease, w2.ClaimedUntil)
	}
	clock = clock.Add(o.backoffMax + time.Second)
	if got, err := o.claimDeliveries(ctx); err != nil || len(got) != 0 {
		t.Fatalf("W3 claimed %d (err %v) while W2 holds lease", len(got), err)
	}
	arm.settle(o, w2)
	got := findDelivery(t, mustDeliveries(t, o, id), "c")
	if got.Status != arm.want || storedLease(t, db, o, id) != nil || got.Attempts != w2.Attempts-arm.refund {
		t.Fatalf("current settle left status=%q attempts=%d lease=%v", got.Status, got.Attempts, storedLease(t, db, o, id))
	}
	assertFenceNextAttempt(t, clock, o, w2, arm, got)
}

func assertFenceNextAttempt(t *testing.T, clock time.Time, o *Outbox, w2 claimedDelivery, arm settleFenceArm, got Delivery) {
	t.Helper()
	if arm.wait == nil {
		if got.NextAttemptAt != nil {
			t.Errorf("next_attempt_at = %v, want nil", got.NextAttemptAt)
		}
		return
	}
	want := clock.Add(arm.wait(o, w2))
	if got.NextAttemptAt == nil || got.NextAttemptAt.Sub(want).Abs() > time.Microsecond {
		t.Errorf("next_attempt_at = %v, want %v", got.NextAttemptAt, want)
	}
}

func TestStaleSettleKeepsNewLease(t *testing.T) {
	arms := []settleFenceArm{
		{"failure-requeue", time.Hour, func(o *Outbox, d claimedDelivery) {
			o.markDeliveryFailure(context.Background(), d, errors.New("late failure"))
		}, "pending", func(o *Outbox, d claimedDelivery) time.Duration {
			return backoff.Exponential(o.backoffBase, o.backoffMax, d.Attempts)
		}, 0},
		{"failure-dead", time.Hour, func(o *Outbox, d claimedDelivery) {
			d.Attempts = o.maxAttempts
			o.markDeliveryFailure(context.Background(), d, errors.New("late failure"))
		}, "dead", nil, 0},
		{"dispatched", time.Hour, func(o *Outbox, d claimedDelivery) {
			o.markDeliveryDispatched(context.Background(), d)
		}, "dispatched", nil, 0},
		{"nohandler-requeue", time.Hour, func(o *Outbox, d claimedDelivery) {
			o.requeueNoHandler(context.Background(), d)
		}, "pending", func(o *Outbox, _ claimedDelivery) time.Duration { return o.backoffMax }, 1},
		{"nohandler-abandon", 0, func(o *Outbox, d claimedDelivery) {
			o.requeueNoHandler(context.Background(), d)
		}, "abandoned", nil, 0},
	}
	for _, dl := range outboxDialects {
		for _, arm := range arms {
			t.Run(dl.name+"/"+arm.name, func(t *testing.T) { checkStaleSettleArm(t, dl.open, arm) })
		}
	}
}
