package outbox

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/event"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestOutboxTimeRejectsMalformedValues(t *testing.T) {
	for _, value := range []any{"not-a-time", []byte("still-not-a-time"), 42} {
		if _, err := query.ParseDBTime(value); err == nil {
			t.Fatalf("ParseDBTime(%T) accepted malformed value", value)
		}
		if _, err := outboxTimePtr(value); err == nil {
			t.Fatalf("outboxTimePtr(%T) accepted malformed value", value)
		}
	}
	if value, err := outboxTimePtr(nil); err != nil || value != nil {
		t.Fatalf("SQL NULL = (%v, %v), want (nil, nil)", value, err)
	}
}

func TestOutboxReadsPropagateInvalidTime(t *testing.T) {
	db, o := openOutbox(t)
	id := appendCommittedData(t, db, o, "test.event", map[string]any{"ok": true})
	if _, err := db.Exec("UPDATE "+o.qt()+" SET created_at='not-a-time' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := o.List(context.Background(), "", 10); err == nil {
		t.Fatal("List hid malformed created_at")
	}
}

func TestClaimCrashLoopConsumesAttempts(t *testing.T) {
	db, o := openOutbox(t, WithMaxAttempts(2))
	ctx := context.Background()
	id := appendCommittedData(t, db, o, "t.crash", map[string]any{"k": 1})
	insertDelivery(t, db, o, id, "svc", "pending", 0, "")
	handsOut := func() bool {
		got, err := o.claimDeliveries(ctx)
		if err != nil {
			t.Fatalf("claim: %v", err)
		}
		for _, d := range got {
			if d.RowID == id && d.Consumer == "svc" {
				return true
			}
		}
		return false
	}
	for i := 1; i <= o.maxAttempts; i++ {
		if !handsOut() {
			t.Fatalf("cycle %d: delivery not claimable", i)
		}
		if _, err := db.Exec(fmt.Sprintf(`UPDATE %s SET claimed_until = ? WHERE row_id = ? AND consumer = ?`, o.qd()),
			time.Now().UTC().Add(-time.Minute), id, "svc"); err != nil {
			t.Fatal(err)
		}
	}
	if handsOut() {
		t.Fatalf("SECURITY: [outbox] delivery still claimable after %d crash cycles", o.maxAttempts)
	}
	if d := findDelivery(t, mustDeliveries(t, o, id), "svc"); d.Attempts < o.maxAttempts {
		t.Fatalf("SECURITY: [outbox] attempts=%d < max=%d", d.Attempts, o.maxAttempts)
	}
}

func TestHungConsumerCannotStallSibling(t *testing.T) {
	db, o := openOutbox(t, WithHandlerGrace(time.Hour), WithPollInterval(20*time.Millisecond), WithBatchSize(10), WithHandlerTimeout(100*time.Millisecond))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stuckEntered := make(chan struct{}, 1)
	releaseStuck := make(chan struct{})
	closeStuck := sync.OnceFunc(func() { close(releaseStuck) })
	o.Consume("stuck", "t.stuck", func(context.Context, event.Event) error {
		select {
		case stuckEntered <- struct{}{}:
		default:
		}
		<-releaseStuck
		return nil
	})
	var siblingRan atomic.Bool
	o.Consume("sibling", "t.ok", func(context.Context, event.Event) error {
		siblingRan.Store(true)
		return nil
	})
	stop := o.StartRelay(ctx)
	t.Cleanup(func() { closeStuck(); stop() })

	stuckRow := appendCommittedData(t, db, o, "t.stuck", map[string]any{"n": 1})
	time.Sleep(5 * time.Millisecond)
	appendCommittedData(t, db, o, "t.ok", map[string]any{"n": 2})
	o.Nudge()

	select {
	case <-stuckEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("stuck handler never entered")
	}
	waitCondition(t, 5*time.Second, "sibling starved", siblingRan.Load)
	waitCondition(t, 5*time.Second, "hung delivery never settled as failed", func() bool {
		stuck := findDelivery(t, mustDeliveries(t, o, stuckRow), "stuck")
		return stuck.Attempts >= 1 && strings.Contains(stuck.LastError, "budget") && stuck.Status == "pending"
	})
}

