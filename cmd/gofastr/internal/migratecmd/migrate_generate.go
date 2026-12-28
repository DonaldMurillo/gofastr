package migratecmd

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/framework"
)

func runMigrateGenerate(args []string) {
	opts := parseMigrateGenOptions(args)
	dialect := validateMigrateGenOptions(opts)
	reg, dialect, ok := loadGeneratePlan(opts, dialect)
	if !ok {
		return
	}
	rep, err := framework.GenerateMigrationReport(
		framework.MigrationPlan{Registry: reg},
		opts.name,
		framework.MigrationFileOptions{
			MigrationsDir: opts.migrationsDir,
			SnapshotPath:  opts.snapshotPath,
			Dialect:       dialect,
			Group:         opts.group,
			ByHand:        opts.byHand,
		},
	)
	if err != nil {
		cli.Fail("Generate failed: %v", err)
		cli.OsExit(1)
	}
	if len(opts.byHand) > 0 {
		cli.Success("Recorded in the snapshot, made by hand: %s", strings.Join(opts.byHand, ", "))
	}
	printGenerateReport(rep)
}

func validateMigrateGenOptions(opts migrateGenOptions) framework.Dialect {
	if opts.name == "" {
		cli.UsageFail("Usage: gofastr migrate generate <name> --from=<gofastr.yml> [--migrations=dir] [--snapshot=path] [--driver=name] [--by-hand=table,...]")
	}
	if opts.from == "" {
		cli.UsageFail("An app spec is required: pass --from=<gofastr.yml>.")
	}
	if opts.group != "" {
		if err := migrate.ValidateGroupName(opts.group); err != nil {
			cli.UsageFail("%v", err)
		}
	}
	dialect, err := generateDialect(opts.driver)
	if err != nil {
		cli.UsageFail("%v", err)
	}
	return dialect
}

func loadGeneratePlan(opts migrateGenOptions, dialect framework.Dialect) (*framework.Registry, framework.Dialect, bool) {
	bp, err := appspec.LoadAppSpec(opts.from)
	if err != nil {
		cli.Fail("Failed to load app spec %s: %v", opts.from, err)
		cli.OsExit(1)
		return nil, "", false
	}
	if !opts.driverSet {
		if dialect, err = specDialect(bp, dialect); err != nil {
			cli.Fail("app spec %s %v", opts.from, err)
			cli.OsExit(1)
			return nil, "", false
		}
	}
	if len(bp.Entities) == 0 {
		cli.Fail("App spec %s declares no entities.", opts.from)
		cli.OsExit(1)
		return nil, "", false
	}
	reg := framework.NewRegistry()
	if err := registerSpecEntities(reg, bp.Entities); err != nil {
		cli.Fail("%v", err)
		cli.OsExit(1)
		return nil, "", false
	}
	return reg, dialect, true
}

func printGenerateReport(rep framework.MigrationReport) {
	if rep.Path == "" {
		cli.Success("Schema is up to date: nothing to generate.")
		return
	}
	cli.Success("Generated %s", rep.Path)
	if len(rep.Drops) > 0 {
		cli.Warn("Destructive: `gofastr migrate up` will run %s.", strings.Join(rep.Drops, ", "))
		cli.Info("Review data-copy and rename steps: a drop can lose data, and Down restores the shape, not deleted data. Declare a rename (entity renames: in the app spec) instead of dropping and re-adding.")
	}
	cli.Info("Review it, commit it, then run `gofastr migrate up`.")
	if !rep.Reversible {
		cli.Info("Note: this migration has no Down section (no safe inverse): it is not reversible.")
	}
}

func generateDialect(driver string) (framework.Dialect, error) {
	if d, ok := framework.ParseDialect(driver); ok {
		return d, nil
	}
	return "", fmt.Errorf("migrate generate writes SQLite or Postgres DDL; --db=%q is neither (use sqlite or postgres)", driver)
}

func registerSpecEntities(reg *framework.Registry, decls []framework.EntityDeclaration) error {
	for _, decl := range decls {
		cfg, err := decl.Config()
		if err != nil {
			return fmt.Errorf("entity %q: %w", decl.Name, err)
		}
		if err := reg.Register(framework.Define(decl.Name, cfg)); err != nil {
			return fmt.Errorf("entity %q: %w", decl.Name, err)
		}
	}
	return nil
}

func specDialect(bp appspec.AppSpec, fallback framework.Dialect) (framework.Dialect, error) {
	driver, err := bp.App.DatabaseDriver()
	if err != nil {
		return "", err
	}
	if driver == "" {
		return fallback, nil
	}
	dialect, err := generateDialect(project.CanonicalDBDriver(driver))
	if err != nil {
		return "", fmt.Errorf("sets app.db.driver %q: %w", bp.App.DBDriver, err)
	}
	return dialect, nil
}

type migrateGenOptions struct {
	name          string
	from          string
	migrationsDir string
	snapshotPath  string
	driver        string
	driverSet     bool // --db or --driver was passed; it wins over the app spec
	group         string
	byHand        []string
}

func parseMigrateGenOptions(args []string) migrateGenOptions {
	opts := migrateGenOptions{
		migrationsDir: "migrations",
		driver:        "sqlite3",
	}
	for _, arg := range args {
		switch {
		case strings.HasPrefix(arg, "--from="):
			opts.from = strings.TrimPrefix(arg, "--from=")
		case strings.HasPrefix(arg, "--migrations="):
			opts.migrationsDir = strings.TrimPrefix(arg, "--migrations=")
		case strings.HasPrefix(arg, "--snapshot="):
			opts.snapshotPath = strings.TrimPrefix(arg, "--snapshot=")
		case strings.HasPrefix(arg, "--db="), strings.HasPrefix(arg, "--driver="):
			v, _ := migrateDriverFlag(arg)
			opts.driver = project.CanonicalDBDriver(v)
			opts.driverSet = true
		case strings.HasPrefix(arg, "--group="):
			opts.group = strings.TrimPrefix(arg, "--group=")
		case strings.HasPrefix(arg, "--by-hand="):
			opts.byHand = append(opts.byHand, strings.Split(strings.TrimPrefix(arg, "--by-hand="), ",")...)
		case strings.HasPrefix(arg, "--"):
		default:
			if opts.name == "" {
				opts.name = arg
			}
		}
	}
	if opts.snapshotPath == "" {
		opts.snapshotPath = filepath.Join(opts.migrationsDir, "schema.snapshot.json")
	}
	return opts
}
