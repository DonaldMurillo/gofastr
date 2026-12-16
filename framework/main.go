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
	"runtime/debug"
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
	defer a.StatementCache().Reset()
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

// MainFunc is Main for an app whose setup touches the database, such as
// WithAuditLog, an auth manager's Init or a database queue. It reads the
// command line first, so "app migrate --help" and a malformed command
// exit without building the app; then it calls build for the app and the
// address to serve on. An error from build exits 1 with one line naming
// it; a panic exits 1 with that line and the panic's stack.
func MainFunc(build func() (*App, string, error)) {
	mainExit(runMainFunc(build, os.Args, os.Stdout, os.Stderr))
}

// mainCommand is what a command line asks Main to do.
type mainCommand struct {
	name, usage string
	migrate     bool
}

// parseMain reads argv. done reports that the command was answered (help
// or a malformed command), with code as the exit status.
func parseMain(argv []string, stdout, stderr io.Writer) (cmd mainCommand, code int, done bool) {
	cmd.name = "app"
	if len(argv) > 0 {
		cmd.name = filepath.Base(argv[0])
	}
	cmd.usage = fmt.Sprintf("usage: %s migrate [up]\n\nApplies the app's schema (versioned migrations, auto-migrate, seeds) and exits.\n", cmd.name)
	if len(argv) >= 2 && argv[1] == "migrate" {
		args := argv[2:]
		if len(args) == 1 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
			fmt.Fprint(stdout, cmd.usage)
			return cmd, 0, true
		}
		if len(args) > 1 || (len(args) == 1 && args[0] != "up") {
			fmt.Fprintf(stderr, "%s: unknown migrate arguments %q\n%s", cmd.name, args, cmd.usage)
			return cmd, 2, true
		}
		cmd.migrate = true
		return cmd, 0, false
	}
	if len(argv) > 1 && slices.Contains(argv[2:], "migrate") {
		fmt.Fprintf(stderr, "%s: migrate must be the first argument, got %q\n%s", cmd.name, argv[1:], cmd.usage)
		return cmd, 2, true
	}
	return cmd, 0, false
}

func runMain(app *App, argv []string, addr string, stdout, stderr io.Writer) int {
	cmd, code, done := parseMain(argv, stdout, stderr)
	if done {
		return code
	}
	return cmd.run(app, addr, stdout, stderr)
}

func runMainFunc(build func() (*App, string, error), argv []string, stdout, stderr io.Writer) int {
	cmd, code, done := parseMain(argv, stdout, stderr)
	if done {
		return code
	}
	app, addr, stack, err := buildSafe(build)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", cmd.name, err)
		_, _ = stderr.Write(stack)
		return 1
	}
	return cmd.run(app, addr, stdout, stderr)
}

// buildSafe calls build, turning a panic, or a nil App, into an error.
// A panic also returns its stack, so the failing line is not lost.
func buildSafe(build func() (*App, string, error)) (app *App, addr string, stack []byte, err error) {
	defer func() {
		if v := recover(); v != nil {
			app, stack, err = nil, debug.Stack(), fmt.Errorf("build: %v", v)
		}
	}()
	app, addr, err = build()
	if err == nil && app == nil {
		err = errors.New("build returned no App")
	}
	return app, addr, nil, err
}

func (cmd mainCommand) run(app *App, addr string, stdout, stderr io.Writer) int {
	if cmd.migrate {
		return runMigrate(app, addr, cmd.name, stdout, stderr)
	}
	if err := app.Start(addr); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(stderr, "%s: %v\n", cmd.name, err)
		return 1
	}
	return 0
}

func runMigrate(app *App, addr, name string, stdout, stderr io.Writer) int {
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
