package framework

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
)

// Erasing a user cuts them from their queued bulk runs: the creator is
// tombstoned, so the run's Principal no longer rebuilds the erased
// user's context, and another user's run is untouched (S26). A data
// export carries the jobs and their snapshot ids.
func TestEraseCutsBulkJobCreator(t *testing.T) {
	app, db := newEraseTestApp(t)
	ctx := context.Background()
	s := mustVal(newSQLBulkStore(ctx, db))(t)
	theirs := bulkStoreJob("j2", "k2", 1)
	theirs.Creator = "u2"
	must(t, err2(s.Create(ctx, bulkStoreJob("j1", "k1", 1), []string{"r1"})))
	must(t, err2(s.Create(ctx, theirs, []string{"r2"})))
	dir := exportToDir(t, app)
	checkEq(t, exportRows(t, dir, "gofastr_bulk_jobs"), 2)
	checkEq(t, exportRows(t, dir, "gofastr_bulk_items"), 2)
	mustErase(t, app, "u1")
	for id, want := range map[string]bool{"j1": false, "j2": true} {
		j := mustVal(s.Job(ctx, id))(t)
		checkEq(t, j.Creator == "u1" || j.Creator == "u2", want, "job "+id)
	}
}

// A data export carries the audit trail under its configured name (S32).
func TestExportCarriesAuditLog(t *testing.T) {
	app, db := newEraseTestApp(t)
	must(t, EnsureAuditTable(db, "change_trail"))
	must(t, AppendAuditEvent(context.Background(), db, "change_trail", "notes", "create", "n1", "u1", nil))
	checkEq(t, exportRows(t, exportToDir(t, app), "audit_log-change_trail"), 1)
}

// The identities kept for a retry go once expired, even when no later
// erasure runs (primitives app.privacy erase-retention-expires).
func TestExpiredKeptIdentityIsSwept(t *testing.T) {
	app, db := newIdentityEraseApp(t)
	seedRet(t, db, "s", "u1@x.test", -time.Hour)
	seedRetention(t, db, "", "u2", "s", "u2@x.test", time.Now().Add(time.Hour))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.startRetentionSweep(ctx)
	waitRetainedCleared(t, db, "u1", "start sweep left expired kept email")
	wantEq(t, countRet(t, db, "user_id", "u2"), 1)
}

func TestEraseRetentionCancelsDialectProbe(t *testing.T) {
	for _, tc := range []struct {
		name string
		wait bool
	}{{name: "in flight", wait: true}, {name: "between retries"}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				attempts := 0
				db := sql.OpenDB(retentionProbeConnector(func(ctx context.Context) (driver.Conn, error) {
					attempts++
					if tc.wait {
						<-ctx.Done()
						return nil, ctx.Err()
					}
					return nil, errors.New("connection refused")
				}))
				defer db.Close()
				done := make(chan error, 1)
				go func() { done <- (&App{DB: db}).SweepErasureRetention(ctx) }()
				synctest.Wait()
				wantEq(t, attempts, 1)
				start := time.Now()
				cancel()
				err := <-done
				wantEq(t, time.Since(start), time.Duration(0))
				wantEq(t, attempts, 1)
				wantErrIs(t, err, context.Canceled)
			})
		})
	}
}

func TestEraseRetentionProbeFailsClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		connectionErr, attempts := errors.New("connection refused"), 0
		db := sql.OpenDB(retentionProbeConnector(func(context.Context) (driver.Conn, error) { attempts++; return nil, connectionErr }))
		defer db.Close()
		wantErrIs(t, (&App{DB: db}).SweepErasureRetention(t.Context()), connectionErr)
		wantEq(t, attempts, 3)
	})
}

// An erasure that fails a store, with nothing of its own to keep, still
// sweeps other users' expired rows.
func TestEraseFailureWithNothingToKeepSweeps(t *testing.T) {
	app, db := newMagicLinkApp(t)
	failResolvedStore(t, "down", "down")
	seedRetention(t, db, "", "old", "down", "old@x.test", time.Now().Add(-time.Hour))
	wantErr(t, eraseErr(app, "nobody"))
	wantEq(t, countRet(t, db, "user_id", "old"), 0)
}