func waitCondition(t *testing.T, timeout time.Duration, msg string, cond func() bool) {
	t.Helper()
	deadline := time.After(timeout)
	for !cond() {
		select {
		case <-deadline:
			t.Fatal(msg)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func deliverStagedPayload(t *testing.T, typ string, payload any, opts ...Option) any {
	t.Helper()
	db, o := openOutbox(t, append([]Option{WithPollInterval(20 * time.Millisecond), WithHandlerGrace(time.Hour)}, opts...)...)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan any, 1)
	o.Consume("svc", typ, func(_ context.Context, ev event.Event) error {
		got <- ev.Data
		return nil
	})
	appendCommittedData(t, db, o, typ, payload)
	stop := o.StartRelay(ctx)
	defer stop()
	o.Nudge()
	select {
	case data := <-got:
		return data
	case <-time.After(3 * time.Second):
		t.Fatalf("SECURITY: [outbox] consumer never received staged payload for %s", typ)
		return nil
	}
}

func TestNonObjectDataReachesConsumer(t *testing.T) {
	got, _ := deliverStagedPayload(t, "t.arr", []string{"a", "b"}, WithMaxAttempts(100)).([]any)
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("consumer received %v, want [a b]", got)
	}
}

func TestRelayKeepsBigIntegers(t *testing.T) {
	data := deliverStagedPayload(t, "t.big", map[string]any{"id": int64(9007199254740993), "n": 3})
	b, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"id":9007199254740993,"n":3}`; string(b) != want {
		t.Fatalf("consumer received %s, want %s", b, want)
	}
	if n, ok := data.(map[string]any)["n"].(float64); !ok || n != 3 {
		t.Fatalf("small number = %#v, want float64(3)", data.(map[string]any)["n"])
	}
}

func runPGClaimWorker(ctx context.Context, o *Outbox, start <-chan struct{}, claims, errs *[]string) {
	<-start
	for empty := 0; empty < 2; {
		if ctx.Err() != nil {
			*errs = append(*errs, ctx.Err().Error())
			return
		}
		batch, err := o.claimDeliveries(ctx)
		switch {
		case err == nil && len(batch) > 0:
			empty = 0
			for _, d := range batch {
				*claims = append(*claims, d.RowID+"|"+d.Consumer)
			}
		case err == nil:
			empty++
		default:
			*errs = append(*errs, err.Error())
			time.Sleep(2 * time.Millisecond)
		}
	}
}

func assertPGClaimRaceResults(t *testing.T, claims, errs [][]string, wantTotal int) {
	t.Helper()
	var busy, other, all []string
	for r := range claims {
		all = append(all, claims[r]...)
		for _, e := range errs[r] {
			if s := strings.ToLower(e); strings.Contains(s, "lock") || strings.Contains(s, "could not serialize access") {
				busy = append(busy, e)
			} else {
				other = append(other, e)
			}
		}
	}
	if len(busy) > 0 || len(other) > 0 {
		t.Errorf("concurrent claim errors: busy=%d other=%d", len(busy), len(other))
	}
	seen := make(map[string]int, wantTotal)
	for _, key := range all {
		if seen[key]++; seen[key] == 2 {
			t.Errorf("duplicate claim for %q", key)
		}
	}
	if len(all) != wantTotal {
		t.Errorf("claimed %d of %d deliveries", len(all), wantTotal)
	}
}

func TestPGClaimDeliveriesConcurrentNoBusy(t *testing.T) {
	db, o := pgOutbox(t, WithBatchSize(20))
	const relays, parents = 4, 100
	db.SetMaxOpenConns(8)
	o.Consume("a", "order.placed", noopHandler)
	o.Consume("b", "order.placed", noopHandler)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	seedClaimRace(t, o, db, ctx, parents)

	start := make(chan struct{})
	claims, errs := make([][]string, relays), make([][]string, relays)
	var wg sync.WaitGroup
	for r := range relays {
		wg.Add(1)
		go func(r int) { defer wg.Done(); runPGClaimWorker(ctx, o, start, &claims[r], &errs[r]) }(r)
	}
	close(start)
	wg.Wait()
	assertPGClaimRaceResults(t, claims, errs, 2*parents)

	var unclaimed int
	if err := db.QueryRow("SELECT COUNT(*) FROM event_outbox_delivery WHERE status='pending' AND (claimed_until IS NULL OR claimed_until <= $1)", time.Now().UTC()).Scan(&unclaimed); err != nil {
		t.Fatal(err)
	}
	if unclaimed != 0 {
		t.Errorf("%d deliveries still claimable", unclaimed)
	}
}

func checkSQLiteBackoffGate(t *testing.T, opts []Option, settle func(context.Context, *Outbox, claimedDelivery), wantAttempts int) {
	t.Helper()
	db, o := openOutbox(t, opts...)
	ctx := context.Background()
	fake := time.Now().UTC()
	o.now = func() time.Time { return fake }
	o.backoffBase, o.backoffMax = time.Hour, time.Hour

	id := appendCommittedData(t, db, o, "t", map[string]any{"k": 1})
	insertDelivery(t, db, o, id, "svc", "pending", 0, "")
	first := claimOne(t, o, "first")
	if first.RowID != id || first.Attempts != 1 {
		t.Fatalf("first claim = %+v, want row=%s attempts=1", first, id)
	}
	settle(ctx, o, first)

	d := findDelivery(t, mustDeliveries(t, o, id), "svc")
	if d.Status != "pending" || d.Attempts != wantAttempts || d.NextAttemptAt == nil || !d.NextAttemptAt.After(fake) {
		t.Fatalf("after settle: status=%q attempts=%d next=%v", d.Status, d.Attempts, d.NextAttemptAt)
	}
	if second, err := o.claimDeliveries(ctx); err != nil || len(second) != 0 {
		t.Fatalf("SECURITY: [outbox-sqlite-backoff-ignored] re-claimed %d deliveries (err=%v) before backoff elapsed", len(second), err)
	}
	fake = fake.Add(90 * time.Minute)
	if third, err := o.claimDeliveries(ctx); err != nil || len(third) != 1 || third[0].RowID != id {
		t.Fatalf("after backoff elapsed: claim got %+v (err=%v), want row %s", third, err, id)
	}
}

func TestOutboxRedSQLiteBackoffIgnored(t *testing.T) {
	checkSQLiteBackoffGate(t, []Option{WithMaxAttempts(5)}, func(ctx context.Context, o *Outbox, d claimedDelivery) {
		o.markDeliveryFailure(ctx, d, errors.New("boom"))
	}, 1)
}

func TestOutboxRedRequeueBackoffIgnored(t *testing.T) {
	checkSQLiteBackoffGate(t, []Option{WithMaxAttempts(5), WithHandlerGrace(time.Hour)}, func(ctx context.Context, o *Outbox, d claimedDelivery) {
		o.requeueNoHandler(ctx, d)
	}, 0)
}

func TestTruncateErrorKeepsValidUTF8(t *testing.T) {
	cases := []struct{ name, in string }{
		{"short error", "boom"},
		{"exactly at cap", strings.Repeat("e", 2000)},
		{"over cap ascii", strings.Repeat("e", 2500)},
		{"over cap rune straddles 2000", strings.Repeat("a", 1999) + strings.Repeat("漢", 100)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := truncateError(errors.New(tc.in))
			if len(got) > 2000 || !utf8.ValidString(got) {
				t.Fatalf("truncateError invalid: len=%d valid=%v", len(got), utf8.ValidString(got))
			}
		})
	}
}

func TestPGFailureSettleAcceptsMultibyteError(t *testing.T) {
	db, o := pgOutbox(t, WithMaxAttempts(1))
	ctx := context.Background()
	o.Consume("cjk", "boom.multi", noopHandler)
	appendCommittedData(t, db, o, "boom.multi", map[string]any{"k": 1})
	if _, err := o.expandDeliveries(ctx); err != nil {
		t.Fatal(err)
	}
	o.markDeliveryFailure(ctx, claimOne(t, o, "cjk"), errors.New(strings.Repeat("a", 1999)+strings.Repeat("漢", 100)))
	var status string
	var lastErr sql.NullString
	if err := db.QueryRow(`SELECT status, last_error FROM event_outbox_delivery WHERE consumer=$1`, "cjk").Scan(&status, &lastErr); err != nil {
		t.Fatal(err)
	}
	if status != "dead" || !lastErr.Valid || !utf8.ValidString(lastErr.String) || len(lastErr.String) > 2000 {
		t.Fatalf("status=%q lastErr=%q (valid=%v)", status, lastErr.String, lastErr.Valid)
	}
}

type panicOutboxStringer struct{}

func (panicOutboxStringer) String() string { panic("stringer exploded") }

func TestOutboxPanicAndErrorScrubbed(t *testing.T) {
	ctx := context.Background()
	db, o := openOutbox(t, WithMaxAttempts(1), WithHandlerGrace(time.Hour))
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(prev)

	o.Consume("panic-secret", "t.panic", func(context.Context, event.Event) error {
		panic("postgres://admin:hunter2@10.0.0.1/app\r\n\x1b[2J\u202e")
	})
	o.Consume("dirty-err", "t.dirty", func(context.Context, event.Event) error {
		return errors.New("bad input\r\nforged\x1b[2J\u202e")
	})
	o.Consume("clean-err", "t.clean", func(context.Context, event.Event) error { return errors.New("boom") })

	panicRow := appendCommittedData(t, db, o, "t.panic", map[string]any{"k": 1})
	dirtyRow := appendCommittedData(t, db, o, "t.dirty", map[string]any{"k": 1})
	cleanRow := appendCommittedData(t, db, o, "t.clean", map[string]any{"k": 1})
	o.pump(ctx)

	dPanic := findDelivery(t, mustDeliveries(t, o, panicRow), "panic-secret")
	if dPanic.Status != "dead" || dPanic.LastError == "" || strings.Contains(dPanic.LastError, "hunter2") || strings.ContainsAny(dPanic.LastError, "\r\n\x1b\u202e") {
		t.Errorf("panic delivery LastError unsafe: %+v", dPanic)
	}
	if !strings.Contains(logs.String(), "hunter2") || strings.ContainsAny(logs.String(), "\x1b\u202e") {
		t.Errorf("panic diagnostic not logged scrubbed:\n%s", logs.String())
	}
	if err := invokeHandler(ctx, func(context.Context, event.Event) error { panic(panicOutboxStringer{}) }, event.Event{ID: "r1", Type: "t.str"}, "c1"); err == nil {
		t.Error("invokeHandler returned nil for panicking Stringer")
	}
	if dDirty := findDelivery(t, mustDeliveries(t, o, dirtyRow), "dirty-err"); strings.ContainsAny(dDirty.LastError, "\r\n\x1b\u202e") || !strings.Contains(dDirty.LastError, "bad input") {
		t.Errorf("dirty LastError unsafe: %q", dDirty.LastError)
	}
	if dClean := findDelivery(t, mustDeliveries(t, o, cleanRow), "clean-err"); dClean.LastError != "boom" {
		t.Errorf("clean LastError = %q, want boom", dClean.LastError)
	}
}

func TestConsumeRefusesBadDeclarations(t *testing.T) {
	_, o := openOutbox(t)
	o.Consume("c", "t", noopHandler)
	cases := map[string]func(){
		"empty name":  func() { o.Consume("", "t", noopHandler) },
		"empty type":  func() { o.Consume("c2", "", noopHandler) },
		"nil handler": func() { o.Consume("c2", "t", nil) },
		"duplicate":   func() { o.Consume("c", "t", noopHandler) },
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("Consume(%s) did not panic", name)
				}
			}()
			call()
		})
	}
	if got := o.declaredFor("t"); len(got) != 1 || got[0] != "c" {
		t.Fatalf("declared consumers = %v, want [c]", got)
	}
}

func TestNonPositiveHandlerTimeoutKeepsDefault(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Second} {
		if _, o := openOutbox(t, WithHandlerTimeout(d)); o.handlerTimeout != 30*time.Second {
			t.Fatalf("WithHandlerTimeout(%s): %s, want 30s", d, o.handlerTimeout)
		}
	}
}

func TestExpandReachesNewerParentsPastTheBatch(t *testing.T) {
	db, o := openOutbox(t, WithBatchSize(2))
	o.Consume("c", "t", noopHandler)
	ctx := context.Background()
	ids := make([]string, 5)
	for i := range ids {
		ids[i] = appendCommittedData(t, db, o, "t", nil)
	}
	for range 3 {
		if _, err := o.expandDeliveries(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range ids {
		if len(mustDeliveries(t, o, id)) != 1 {
			t.Fatalf("parent %s has no delivery", id)
		}
	}
}

func TestPGExpandRaceIsANoOp(t *testing.T) {
	db, o := pgOutbox(t)
	db.SetMaxOpenConns(3)
	o.Consume("c", "t", noopHandler)
	ctx := context.Background()
	id := appendCommitted(t, db, o, "t")
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(fmt.Sprintf(`INSERT INTO %s (row_id, consumer, status, attempts, created_at) VALUES ($1, 'c', 'pending', 0, $2)`, o.qd()), id, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := o.expandDeliveries(ctx); done <- err }()
	waitCondition(t, 10*time.Second, "expansion never blocked on uncommitted row", func() bool {
		var waiting int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%INSERT%_delivery%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting > 0
	})
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("expansion racing another relay failed: %v", err)
	}
}

func TestExpiredExhaustedClaimIsDeadLettered(t *testing.T) {
	db, o := openOutbox(t, WithMaxAttempts(2))
	id := appendCommitted(t, db, o, "t")
	insertDelivery(t, db, o, id, "crashed", "pending", 2, "")
	insertDelivery(t, db, o, id, "unleased", "pending", 2, "")
	if _, err := db.Exec(fmt.Sprintf(`UPDATE %s SET claimed_until = $1 WHERE row_id = $2 AND consumer = 'crashed'`, o.qd()), time.Now().UTC().Add(-time.Minute), id); err != nil {
		t.Fatal(err)
	}
	if _, err := o.claimDeliveries(context.Background()); err != nil {
		t.Fatal(err)
	}
	ds := mustDeliveries(t, o, id)
	if d := findDelivery(t, ds, "crashed"); d.Status != "dead" || d.LastError == "" {
		t.Fatalf("crashed = %q (%q), want dead with cause", d.Status, d.LastError)
	}
	if d := findDelivery(t, ds, "unleased"); d.Status != "pending" {
		t.Fatalf("unleased = %q, want pending", d.Status)
	}
}

func TestNoHandlerRequeueWaitsTheMaxBackoff(t *testing.T) {
	db, o := openOutbox(t, WithHandlerGrace(time.Hour))
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	o.now = func() time.Time { return now }
	o.Consume("keep", "t", noopHandler)
	id := appendCommitted(t, db, o, "t")
	insertDelivery(t, db, o, id, "ghost", "pending", 0, "")
	o.pump(context.Background())
	if d := findDelivery(t, mustDeliveries(t, o, id), "ghost"); d.NextAttemptAt == nil || !d.NextAttemptAt.Equal(now.Add(o.backoffMax)) {
		t.Fatalf("next attempt = %v, want %v", d.NextAttemptAt, now.Add(o.backoffMax))
	}
}

func TestRelayWithNoConsumersWarns(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	_, o := openOutbox(t)
	o.StartRelay(context.Background())()
	if !strings.Contains(buf.String(), "level=WARN") || !strings.Contains(buf.String(), "no declared consumers") {
		t.Fatalf("logged %q, want warning", buf.String())
	}
}

func TestRelayStartRewritesTimeTextToBindLayout(t *testing.T) {
	db, o := openOutbox(t, WithPollInterval(time.Millisecond))
	ctx := context.Background()
	other := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
	if _, err := db.ExecContext(ctx, `INSERT INTO event_outbox (id, type, payload, status, attempts, created_at) VALUES ('p1', 'evt', '{}', 'dispatched', 0, $1)`, other); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO event_outbox_delivery (row_id, consumer, status, attempts, created_at) VALUES ('p1', 'c', 'dead', 1, $1)`, other); err != nil {
		t.Fatal(err)
	}
	o.Consume("c", "evt", noopHandler)
	o.StartRelay(ctx)()
	for _, q := range []string{
		`SELECT CAST(created_at AS TEXT) FROM event_outbox WHERE id='p1'`,
		`SELECT CAST(created_at AS TEXT) FROM event_outbox_delivery WHERE row_id='p1'`,
	} {
		var stored string
		if err := db.QueryRowContext(ctx, q).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(stored, "T") {
			t.Fatalf("%s: stored %q not in bind layout", q, stored)
		}
	}
}

