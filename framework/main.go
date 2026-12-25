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
	"strings"
	"sync"
	"syscall"

	coremig "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/dsnredact"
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
		a.runVersionedMigrationsFn = a.runVersionedMigrations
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
// migrations, auto-migrate, seeds) and exits without serving. "app migrate
// generate <name>" writes the next versioned SQL file and schema snapshot
// from the app's own entity declarations, with no gofastr.yml, and skips
// versioned migrations, auto-migrate, seeds and serving. Any other command
// line starts the app on addr. It exits 0 on success, 1 when the run fails
// and 2 on a malformed migrate command, including "migrate" after another argument.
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
	generate    bool
	gen         generateArgs
}

// generateArgs are the options of "migrate generate".
type generateArgs struct {
	name, migrationsDir, snapshotPath, group string
	byHand                                   []string
	dialect                                  migrate.Dialect
	dialectSet                               bool
}

// parseMain reads argv. done reports that the command was answered (help
// or a malformed command), with code as the exit status.
func parseMain(argv []string, stdout, stderr io.Writer) (cmd mainCommand, code int, done bool) {
	cmd.name = "app"
	if len(argv) > 0 {
		cmd.name = filepath.Base(argv[0])
	}
	cmd.usage = fmt.Sprintf("usage: %[1]s migrate [up]\n       %[1]s migrate generate <name> [--migrations=dir] [--snapshot=path] [--driver=sqlite|postgres] [--group=name] [--by-hand=table,...]\n\n"+
		"migrate [up] applies the app's schema (versioned migrations, auto-migrate, seeds) and exits.\n"+
		"migrate generate writes the next numbered SQL migration and the schema snapshot from the app's\n"+
		"entity declarations, skipping versioned migrations, auto-migrate and seeds. --migrations defaults\n"+
		"to migrations, --snapshot to <migrations>/schema.snapshot.json; --db is a synonym for --driver,\n"+
		"which defaults to the dialect of the app's database. --by-hand names tables that a migration you\n"+
		"wrote yourself makes what the app declares: the snapshot records them, the new file leaves them out.\n", cmd.name)
	if len(argv) >= 2 && argv[1] == "migrate" {
		return parseMigrate(cmd, argv[2:], stdout, stderr)
	}
	if len(argv) > 1 && slices.Contains(argv[2:], "migrate") {
		fmt.Fprintf(stderr, "%s: migrate must be the first argument, got %q\n%s", cmd.name, argv[1:], cmd.usage)
		return cmd, 2, true
	}
	return cmd, 0, false
}

// parseMigrate reads the arguments after "migrate".
func parseMigrate(cmd mainCommand, args []string, stdout, stderr io.Writer) (mainCommand, int, bool) {
	if len(args) == 1 && isHelpArg(args[0]) {
		fmt.Fprint(stdout, cmd.usage)
		return cmd, 0, true
	}
	if len(args) >= 1 && args[0] == "generate" {
		return parseGenerate(cmd, args[1:], stdout, stderr)
	}
	if len(args) > 1 || (len(args) == 1 && args[0] != "up") {
		fmt.Fprintf(stderr, "%s: unknown migrate arguments %q\n%s", cmd.name, args, cmd.usage)
		return cmd, 2, true
	}
	cmd.migrate = true
	return cmd, 0, false
}

// isHelpArg reports whether arg asks for the usage text.
func isHelpArg(arg string) bool {
	return arg == "-h" || arg == "--help" || arg == "help"
}

// parseGenerate reads the arguments after "migrate generate".
func parseGenerate(cmd mainCommand, args []string, stdout, stderr io.Writer) (mainCommand, int, bool) {
	refuse := func(format string, a ...any) (mainCommand, int, bool) {
		fmt.Fprintf(stderr, "%s migrate generate: %s\n%s", cmd.name, fmt.Sprintf(format, a...), cmd.usage)
		return cmd, 2, true
	}
	if len(args) == 1 && args[0] == "help" {
		fmt.Fprint(stdout, cmd.usage)
		return cmd, 0, true
	}
	g := generateArgs{migrationsDir: "migrations"}
	var positional []string
	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			fmt.Fprint(stdout, cmd.usage)
			return cmd, 0, true
		}
		if !strings.HasPrefix(arg, "-") {
			positional = append(positional, arg)
			continue
		}
		if msg := g.setFlag(arg); msg != "" {
			return refuse("%s", msg)
		}
	}
	switch len(positional) {
	case 0:
		return refuse("missing the migration name")
	case 1:
		g.name = positional[0]
	default:
		return refuse("unexpected arguments %q after the migration name", positional[1:])
	}
	if g.snapshotPath == "" {
		g.snapshotPath = filepath.Join(g.migrationsDir, "schema.snapshot.json")
	}
	cmd.generate, cmd.gen = true, g
	return cmd, 0, false
}