// A retained address another account has taken since never reaches the
// SQL plan or a store: u2's magic-link token survives u1's retry.
func TestRetainedIdentityNeverErasesItsNewOwner(t *testing.T) {
	app, db := newMagicLinkApp(t)
	got := captureResolvedStore(t, "flaky")
	seedRet(t, db, "flaky", "shared@x.test", time.Hour)
	execSQL(t, db, `INSERT INTO auth_users (id, email) VALUES ('u2','shared@x.test')`, `INSERT INTO magic_link_tokens (token, email, expires_at) VALUES ('t2','shared@x.test', 9999999999)`)
	mustErase(t, app, "u1")
	wantEq(t, countWhere(t, db, "magic_link_tokens", "token", "t2"), 1)
	wantEmailAbsent(t, (*got)[0], "store got taken address")
}

// Only a store that failed gets the retained identities on a retry; one
// that succeeded gets what resolves now.
func TestRetryReplaysOnlyToFailedStores(t *testing.T) {
	app, _ := newMagicLinkApp(t, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`)
	good, fail := captureResolvedStore(t, "good"), true
	flaky := flakyResolvedStore(t, "flaky", &fail)
	wantErr(t, eraseErr(app, "u1"))
	fail = false
	mustErase(t, app, "u1")
	wantEmailAbsent(t, (*good)[1], "succeeded store got retained email again")
	wantEmailEq(t, (*flaky)[1], "u1@x.test")
}

// Nothing is kept when only an id-keyed store failed: no store that
// needs an identity is waiting for one.
func TestIDOnlyStoreFailureKeepsNothing(t *testing.T) {
	app, db := newMagicLinkApp(t, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`)
	captureResolvedStore(t, "resolved")
	regStore(t, datexport.StoreEraser{Name: "byid", Source: "test", Erase: func(context.Context, string, bool) (int, error) { return 0, errors.New("down") }})
	wantErr(t, eraseErr(app, "u1"))
	wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, eraseIdentitiesTable), 0)
}

// A retry that fails again keeps the first failure's expiry; and a
// retry that fails after a concurrent retry removed the row never writes
// it back.
func TestRetryKeepsTheFirstExpiryAndNeverRestores(t *testing.T) {
	app, db := newMagicLinkApp(t)
	concurrent := false
	regResolvedStore(t, "flaky", func(context.Context, datexport.ErasedUser, bool) (int, error) {
		if concurrent {
			execSQL(t, db, `DELETE FROM `+eraseIdentitiesTable)
		}
		return 0, errors.New("down")
	})
	first := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	seedRetention(t, db, "", "u1", "flaky", "u1@x.test", first)
	execSQL(t, db, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`)
	wantErr(t, eraseErr(app, "u1"))
	wantEq(t, privVal[int64](t, db, `SELECT expires_at FROM `+eraseIdentitiesTable+` WHERE user_id = 'u1'`), first.Unix())
	concurrent = true
	wantErr(t, eraseErr(app, "u1"))
	wantEq(t, countRet(t, db, "user_id", "u1"), 0)
}

// The request's context ending once the SQL erasure committed does not
// stop the identities a retry needs from being kept.
func TestRetentionLandsAfterTheRequestEnds(t *testing.T) {
	app, db := newMagicLinkApp(t, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`)
	ctx, cancel := context.WithCancel(context.Background())
	regResolvedStore(t, "slow", func(context.Context, datexport.ErasedUser, bool) (int, error) {
		cancel()
		return 0, errors.New("timed out")
	})
	wantErr(t, err2(app.EraseUserData(ctx, "u1")))
	wantEq(t, countRet(t, db, "user_id", "u1"), 1)
}