func TestMetricsCollectorOrdersConsumersAndHidesErrors(t *testing.T) {
	db, o := openOutbox(t)
	ctx := context.Background()
	pending, dead, err := o.DeliveryCounts(ctx)
	if err != nil || pending == nil || dead == nil || len(pending) != 0 || len(dead) != 0 {
		t.Fatalf("empty DeliveryCounts = %v, %v, %v", pending, dead, err)
	}
	for _, c := range []string{"zeta", "alpha", "mid", "beta", "omega"} {
		insertDelivery(t, db, o, "r", c, "pending", 0, "")
	}
	want := "outbox_pending{consumer=\"alpha\"} 1\noutbox_pending{consumer=\"beta\"} 1\noutbox_pending{consumer=\"mid\"} 1\noutbox_pending{consumer=\"omega\"} 1\noutbox_pending{consumer=\"zeta\"} 1\n"
	if out := scrapeOutboxMetrics(o); !strings.Contains(out, want) {
		t.Fatalf("collector output %q not ordered", out)
	}
	db.Close()
	if out := scrapeOutboxMetrics(o); out != "" {
		t.Fatalf("collector wrote %q after error, want empty", out)
	}
}

func captureDefaultLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func renameTable(t *testing.T, db *sql.DB, from, to string) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), "ALTER TABLE "+from+" RENAME TO "+to); err != nil {
		t.Fatal(err)
	}
}

func TestRelayLogsAStallOnceThenItsRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, stage string
		consume     bool
	}{
		{"with a consumer", "relay expand deliveries failed", true},
		{"with no consumer", "relay sweep parents failed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buf := captureDefaultLog(t)
			db, o := openOutbox(t)
			ctx := context.Background()
			if tc.consume {
				o.Consume("c", "evt", noopHandler)
			}
			renameTable(t, db, "event_outbox_delivery", "parked")
			if o.pump(ctx)+o.pump(ctx) != 0 || strings.Count(buf.String(), tc.stage) != 1 || strings.Count(buf.String(), "level=ERROR") != 1 {
				t.Fatalf("two stalled pumps logged %q, want %q once", buf.String(), tc.stage)
			}
			renameTable(t, db, "parked", "event_outbox_delivery")
			if o.pump(ctx)+o.pump(ctx) != 0 || strings.Count(buf.String(), "relay recovered; delivery resumed") != 1 {
				t.Fatalf("after the table came back the relay logged %q, want one recovery line", buf.String())
			}
		})
	}
}

func TestRelayStartLogsAFailedTimestampNormalization(t *testing.T) {
	buf := captureDefaultLog(t)
	db, o := openOutbox(t, WithPollInterval(time.Millisecond))
	for _, stmt := range []string{"ALTER TABLE event_outbox RENAME TO parked", "CREATE TABLE event_outbox (id TEXT)"} {
		if _, err := db.ExecContext(context.Background(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	o.StartRelay(context.Background())()
	if got := buf.String(); strings.Count(got, "legacy timestamp normalization failed") != 1 || strings.Count(got, "level=ERROR") != 1 {
		t.Fatalf("relay over a table with no time columns logged %q, want the normalization failure and no second stall line", got)
	}
}

func TestClosedDatabaseFailsEveryReadAndLogsEverySettle(t *testing.T) {
	buf := captureDefaultLog(t)
	db, o := openOutbox(t, WithRetention(time.Hour))
	o.Consume("c", "evt", noopHandler)
	ctx := context.Background()
	if _, err := o.Append(ctx, db, "evt", make(chan int)); err == nil || !strings.Contains(err.Error(), "outbox: marshal payload") {
		t.Fatalf("Append of an unencodable payload: %v", err)
	}
	db.Close()

	for _, op := range []struct {
		name string
		run  func() error
	}{
		{"Append", func() error { _, err := o.Append(ctx, db, "evt", 1); return err }},
		{"List", func() error { _, err := o.List(ctx, "pending", 0); return err }},
		{"ListDeliveries", func() error { _, err := o.ListDeliveries(ctx, "r"); return err }},
		{"Replay", func() error { return o.Replay(ctx, "r") }},
		{"ReplayConsumer", func() error { return o.ReplayConsumer(ctx, "r", "c") }},
		{"sweepParents", func() error { return o.sweepParents(ctx) }},
		{"purgeExpired", func() error { return o.purgeExpired(ctx) }},
		{"claimDeliveries", func() error { _, err := o.claimDeliveries(ctx); return err }},
	} {
		if err := op.run(); err == nil || !strings.Contains(err.Error(), "closed") {
			t.Errorf("%s on a closed database = %v, want the database error", op.name, err)
		}
	}

	d := claimedDelivery{RowID: "r1", Consumer: "c", Type: "evt", Attempts: 1}
	spent := d
	spent.Attempts = o.maxAttempts
	for _, s := range []struct {
		want string
		run  func()
	}{
		{"mark delivery dispatched failed", func() { o.markDeliveryDispatched(ctx, d) }},
		{"requeue failed delivery failed", func() { o.markDeliveryFailure(ctx, d, errors.New("boom")) }},
		{"mark delivery dead failed", func() { o.markDeliveryFailure(ctx, spent, errors.New("boom")) }},
		{"abandon unhandled delivery failed", func() { o.requeueNoHandler(ctx, d) }},
		{"release unstarted delivery failed", func() { o.releaseUnstarted(ctx, []claimedDelivery{d}) }},
		{"complete parent failed", func() { o.completeParent(ctx, d.RowID, d.Type) }},
	} {
		buf.Reset()
		s.run()
		if got := buf.String(); strings.Count(got, "level=ERROR") != 1 || !strings.Contains(got, s.want) || !strings.Contains(got, "row_id=r1") {
			t.Errorf("logged %q, want one error line saying %q for row r1", got, s.want)
		}
	}
}

type cancelOnLog struct {
	slog.Handler
	cancel context.CancelFunc
}

func (h cancelOnLog) Handle(ctx context.Context, r slog.Record) error {
	h.cancel()
	return h.Handler.Handle(ctx, r)
}

func TestIdleRelayStopsWhenItsContextEndsWithoutPumpingAgain(t *testing.T) {
	buf := captureDefaultLog(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	slog.SetDefault(slog.New(cancelOnLog{slog.NewTextHandler(buf, nil), cancel}))
	db, o := openOutbox(t, WithPollInterval(time.Hour))
	o.Consume("c", "evt", noopHandler)
	renameTable(t, db, "event_outbox_delivery", "parked")
	o.relayLoop(ctx, nil)
	if got := buf.String(); ctx.Err() == nil || strings.Count(got, "relay expand deliveries failed") != 1 || strings.Count(got, "level=ERROR") != 1 {
		t.Fatalf("the relay returned with ctx.Err()=%v after logging %q, want one stalled pump and then a stop", ctx.Err(), got)
	}
}