// setFlag records one --key=value flag of "migrate generate" and returns
// why it is refused, or "" when it is accepted.
func (g *generateArgs) setFlag(arg string) string {
	name, ok := strings.CutPrefix(arg, "--")
	if !ok {
		name = strings.TrimPrefix(arg, "-")
	}
	key, value, _ := strings.Cut(name, "=")
	if !slices.Contains(generateFlags, key) {
		return fmt.Sprintf("unknown flag %q", arg)
	}
	if value == "" {
		return fmt.Sprintf("flag %q needs a value, as --%s=<value>", arg, key)
	}
	switch key {
	case "migrations":
		g.migrationsDir = value
	case "snapshot":
		g.snapshotPath = value
	case "driver", "db":
		dialect, ok := migrate.ParseDialect(value)
		if !ok {
			return fmt.Sprintf("--%s=%q: want sqlite or postgres", key, value)
		}
		g.dialect, g.dialectSet = dialect, true
	case "group":
		if err := coremig.ValidateGroupName(value); err != nil {
			return fmt.Sprintf("--group=%q: %v", value, err)
		}
		g.group = value
	case "by-hand":
		g.byHand = append(g.byHand, strings.Split(value, ",")...)
	}
	return ""
}

// generateFlags are the flag names "migrate generate" accepts.
var generateFlags = []string{"migrations", "snapshot", "driver", "db", "group", "by-hand"}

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
		fmt.Fprintf(stderr, "%s: %v\n", cmd.name, dsnredact.Error(err))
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
	if cmd.generate {
		return runMigrateGenerate(app, cmd, stdout, stderr)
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

// errStoppedBeforeWritten is the answer to a stop that lands before the
// migration file is written.
var errStoppedBeforeWritten = errors.New("stopped before the migration was written")

// runMigrateGenerate writes the next migration from the app's migration
// plan. It runs as a boot phase of the services host: an App already
// stopped is refused, and a stop or a signal during the run tears the
// app down (OnStop included) only after the phase in flight returns. It
// initializes plugins and batteries for their schema and skips versioned
// migrations, auto-migrate, seeds, start hooks and binding; DB-writing
// setup or battery Init (e.g. admin SavedViews, auth Init) still runs.
func runMigrateGenerate(app *App, cmd mainCommand, stdout, stderr io.Writer) (code int) {
	fail := func(err error) int {
		fmt.Fprintf(stderr, "%s migrate generate: %v\n", cmd.name, dsnredact.Error(err))
		return 1
	}
	admitted, err := app.admit(context.Background(), servicesHost{})
	if err != nil {
		return fail(err)
	}
	if !admitted {
		return fail(errStoppedBeforeWritten)
	}
	defer func() {
		if err := app.abortRun(nil); err != nil && code == 0 {
			code = fail(fmt.Errorf("shutdown: %w", err))
		}
	}()
	if !app.Config.DisableSignalHandling {
		defer app.shutdownOnSignal()()
	}
	rep, err := app.generateMigration(cmd.gen)
	if err != nil {
		return fail(err)
	}
	if len(cmd.gen.byHand) > 0 {
		fmt.Fprintf(stdout, "%s migrate generate: recorded in the snapshot, made by hand: %s\n", cmd.name, strings.Join(cmd.gen.byHand, ", "))
	}
	if rep.Path == "" {
		fmt.Fprintf(stdout, "%s migrate generate: schema is up to date\n", cmd.name)
		return 0
	}
	fmt.Fprintf(stdout, "%s migrate generate: generated %s\n", cmd.name, rep.Path)
	if len(rep.Drops) > 0 {
		fmt.Fprintf(stderr, "%s migrate generate: warning: destructive: migrate up will run %s\n", cmd.name, strings.Join(rep.Drops, ", "))
		fmt.Fprintf(stderr, "%s migrate generate: review data-copy and rename steps: a drop can lose data, and Down restores the shape, not deleted data; declare Renames on the entity instead of dropping and re-adding\n", cmd.name)
	}
	if !rep.Reversible {
		fmt.Fprintf(stderr, "%s migrate generate: note: this migration has no Down section (no safe inverse): it is not reversible\n", cmd.name)
	}
	return 0
}

// generateMigration resolves the dialect, initializes the plugins and
// writes the migration file, refusing to go on once a stop was requested.
func (a *App) generateMigration(g generateArgs) (migrate.MigrationReport, error) {
	dialect, err := a.generateDialect(g)
	if err != nil {
		return migrate.MigrationReport{}, err
	}
	if err := a.InitPlugins(); err != nil {
		return migrate.MigrationReport{}, fmt.Errorf("init plugins: %w", err)
	}
	if a.stopRequestedNow() {
		return migrate.MigrationReport{}, errStoppedBeforeWritten
	}
	rep, err := migrate.GenerateMigrationReport(a.MigrationPlan(), g.name, migrate.MigrationFileOptions{
		MigrationsDir: g.migrationsDir,
		SnapshotPath:  g.snapshotPath,
		Dialect:       dialect,
		Group:         g.group,
		ByHand:        g.byHand,
	})
	if err != nil {
		return migrate.MigrationReport{}, err
	}
	if a.stopRequestedNow() {
		if rep.Path == "" {
			return migrate.MigrationReport{}, errStoppedBeforeWritten
		}
		return migrate.MigrationReport{}, fmt.Errorf("stopped while the migration was written to %q", rep.Path)
	}
	return rep, nil
}

// generateDialect is the --driver dialect, else the app database's.
func (a *App) generateDialect(g generateArgs) (migrate.Dialect, error) {
	if g.dialectSet {
		return g.dialect, nil
	}
	if a.DB == nil {
		return "", errors.New("no dialect: pass --driver=sqlite|postgres, or give the app a database with framework.WithDB")
	}
	return migrate.DetectDialectStrictContext(a.appCtx, a.DB)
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