// The retry flow on each dialect: a failing store keeps the email, the
// retry hands it back, a taken address is withheld, and success removes
// the row.
func TestRetentionFlowEachDialect(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE auth_users (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL)`, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`)
		datexport.Reset(t)
		t.Cleanup(func() { datexport.Reset(t) })
		regEmailResolver()
		datexport.RegisterEraser(datexport.DataEraser{Name: "auth_users", Source: "auth", Table: "auth_users", Column: "id", Mode: datexport.EraseDelete})
		fail := true
		got, app := flakyResolvedStore(t, "flaky", &fail), NewApp(WithDB(db))
		wantErr(t, eraseErr(app, "u1"))
		wantErr(t, eraseErr(app, "u1"))
		wantEmailEq(t, (*got)[1], "u1@x.test")
		execSQL(t, db, `INSERT INTO auth_users (id, email) VALUES ('u2','U1@x.test')`)
		fail = false
		mustErase(t, app, "u1")
		wantEmailAbsent(t, (*got)[2], "taken address reached store")
		wantEq(t, countAll(t, db, eraseIdentitiesTable), 0)
		must(t, app.SweepErasureRetention(context.Background()))
	})
}

// A store that runs past the bookkeeping deadline and then fails still
// gets its identity kept: the write's deadline starts after the stores.
func TestRetentionDeadlineStartsAfterTheStores(t *testing.T) {
	app, db := newMagicLinkApp(t, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`)
	old := retentionWriteTimeout
	retentionWriteTimeout = 100 * time.Millisecond
	t.Cleanup(func() { retentionWriteTimeout = old })
	regResolvedStore(t, "slow", func(context.Context, datexport.ErasedUser, bool) (int, error) {
		time.Sleep(300 * time.Millisecond)
		return 0, errors.New("timed out")
	})
	wantErr(t, eraseErr(app, "u1"))
	wantEq(t, countRet(t, db, "user_id", "u1"), 1)
}

// A holder check that cannot answer withholds the value and keeps its
// row, even when the store then succeeds, and the erasure says so.
func TestInconclusiveHolderCheckKeepsTheRow(t *testing.T) {
	app, db := newMagicLinkApp(t)
	seedRet(t, db, "b", "u1@x.test", time.Hour)
	withHeldCheckFault(t, func() error { return errors.New("connection reset") })
	got := captureResolvedStore(t, "b")
	wantErrContains(t, eraseErr(app, "u1"), "could not be told")
	wantEmailAbsent(t, (*got)[0], "unchecked kept value reached store")
	wantEq(t, countRet(t, db, "store", "4:test/b"), 1)
}

// A spelling the resolver folds to the kept value counts as held, even
// one LOWER keeps apart.
func TestHolderCheckUsesTheResolversFold(t *testing.T) {
	app, db := newMagicLinkDB(t, `INSERT INTO auth_users (id, email) VALUES ('u2','a.b@x.test')`)
	datexport.Reset(t)
	t.Cleanup(func() { datexport.Reset(t) })
	datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{Table: "auth_users", IDColumn: "id", ValueColumn: "email", Canonicalize: func(s string) string { return strings.ReplaceAll(strings.ToLower(s), ".", "") }})
	datexport.RegisterEraser(datexport.DataEraser{Name: "auth_users", Source: "auth", Table: "auth_users", Column: "id", Mode: datexport.EraseDelete})
	seedRet(t, db, "s", "ab@xtest", time.Hour)
	got := captureResolvedStore(t, "s")
	mustErase(t, app, "u1")
	wantEmailAbsent(t, (*got)[0], "folded held value reached store")
}

// An expired row for the same store does not block the new failure's
// row: expired rows go before the insert.
func TestExpiredRowDoesNotBlockANewFailure(t *testing.T) {
	app, db := newMagicLinkApp(t, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`)
	seedRet(t, db, "flaky", "u1@x.test", -time.Hour)
	failResolvedStore(t, "flaky", "down")
	wantErr(t, eraseErr(app, "u1"))
	wantFalse(t, privVal[int64](t, db, `SELECT expires_at FROM `+eraseIdentitiesTable+` WHERE user_id = 'u1'`) < time.Now().Unix())
}

