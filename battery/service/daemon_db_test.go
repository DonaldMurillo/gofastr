package service

import (
	"context"
	"database/sql"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
)

// Run closes the app.db AppOptions opened before it returns, whether the
// run stopped or never started, so nothing holds the file afterwards.
func TestRunClosesTheAppDB(t *testing.T) {
	t.Setenv("GOFASTR_ISOLATION", "off")
	t.Setenv("GOFASTR_ROLE", "")
	t.Setenv("GOFASTR_SETUP", "")

	closed := func(t *testing.T, db *sql.DB) {
		t.Helper()
		if err := db.Ping(); err == nil {
			t.Fatal("app.db still open after Run returned")
		}
	}

	t.Run("stopped", func(t *testing.T) {
		b, _, _ := testBattery(t, runtime.GOOS, Config{})
		opened := make(chan *sql.DB, 1)
		ready := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- b.Run(ctx, []string{"service", "run"}, func(rt Runtime) (*framework.App, error) {
				opts, err := rt.AppOptions()
				if err != nil {
					return nil, err
				}
				app := framework.NewApp(append(opts, framework.WithConfig(framework.AppConfig{Name: "svctest"}))...)
				app.OnReady(func(string) { close(ready) })
				opened <- app.DB
				return app, nil
			})
		}()
		select {
		case <-ready:
		case err := <-done:
			t.Fatalf("run exited before ready: %v", err)
		case <-time.After(20 * time.Second):
			t.Fatal("run never became ready")
		}
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Fatal("run did not stop")
		}
		closed(t, <-opened)
	})

	t.Run("build failed", func(t *testing.T) {
		b, _, _ := testBattery(t, runtime.GOOS, Config{})
		var db *sql.DB
		err := b.Run(context.Background(), []string{"service", "run"}, func(rt Runtime) (*framework.App, error) {
			opts, err := rt.AppOptions()
			if err != nil {
				return nil, err
			}
			db = framework.NewApp(opts...).DB
			return nil, errors.New("builder gave up")
		})
		if err == nil {
			t.Fatal("Run returned nil for a failed build")
		}
		closed(t, db)
	})
}
