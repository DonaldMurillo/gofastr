package framework

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/lifecycle"
)

// The numbers in this file are the guides', written out: a test that
// compared with the code's own constant would follow it when it moves.

func TestReadinessChecksHave5Seconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app := NewApp()
		app.RegisterReadiness("stuck", func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
		_, readyz := app.healthHandlers()
		w := httptest.NewRecorder()
		start := time.Now()
		if readyz(w, httptest.NewRequest(http.MethodGet, "/readyz", nil)); w.Code != http.StatusServiceUnavailable {
			t.Errorf("/readyz with a stuck check = %d, want 503", w.Code)
		}
		if took := time.Since(start); took != 5*time.Second {
			t.Errorf("a stuck check held readiness for %v, want 5s", took)
		}
	})
}

// drainProgram stops an app that serves every interface. It is built and run
// because a test binary, and any app on a loopback address, drains for 0s.
const drainProgram = `package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework"
)

func main() {
	app := framework.NewApp()
	app.OnReady(func(string) { go func() { _ = app.Shutdown(context.Background()) }() })
	_ = app.Start("0.0.0.0:0")
}
`

func TestReadinessDrainIs5SecondsInProduction(t *testing.T) {
	dir := t.TempDir()
	src, bin := filepath.Join(dir, "main.go"), filepath.Join(dir, "app.exe")
	if err := os.WriteFile(src, []byte(drainProgram), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-o", bin, src).CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	cmd.Dir = dir
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "GOFASTR_") })
	start := time.Now()
	out, err := cmd.CombinedOutput()
	took := time.Since(start)
	if err != nil || !strings.Contains(string(out), "readiness draining") {
		t.Fatalf("the app never drained: %v\n%s", err, out)
	}
	if took < 5*time.Second || !strings.Contains(string(out), `"configured":"5s"`) {
		t.Errorf("the app stopped after %v, want a 5s drain:\n%s", took, out)
	}
}

func TestShutdownHas15Seconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app := NewApp()
		// What a signal gives the open requests; under test the readiness
		// drain adds nothing.
		if got := app.signalShutdownTimeout(); got != 15*time.Second {
			t.Errorf("a signal gives Shutdown %v, want 15s", got)
		}
		app.Lifecycle().PrependDrainer(lifecycle.DrainFunc(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }))
		start := time.Now()
		if err := app.runStopHooks(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a drainer that waits for its deadline: %v", err)
		}
		if took := time.Since(start); took != 15*time.Second {
			t.Errorf("the drainers had %v, want 15s", took)
		}
	})
}

func TestRetentionIsSweptHourly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app, db := newIdentityEraseApp(t)
		defer db.Close()
		seed := func(user string) { seedRetention(t, db, "", user, "s", user+"@x.test", time.Now().Add(-time.Hour)) }
		held := func(user string) bool { return countWhere(t, db, eraseIdentitiesTable, "user_id", user) != 0 }
		seed("at-start")
		ctx, cancel := context.WithCancel(t.Context())
		app.startRetentionSweep(ctx)
		defer func() { cancel(); <-app.retentionSweepDone }()
		time.Sleep(time.Second)
		if held("at-start") {
			t.Error("the sweep at startup left an expired row")
		}
		seed("later")
		time.Sleep(time.Hour - 2*time.Second)
		if !held("later") {
			t.Error("a row was swept before the hour was up")
		}
		time.Sleep(2 * time.Second)
		if held("later") {
			t.Error("the hourly sweep left an expired row")
		}
	})
}

// pageSpy is the database's own driver, recording the last argument of every
// paged read of tags: its LIMIT.
type pageSpy struct {
	sqlite driver.Driver
	limits []any
}

type pageSpyConn struct {
	driver.Conn
	spy *pageSpy
}

func (s *pageSpy) Connect(context.Context) (driver.Conn, error) {
	c, err := s.sqlite.Open(":memory:")
	return pageSpyConn{c, s}, err
}

func (s *pageSpy) Driver() driver.Driver { return s.sqlite }

func (c pageSpyConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "tags") && strings.Contains(q, " LIMIT $") {
		c.spy.limits = append(c.spy.limits, args[len(args)-1].Value)
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
}

func TestExportReads1000RowsAPage(t *testing.T) {
	spy := &pageSpy{sqlite: openSQLiteMem(t).Driver()}
	db := sql.OpenDB(spy)
	db.SetMaxOpenConns(1)
	defer db.Close()
	app := newExportTestAppOn(t, db)
	if _, err := db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 1001)
		INSERT INTO tags (id, name, created_at, updated_at)
		SELECT 'g'||i, 'go', '2024-02-01T00:00:00.000000Z', '2024-02-01T00:00:00.000000Z' FROM n`); err != nil {
		t.Fatal(err)
	}
	for _, opts := range [][]ExportOption{nil, {WithExportPageSize(0)}} {
		spy.limits = nil
		if err := app.ExportData(t.Context(), t.TempDir(), opts...); err != nil {
			t.Fatal(err)
		}
		if want := []any{int64(1000), int64(1000)}; !slices.Equal(spy.limits, want) {
			t.Errorf("1,001 rows were read with limits %v, want %v", spy.limits, want)
		}
	}
}