// A kept value that expires while earlier stores run is not handed to a
// later store.
func TestRetentionExpiryIsCheckedAtHandoff(t *testing.T) {
	app, db := newMagicLinkApp(t)
	start := time.Now()
	clock := fakeRetentionClock(t, start)
	seedRetention(t, db, "", "u1", "b-late", "u1@x.test", start.Add(10*time.Second))
	advanceClockStore(t, "a-slow", clock, start.Add(20*time.Second))
	got := captureResolvedStore(t, "b-late")
	mustErase(t, app, "u1")
	wantEq(t, len(*got), 1)
	wantFalse(t, (*got)[0].ID == "")
	wantEmailAbsent(t, (*got)[0], "expired value reached later store")
}

// A value whose holder lookup finishes after its expiry is not handed
// over.
func TestRetentionExpiryIsRecheckedAfterTheLookup(t *testing.T) {
	app, db := newMagicLinkApp(t)
	start := time.Now()
	clock := fakeRetentionClock(t, start)
	seedRetention(t, db, "", "u1", "s", "u1@x.test", start.Add(10*time.Second))
	withHeldCheckFault(t, func() error { *clock = start.Add(20 * time.Second); return nil })
	got := captureResolvedStore(t, "s")
	mustErase(t, app, "u1")
	wantEmailAbsent(t, (*got)[0], "value expired during lookup reached store")
}

// A dry run of a retry counts with what was kept for each failed store,
// and writes nothing.
func TestDryRunRetryUsesKeptIdentities(t *testing.T) {
	app, db := newMagicLinkApp(t)
	seedRet(t, db, "s", "u1@x.test", time.Hour)
	var got datexport.ErasedUser
	var dry bool
	regResolvedStore(t, "s", func(_ context.Context, u datexport.ErasedUser, d bool) (int, error) { got, dry = u, d; return 1, nil })
	mustErase(t, app, "u1", WithEraseDryRun())
	wantTrue(t, dry)
	wantEmailEq(t, got, "u1@x.test")
	wantEq(t, countRet(t, db, "user_id", "u1"), 1)
}

// A dry run whose holder check cannot answer says its count may be short.
func TestDryRunReportsAWithheldValue(t *testing.T) {
	app, db := newMagicLinkApp(t)
	seedRet(t, db, "s", "u1@x.test", time.Hour)
	withHeldCheckFault(t, func() error { return errors.New("connection reset") })
	captureResolvedStore(t, "s")
	wantErrContains(t, eraseErr(app, "u1", WithEraseDryRun()), "could not be told")
}

// Rows are keyed by the store's source and name: a store of another
// source under the same name gets nothing kept for the first.
func TestRetentionIsKeyedBySourceAndName(t *testing.T) {
	app, db := newMagicLinkApp(t)
	seedRet(t, db, "s", "u1@x.test", time.Hour)
	var got datexport.ErasedUser
	regStore(t, datexport.StoreEraser{Name: "s", Source: "other", EraseResolved: func(_ context.Context, u datexport.ErasedUser, _ bool) (int, error) { got = u; return 0, nil }})
	mustErase(t, app, "u1")
	wantEmailAbsent(t, got, "other source got kept email")
	wantEq(t, countRet(t, db, "store", "4:test/s"), 1)
}

// A resolver whose Canonicalize panics on a row gives no answer: the
// value is withheld and its row kept. NULL and empty values are skipped
// as resolution skips them.
func TestCanonicalizerPanicIsNoAnswer(t *testing.T) {
	app, db := newMagicLinkDB(t, `INSERT INTO auth_users (id, email) VALUES ('u3', '')`)
	datexport.Reset(t)
	t.Cleanup(func() { datexport.Reset(t) })
	datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{
		Table: "auth_users", IDColumn: "id", ValueColumn: "email",
		Canonicalize: func(s string) string {
			if s == "" || strings.HasPrefix(s, "boom") {
				panic("bad address")
			}
			return strings.ToLower(s)
		},
	})
	datexport.RegisterEraser(datexport.DataEraser{Name: "auth_users", Source: "auth", Table: "auth_users", Column: "id", Mode: datexport.EraseDelete})
	seedRet(t, db, "s", "u1@x.test", time.Hour)
	got := captureResolvedStore(t, "s")
	mustErase(t, app, "u1")
	wantEmailEq(t, (*got)[0], "u1@x.test")
	seedRet(t, db, "s", "u1@x.test", time.Hour)
	execSQL(t, db, `INSERT INTO auth_users (id, email) VALUES ('u4', 'boom@x.test')`)
	*got = nil
	wantErrContains(t, eraseErr(app, "u1"), "could not be told")
	wantEmailAbsent(t, (*got)[0], "panicking check value reached store")
	wantEq(t, countRet(t, db, "store", "4:test/s"), 1)
}

