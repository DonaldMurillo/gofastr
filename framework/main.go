package framework

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sync"
	"syscall"

	coremig "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// WithMigrations has the app apply versioned migrations: register adds
// them to a Migrator on the app's database, and Start applies the pending
// ones before auto-migrate. Each call adds another register function.
func WithMigrations(register func(m *coremig.Migrator)) AppOption {
	if register == nil {
		panic("framework: WithMigrations: nil register function")
	}
	return func(a *App) {
		a.versionedMigrations = append(a.versionedMigrations, register)
	}
}

func (a *App) runVersionedMigrations() error {
	if len(a.versionedMigrations) == 0 {
		return nil
	}
	if a.DB == nil {
		return errors.New("versioned migrations: WithMigrations needs a database; pass framework.WithDB")
	}
	dialect, err := migrate.DetectDialectStrictContext(a.appCtx, a.DB)
	if err != nil {
		return fmt.Errorf("versioned migrations: %w", err)
	}
	m := coremig.New(a.DB, coremig.WithDialect(dialect))
	for _, register := range a.versionedMigrations {
		if err := registerMigrations(register, m); err != nil {
			return err
		}
	}
	if err := m.Up(a.appCtx); err != nil {
		return fmt.Errorf("versioned migrations: %w", err)
	}
	return nil
}

func registerMigrations(register func(*coremig.Migrator), m *coremig.Migrator) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("versioned migrations: register function panicked: %v", v)
		}
	}()
	register(m)
	return nil
}

var mainExit = os.Exit

// migrateSignals delivers SIGINT and SIGTERM during a migrate run.
var migrateSignals = func() (<-chan os.Signal, func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	return ch, func() { signal.Stop(ch) }
}

// Main runs app as the program's entry point. "app migrate" (or "app
// migrate up") applies everything Start does to the database (versioned
// migrations, auto-migrate, seeds) and exits without serving; any other
// command line starts the app on addr. It exits 0 on success, 1 when the
// run fails and 2 on a malformed migrate command, including "migrate"
// after another argument.
func Main(app *App, addr string) {
	mainExit(runMain(app, os.Args, addr, os.Stdout, os.Stderr))
}

func runMain(app *App, argv []string, addr string, stdout, stderr io.Writer) int {
	name := "app"
	if len(argv) > 0 {
		name = filepath.Base(argv[0])
	}
	usage := fmt.Sprintf("usage: %s migrate [up]\n\nApplies the app's schema (versioned migrations, auto-migrate, seeds) and exits.\n", name)
	if len(argv) >= 2 && argv[1] == "migrate" {
		return runMigrate(app, argv[2:], addr, name, usage, stdout, stderr)
	}
	if len(argv) > 1 && slices.Contains(argv[2:], "migrate") {
		fmt.Fprintf(stderr, "%s: migrate must be the first argument, got %q\n%s", name, argv[1:], usage)
		return 2
	}
	if err := app.Start(addr); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 1
	}
	return 0
}

func runMigrate(app *App, args []string, addr, name, usage string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if len(args) > 1 || (len(args) == 1 && args[0] != "up") {
		fmt.Fprintf(stderr, "%s: unknown migrate arguments %q\n%s", name, args, usage)
		return 2
	}
	if app.DB == nil {
		fmt.Fprintf(stderr, "%s migrate: the app has no database; pass framework.WithDB\n", name)
		return 1
	}
	app.migrateOnly = true
	if !app.Config.DisableSignalHandling {
		defer app.shutdownOnSignal()()
	}
	if err := app.Start(addr); err != nil {
		fmt.Fprintf(stderr, "%s migrate: %v\n", name, err)
		return 1
	}
	if !app.migrateDone {
		fmt.Fprintf(stderr, "%s migrate: stopped before the schema was applied\n", name)
		return 1
	}
	fmt.Fprintf(stdout, "%s migrate: schema is up to date\n", name)
	return 0
}

// shutdownOnSignal shuts the app down on SIGINT or SIGTERM, which cancels
// the migration in flight. It stops listening at the first signal, so a
// second one kills the process if the shutdown hangs. The returned func
// stops listening.
func (a *App) shutdownOnSignal() func() {
	sigs, stop := migrateSignals()
	var once sync.Once
	stopSignals := func() { once.Do(stop) }
	done := make(chan struct{})
	go func() {
		select {
		case <-sigs:
			stopSignals()
			ctx, cancel := context.WithTimeout(context.Background(), a.signalShutdownTimeout())
			defer cancel()
			_ = a.Shutdown(ctx)
		case <-done:
		}
	}()
	return func() {
		stopSignals()
		close(done)
	}
}