// Without a Canonicalize, a case variant outside ASCII counts as held.
func TestNonASCIICaseVariantIsHeld(t *testing.T) {
	app, db := newMagicLinkApp(t, `INSERT INTO auth_users (id, email) VALUES ('u2', 'Équipe@x.test')`)
	seedRet(t, db, "s", "équipe@x.test", time.Hour)
	got := captureResolvedStore(t, "s")
	mustErase(t, app, "u1")
	wantEmailAbsent(t, (*got)[0], "non-ASCII case variant reached store")
}

// A success removes only the rows it read: one a concurrent erasure
// wrote while the store ran stays.
func TestSuccessKeepsRowsWrittenSinceItsRead(t *testing.T) {
	app, db := newMagicLinkApp(t)
	seedRet(t, db, "s", "old@x.test", time.Hour)
	regResolvedStore(t, "s", func(context.Context, datexport.ErasedUser, bool) (int, error) {
		seedRet(t, db, "s", "new@x.test", time.Hour)
		return 0, nil
	})
	mustErase(t, app, "u1")
	wantCounts(t, db, eraseIdentitiesTable, "value", map[string]int{"new@x.test": 1, "old@x.test": 0})
}

// A store that fails again with a new identity keeps it beside the old
// one, without moving the old one's expiry, and the next retry gives the
// store each.
func TestRepeatedFailureKeepsEachIdentity(t *testing.T) {
	app, db := newMagicLinkApp(t, `INSERT INTO auth_users (id, email) VALUES ('u1','b@x.test')`)
	first := time.Now().Add(time.Hour).Truncate(time.Second)
	seedRetention(t, db, "", "u1", "s", "a@x.test", first)
	fail := true
	got := flakyResolvedStore(t, "s", &fail)
	wantErr(t, eraseErr(app, "u1"))
	wantEq(t, privVal[int64](t, db, `SELECT expires_at FROM `+eraseIdentitiesTable+` WHERE value = 'a@x.test'`), first.Unix())
	wantEq(t, countRet(t, db, "value", "b@x.test"), 1)
	fail, *got = false, nil
	mustErase(t, app, "u1")
	var emails []string
	for _, u := range *got {
		e, _ := u.Identity(datexport.IdentityEmail)
		emails = append(emails, e)
	}
	slices.Sort(emails)
	wantTruef(t, slices.Equal(emails, []string{"a@x.test", "b@x.test"}), "emails = %v", emails)
	wantEq(t, countRet(t, db, "store", "4:test/s"), 0)
}

// A kept value already expired at its turn is not looked up at all, so a
// lookup that would fail does not hold its store's rows.
func TestExpiredValueIsNotLookedUp(t *testing.T) {
	app, db := newMagicLinkApp(t)
	start := time.Now()
	clock := fakeRetentionClock(t, start)
	seedRetention(t, db, "", "u1", "b", "u1@x.test", start.Add(10*time.Second))
	advanceClockStore(t, "a", clock, start.Add(20*time.Second))
	captureResolvedStore(t, "b")
	withHeldCheckFault(t, func() error { return errors.New("connection reset") })
	mustErase(t, app, "u1")
}

// One store's success removes only its own rows: another store that
// failed again keeps its email for the next retry.
func TestOneStoresSuccessKeepsAnothersRows(t *testing.T) {
	app, _ := newMagicLinkApp(t, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`)
	failA, failB := true, true
	flakyResolvedStore(t, "a", &failA)
	bGot := flakyResolvedStore(t, "b", &failB)
	_ = eraseErr(app, "u1")
	failA = false
	_ = eraseErr(app, "u1")
	failB = false
	mustErase(t, app, "u1")
	wantEq(t, len(*bGot), 3)
	wantEmailEq(t, (*bGot)[2], "u1@x.test")
}

// A running App sweeps expired rows at start: Start's hooks wire the
// sweep, not only a direct call.
func TestAppStartSweepsExpiredRetention(t *testing.T) {
	app, db := newIdentityEraseApp(t)
	seedRet(t, db, "s", "u1@x.test", -time.Hour)
	must(t, app.runStartHooks())
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })
	waitRetainedCleared(t, db, "u1", "App start left expired kept email")
}

func TestShutdownJoinsRetentionSweepDuringBoot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		probe, db := newRetentionSweepProbe(t)
		app := newBootSweepApp(db)
		started, stopped := make(chan struct{}), make(chan struct{})
		app.OnStart(func(ctx context.Context) error { close(started); <-ctx.Done(); return ctx.Err() })
		app.OnStop(func() error { close(stopped); return db.Close() })
		run, stop, host := make(chan error, 1), make(chan error, 1), &countingHost{}
		go func() { run <- app.Run(context.Background(), host) }()
		<-started
		<-probe.entered
		go func() { stop <- app.Shutdown(context.Background()) }()
		synctest.Wait()
		checkEq(t, host.stops.Load(), 1)
		select {
		case <-stopped:
			t.Error("OnStop closed DB while retention sweep was opening a connection")
		default:
		}
		close(probe.release)
		mustf(t, <-stop, "Shutdown")
		mustf(t, <-run, "Run")
	})
}

func TestShutdownBoundsRetentionSweepWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		probe, db := newRetentionSweepProbe(t)
		app, stopped := newBootSweepApp(db), false
		app.OnStop(func() error { stopped = true; return nil })
		run := make(chan error, 1)
		go func() { run <- app.Run(context.Background(), ServicesHost()) }()
		<-app.ServicesReady()
		<-probe.entered
		const budget = time.Second
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		start := time.Now()
		err := app.Shutdown(ctx)
		checkErrIs(t, err, context.DeadlineExceeded)
		checkErrContains(t, err, "retention sweep join abandoned after the shutdown deadline")
		checkEq(t, time.Since(start), budget)
		checkTrue(t, stopped, "Shutdown skipped OnStop")
		close(probe.release)
		mustf(t, <-run, "Run")
	})
}

func TestShutdownCanceledWithoutRetentionSweep(t *testing.T) {
	for _, want := range []error{nil, errors.New("stop hook failed")} {
		app := NewApp(WithoutDefaultMiddleware())
		if want != nil {
			app.OnStop(func() error { return want })
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		checkErrIs(t, app.Shutdown(ctx), want)
	}
}

func TestShutdownCanceledAfterRetentionSweepFinished(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		probe, db := newRetentionSweepProbe(t)
		app := NewApp(WithoutDefaultMiddleware())
		app.DB = db
		ctx, cancel := context.WithCancel(context.Background())
		app.startRetentionSweep(ctx)
		<-probe.entered
		cancel()
		close(probe.release)
		synctest.Wait()
		must(t, app.Shutdown(ctx))
	})
}

// No two source and name pairs share a retention key.
func TestStoreKeyIsUnambiguous(t *testing.T) {
	wantNeq(t, storeKey(datexport.StoreEraser{Source: "app", Name: "cache/profiles"}), storeKey(datexport.StoreEraser{Source: "app/cache", Name: "profiles"}))
}

// A kept value deferred because its kind resolves to another value now
// stays when the store succeeds with the live value.
func TestDeferredKeptValueSurvivesASuccess(t *testing.T) {
	app, db := newMagicLinkApp(t, `INSERT INTO auth_users (id, email) VALUES ('u1','b@x.test')`)
	seedRet(t, db, "s", "a@x.test", time.Hour)
	captureResolvedStore(t, "s")
	mustErase(t, app, "u1")
	wantEq(t, countRet(t, db, "value", "a@x.test"), 1)
}

// A further run whose kept value expired during an earlier run of the
// same store does not happen.
func TestFurtherRunRechecksExpiry(t *testing.T) {
	app, db := newMagicLinkApp(t)
	start := time.Now()
	clock := fakeRetentionClock(t, start)
	seedRetention(t, db, "", "u1", "s", "a@x.test", start.Add(10*time.Second))
	seedRetention(t, db, "", "u1", "s", "b@x.test", start.Add(10*time.Second))
	got := recordEmailAndAdvance(t, "s", clock, start.Add(20*time.Second))
	mustErase(t, app, "u1")
	wantEq(t, len(*got), 1)
}

// A dry run counts what the store keys by user id once, however many
// kept values it runs with.
func TestDryRunCountsIDKeyedRecordsOnce(t *testing.T) {
	app, db := newMagicLinkApp(t)
	seedRet(t, db, "s", "a@x.test", time.Hour)
	seedRet(t, db, "s", "b@x.test", time.Hour)
	regResolvedStore(t, "s", func(_ context.Context, u datexport.ErasedUser, _ bool) (int, error) {
		if _, ok := u.Identity(datexport.IdentityEmail); ok {
			return 2, nil
		}
		return 1, nil
	})
	wantStoreRows(t, mustErase(t, app, "u1", WithEraseDryRun()), "s", 3)
}

// A further run carries only its own kept value, so another kind's
// expiry does not skip it.
func TestFurtherRunIgnoresOtherKindsExpiry(t *testing.T) {
	app, db := newMagicLinkApp(t)
	start := time.Now()
	clock := fakeRetentionClock(t, start)
	seedTwoEmailsAndPhone(t, db, start.Add(10*time.Second))
	got := recordEmailAndAdvance(t, "s", clock, start.Add(20*time.Second))
	mustErase(t, app, "u1")
	slices.Sort(*got)
	wantTruef(t, slices.Equal(*got, []string{"a@x.test", "b@x.test"}), "emails = %v", *got)
}

// A dry run counts each kept value of another kind once, not once per
// further run.
func TestDryRunCountsOtherKindsOnce(t *testing.T) {
	app, db := newMagicLinkApp(t)
	seedTwoEmailsAndPhone(t, db, time.Now().Add(time.Hour))
	regResolvedStore(t, "s", func(_ context.Context, u datexport.ErasedUser, _ bool) (int, error) {
		n := 1
		for _, k := range []datexport.IdentityKind{datexport.IdentityEmail, phoneKind} {
			if _, ok := u.Identity(k); ok {
				n++
			}
		}
		return n, nil
	})
	wantStoreRows(t, mustErase(t, app, "u1", WithEraseDryRun()), "s", 4)
}

func TestEraseKeepsKeysOthersStillUse(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		datexport.Reset(t)
		local := teststorage.New(t, t.TempDir())
		store := &deleteLog{Storage: local}
		app := NewApp(WithDB(db), WithFileStorage(store))
		_ = regDef(app, "profiles", entity.EntityConfig{Table: "profiles", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: []schema.Field{{Name: "avatar", Type: schema.Image}, {Name: "avatar_variants", Type: schema.JSON}, {Name: "owner_id", Type: schema.String}}})
		_ = regDef(app, "posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "cover", Type: schema.Image}}})
		mustAutoMigrate(t, db, app)
		put := func(name string) string { return uploadAvatar(t, local, name, name+".png") }
		victimAvatar, victimVariant, victimCover, ownAvatar, ownVariant := put("v-avatar"), put("v-variant"), put("v-cover"), put("own-avatar"), put("own-variant")
		const external, ts = "https://cdn.example.com/x.png", "'2024-01-01T00:00:00Z'"
		ins := `INSERT INTO profiles (id, avatar, avatar_variants, owner_id, created_at, updated_at) VALUES ($1, $2, $3, $4, ` + ts + `, ` + ts + `)`
		privExec(t, db, ins, "v", victimAvatar, `[{"storage_ref": "`+victimVariant+`", "width": 320}]`, "u2")
		privExec(t, db, `INSERT INTO posts (id, cover, created_at, updated_at) VALUES ('c', $1, `+ts+`, `+ts+`)`, victimCover)
		privExec(t, db, ins, "p1", victimAvatar, `[{"storage_ref":"`+victimVariant+`"},{"storage_ref":"`+ownVariant+`"}]`, "u1")
		privExec(t, db, ins, "p2", victimCover, nil, "u1")
		privExec(t, db, ins, "p3", ownAvatar, nil, "u1")
		privExec(t, db, ins, "p4", external, `[{"storage_ref":"`+external+`"}]`, "u1")
		mustErase(t, app, "u1")
		for _, k := range []string{victimAvatar, victimVariant, victimCover} {
			checkStatus(t, serveUpload(t, local, k), http.StatusOK)
		}
		for _, k := range []string{ownAvatar, ownVariant} {
			checkStatus(t, serveUpload(t, local, k), http.StatusNotFound)
		}
		checkFalsef(t, slices.Contains(store.keys, external), "passed external URL to Delete: %v", store.keys)
	})
}

// TestEraseUserData_RemovesStoredFiles pins CHAIN8-R1 (incomplete erasure,
// HIGH). App.Storage is set by WithFileStorage (app.go:642-650) as "the
// default upload.Storage used by CRUD handlers to persist files for Image
// and File entity fields", and crud's saveFilePart persists the storage key
// into the row's column (crud_upload.go saveFilePart, body[key] =
// ff.StorageRef). But
// EraseUserData (erase_data.go) is SQL-only: all three planes run
// DELETE/UPDATE statements and the whole file never references a.Storage,
// so the objects the erased rows referenced survive:
//
//	// Entity plane: hard-delete by owner column (no soft-delete filter).
//	for _, s := range ents {
//		n, err := eraseDelete(ctx, tx, s.table, s.owner, userID)
//
// The erasure contract claims export parity ("an erasure reaches exactly the
// tables an export does", erase_data.go:20-24) while ExportData dumps the
// same file-URL columns — the export plane discloses exactly the per-user
// data the erase plane cannot reach. The bytes stay publicly downloadable at
// the route uploads.md documents:
//
//	app.Router().Get("/uploads/{key...}", upload.ServeHandler(storage))
//
// Observable end to end here through the real primitives: files written via
// the production write path (file.ProcessFileField, what saveFilePart
// calls), rows owned by the erased user, then the documented download route
// mounted exactly as uploads.md shows. After a successful EraseReport the
// erased user's file must no longer be downloadable; the other user's file
// must survive.
func TestEraseUserData_RemovesStoredFiles(t *testing.T) {
	store := teststorage.New(t, t.TempDir())
	app, db := newProfilesEraseApp(t, WithFileStorage(store))
	k1, k2 := uploadAvatar(t, store, "u1-avatar-bytes", "avatar.png"), uploadAvatar(t, store, "u2-avatar-bytes", "avatar.png")
	privExec(t, db, `INSERT INTO profiles (id, avatar, owner_id, created_at, updated_at) VALUES ('p1', $1, 'u1', '2024-01-01T00:00:00Z', '2024-01-02T00:00:00Z'), ('p2', $2, 'u2', '2024-01-01T00:00:00Z', '2024-01-02T00:00:00Z')`, k1, k2)
	rec1 := serveUpload(t, store, k1)
	wantStatus(t, rec1, http.StatusOK)
	wantEq(t, rec1.Body.String(), "u1-avatar-bytes")
	wantStatus(t, serveUpload(t, store, k2), http.StatusOK)
	wantFalse(t, mustErase(t, app, "u1").TotalErased() < 1)
	wantEq(t, countWhere(t, db, "profiles", "owner_id", "u1"), 0)
	wantStatus(t, serveUpload(t, store, k1), http.StatusNotFound)
	ok, err := store.Exists(context.Background(), k1)
	checkFalsef(t, err == nil && ok, "SECURITY: [CHAIN8-R1] storage still holds %q", k1)
	checkStatus(t, serveUpload(t, store, k2), http.StatusOK)
}
