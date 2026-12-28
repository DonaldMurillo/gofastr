# Migrations

GoFastr supports two complementary migration paths that share the same DDL type mapping:

1. **Boot auto-migrate (`framework.AutoMigrate`):** Runs on `App.Start` to create missing tables (with their foreign keys), indexes, and columns (`ALTER TABLE ADD COLUMN`). A relation added to a table that already exists gets its column at boot but no foreign key; `gofastr migrate generate` writes one, and `migrate.DiffSchema`, which reads the live database, adds it. Each boot logs one warning for every foreign key you declared that the database lacks or holds with another target or `OnDelete`. If `migrate generate` writes nothing for such a key, because the snapshot already records it, apply `DiffSchema`'s changes or add the key in a migration by hand. Strictly additive—boot never drops, renames, or retypes columns. It never drops an index either: an index you change under the same name (made unique, or moved to other columns) stays as it was, and boot logs a warning when that leaves a unique index you declared out of force. See [Changed indexes](#changed-indexes). Best for development and entity-driven apps.
2. **Versioned SQL migrations (`core/migrate`):** Runs numbered `.sql` files with checksums, locks, dirty-state tracking, and `Down` rollbacks. Best for data backfills, renames, destructive changes, and controlled production rollouts.

Neither path migrates rows from another database; see [Data export & import](data-export.md#what-this-does-not-do) for one-off copy jobs.

If you need to detect the dialect yourself, use `migrate.DetectDialectStrictContext(ctx, db)` from `framework/migrate`, or `query.ProbePostgresStrict(ctx, db)` from `core/query` on a `*sql.DB` pool. Both retry transient failures, treat deterministic non-Postgres errors (such as SQLite's `no such function: version`) as non-Postgres without retrying, return a DSN-redacted error if the database stays unreachable, and stop probing or waiting to retry when `ctx` ends. Auto-migration, schema diffing, seeding, the stale owner foreign key scan, and the SQL stores (`outbox`, `access`, `audit`, `bulk`, `embed`, `desktop`, `queue`, `webhook`, `admin`, `middleware`, `a2a`, `featureflag`) all use the same strict probe. To ask once with no retries — including on an existing `*sql.Tx` or `*sql.Conn`, where a per-attempt timeout must not abort a caller-owned transaction — `query.ProbePostgres(ctx, q)` from `core/query` runs one `SELECT version()` check and returns the query's error instead of a guess.

## SQL file format

Put numbered SQL files in `./migrations` (e.g., `0001_create_posts.sql`):

```sql
-- +migrate Version 1
-- +migrate Name create_posts
-- +migrate Up
CREATE TABLE posts (
    id    TEXT PRIMARY KEY NOT NULL,
    title TEXT NOT NULL,
    body  TEXT
);
CREATE INDEX posts_title_idx ON posts (title);
-- +migrate Down
DROP INDEX posts_title_idx;
DROP TABLE posts;
```

- **Directives (case-sensitive):** `Version` (positive integer) and non-empty `Up` are required. `Name`, `Down`, `Group`, and `NoTransaction` are optional. Unknown or misspelled `-- +migrate` lines are rejected at parse time so a typo never silently merges `Down` into `Up`.
- **SQL sections:** A file with SQL before its first section is rejected even if its `Up` section is non-empty. If the migration hasn't been applied, move the SQL under `-- +migrate Up` (or `-- +migrate Down` for rollback SQL). If it has already been applied, remove the stray SQL from that file and put it in a new migration. Blank lines and SQL comments can precede the first section; block comments follow the selected SQL dialect.
- **Long SQL lines:** The migration file parser does not impose a line length limit. Database limits still apply.
- Before the first rollback, `migrate down` checks that every selected version is registered and has `Down` SQL beyond comments and separators. An empty section returns `ErrNoDown`. A missing registration reports the version and group. Both errors leave the whole selection applied. SQL syntax and execution errors can still occur after earlier rollbacks have committed.
- **Non-transactional migrations:** Add `-- +migrate NoTransaction` for statements Postgres forbids inside a transaction (`CREATE INDEX CONCURRENTLY`, `VACUUM`, `CREATE DATABASE`). On Postgres, statements are split and executed individually. The version is marked `dirty` before running and cleared on success; if it fails mid-way, reconcile manually and clear it with `migrate force`. On SQLite, a transaction the failed body opened itself (`BEGIN` without its `COMMIT`) is rolled back, and `foreign_keys` and `legacy_alter_table` go back to what they were.
- **Groups:** Add `-- +migrate Group <name>` to scope migrations to an optional feature or battery (`default` is reserved for ungrouped migrations). Versions are unique per `(group, version)`. Select groups with `--group=<name>` or `m.Up(ctx, "knowledge")`; keep groups schema-independent.

## CLI reference

```bash
gofastr migrate up                                        # apply all pending migrations
gofastr migrate status --db-url=file:app.db               # show applied, pending, dirty, drift
gofastr migrate down 1                                    # roll back the latest N migrations
gofastr migrate generate add_email --from=gofastr.yml     # diff app spec against snapshot
gofastr migrate force 7                                   # mark version 7 applied (baseline/recover)
gofastr migrate force 7 --not-applied                     # mark version 7 pending again
gofastr migrate repair --from=gofastr.yml --apply         # repair legacy SQLite owner FKs
```

Key flags (valued flags use `--name=<value>`):
- `--db-url=<dsn>`: Defaults to the `DATABASE_URL` env var, then `.env.local`, `.env.<APP_ENV>`, and `.env` in that order. Missing dotenv files are skipped; when neither `--db-url` nor `DATABASE_URL` is set, every present dotenv file is parsed, so any malformed or unreadable dotenv file fails the command even when a higher-precedence file supplies the URL.
- `--db=<sqlite|postgres>` (or `--driver=`): Inferred from `postgres://` / `postgresql://` URLs; defaults to SQLite otherwise. A Postgres keyword string (`host=... dbname=...`) without this flag is refused with exit code `2`: pass `--db=postgres` or write the URL as `postgres://...`. An app spec whose `app.db.url` is one needs `app.db.driver` for `migrate generate`.
- `--create-db` (`up` only): Creates the database first via `migrate.EnsureDatabase` if missing (Postgres role needs `CREATEDB`). It does not create a name with a hyphen, a space or another special character, like `my-app`, but accepts such a database that already exists.
- `--group=<name>`: Repeatable filter for `up`/`down`/`status`; single-valued (not repeatable) for `force` and `generate`.
- `--from=<gofastr.yml>`, `--migrations=<dir>` (default `migrations`), `--snapshot=<path>` (default `migrations/schema.snapshot.json`).
- `--by-hand=<table>[,<table>]` (`generate` only): tables that a migration you wrote makes what the app declares. See [Changes you write by hand](#changes-you-write-by-hand).

## Versioned migrations in the app binary

`framework.WithMigrations(register)` gives the app its versioned migrations. `register` adds them to a `*migrate.Migrator` (`core/migrate`) on the app's database, in the `_migrations` table, with the dialect read from the database. `Start` applies the pending ones before auto-migrate, and fails the boot if one does not apply. Call `WithMigrations` more than once to add several register functions. With no `WithDB`, `Start` refuses to boot.

`framework.Main(app, addr)` replaces `app.Start(addr)` at the end of `main`. With `migrate` or `migrate up` as the first arguments it applies the schema and exits. With `migrate` anywhere else on the command line it exits `2`. Otherwise it calls `Start(addr)`:

<!-- gofastr:compile
import "database/sql"
import "io/fs"
import "github.com/DonaldMurillo/gofastr/core/migrate"
import "github.com/DonaldMurillo/gofastr/framework"
var db *sql.DB
var migrationFiles fs.FS // an embed.FS holding migrations/*.sql
-->
```go
func registerMigrations(m *migrate.Migrator) {
    paths, _ := fs.Glob(migrationFiles, "migrations/*.sql") // sorted
    for _, path := range paths {
        f, err := migrationFiles.Open(path)
        if err != nil {
            panic(err)
        }
        if err := m.RegisterFromReader(f); err != nil {
            panic(path + ": " + err.Error())
        }
        f.Close()
    }
}

func main() {
    app := framework.NewApp(
        framework.WithDB(db),
        framework.WithMigrations(registerMigrations),
    )
    framework.Main(app, ":8080")
}
```

Declare `migrationFiles` with `//go:embed migrations/*.sql` as an `embed.FS`, so the `.sql` files ship inside the binary. A panic in a register function fails `Start` and `migrate` like a failed migration does.

A register function can also call `m.Register(migrate.Migration{...})` directly. The RegisterMigrations function `gofastr init` writes in `entities/entities.go` does that.

| Command | What it does | Exit code |
|---|---|---|
| `./app` | `Start(addr)`: applies pending migrations, auto-migrates, seeds, serves | `0` after a clean shutdown, `1` if `Start` fails |
| `./app migrate`, `./app migrate up` | The same database steps (versioned migrations, auto-migrate, seeds, schema a battery declares in `Init`), then exits without binding a port or running `OnStart` or `OnReady` hooks | `0` when done, `1` when a step fails, the app has no database, or a signal stops it first |
| `./app migrate generate <name>` | Diffs the app's compiled Go schema (`app.Entity`, `App.Table`, `App.View`, `App.Routine`, and battery/plugin schema) against `migrations/schema.snapshot.json`, writes the next numbered `.sql` file, and updates the snapshot—skips versioned migrations, auto-migrate, seeds, and serving; no `gofastr.yml` needed | `0` when generated or up to date, `1` on generation/dialect error, `2` on bad arguments |
| `./app migrate <anything else>`, `./app -v migrate` | Prints usage and touches nothing | `2` (`-h`, `--help` and `help` print usage and exit `0`) |

`migrate` must be the first argument: a command line that has `migrate` anywhere else exits `2` instead of serving, so a mistyped `./app -v migrate` cannot start the server by accident. The check reads arguments, not flags, so a flag whose value is `migrate` (`./app --name migrate`) is refused too; write it as `--name=migrate`. `./app migrate` and `./app migrate up` take no app flags, so configure a migrate run (the database URL, for one) through environment variables; `./app migrate generate <name>` accepts `--migrations`, `--snapshot`, `--driver`/`--db`, `--group`, and `--by-hand`. Note that `migrate generate` still runs your `build` function and plugin/battery `Init` hooks to collect schema declarations: setup code or batteries that create their own tables during initialization (such as an auth manager's `Init`, `WithAuditLog`, or `battery/admin` with `SavedViews`) will still run against the configured database unless you skip DB-writing setup and pass `--driver=sqlite|postgres`. An app with its own commands checks them before calling `Main`, as in the example below. `OnStop` hooks still run when `migrate` exits, so a hook that closes a connection or flushes a buffer works the same as after serving. SIGINT or SIGTERM during `migrate` shuts the app down and exits `1`, unless `AppConfig.DisableSignalHandling` is set. A second signal kills the process if that shutdown hangs.

The binary has no `down`, `status` or `force`. Run those with the `gofastr migrate` CLI against the same database. The CLI reads the SQL files in `migrations/`, not the Go code that `WithMigrations` registers: without that directory it exits `1` with `directory 'migrations/' not found`, and `down` rolls back only versions that a file there registers, in the same group, with `Down` SQL.

### When setup touches the database: `framework.MainFunc`

`framework.Main` reads the command line only after `main` has built the app. Some setup already writes to the database: `app.WithAuditLog`, an auth manager's `Init` and `queue.NewDBQueue` create their tables when called. With the database down, `./app migrate --help` then fails or panics before it can print the help.

`framework.MainFunc(build)` reads the command line first. `./app migrate --help` and every command line the table above answers with `2` exit without calling `build`. Otherwise it calls `build`, then serves or migrates the App it returns, like `Main`. When `build` returns an error, panics, or returns a nil App, it prints `<binary>: <error>` and exits `1` without serving or migrating. A panic also prints its stack, so the line that panicked is not lost:

<!-- gofastr:compile
import "database/sql"
import "github.com/DonaldMurillo/gofastr/framework"
func openDB() (*sql.DB, error) { return nil, nil }
-->
```go
func main() {
    framework.MainFunc(buildApp)
}

func buildApp() (*framework.App, string, error) {
    db, err := openDB()
    if err != nil {
        return nil, "", err
    }
    app := framework.NewApp(framework.WithDB(db))
    app.WithAuditLog(framework.AuditConfig{})
    return app, ":8080", nil
}
```

`gofastr init` and `gofastr generate app` write `main.go` this way. With `Main`, a panic in setup before `Main` runs exits `2`, the exit code Go gives an unrecovered panic.

Return setup errors from `buildApp` and from every function it calls. `log.Fatal` or `os.Exit` in a helper ends the process inside `build`, so `MainFunc` never prints the error and deferred cleanup never runs. The `setupexit` check reports `log.Fatal`, `log.Fatalf`, `log.Fatalln`, `os.Exit` and `syscall.Exit` outside the body of `func main` (a function literal inside `main` counts as outside) in a package whose code refers to `framework.Main` or `framework.MainFunc`. In setup code it also reports a call statement that drops the error it returns. Setup code is `func main`, the build function passed to `MainFunc`, and the functions of the package they call directly, including a function literal called on the spot or deferred. A handler, or any other function setup only passes along, is not followed, since it runs later. Nor is a call through an interface or a func variable. `fmt.Print*`, `fmt.Fprint*` to `os.Stdout` or `os.Stderr`, and the `Write`, `WriteByte`, `WriteRune` and `WriteString` methods of `strings.Builder` and `bytes.Buffer` are exempt, and `_ = f()` drops an error on purpose. It skips `_test.go` files. `gofastr verify` runs it with the other analyzers. A panic is not reported: `MainFunc` recovers one in `build` and prints its stack.

## Declarative migration generation

From any GoFastr app that uses `framework.Main` or `framework.MainFunc` (including apps created with `gofastr init`), run `migrate generate` directly from your own Go code—no `gofastr.yml` needed:

```bash
go run . migrate generate add_email
# or with a built binary:
./myapp migrate generate add_email --migrations=migrations --driver=postgres
```

It diffs your compiled Go schema (`app.Entity`, `App.Table`, `App.View`, `App.Routine`, and plugin-declared schema) against `migrations/schema.snapshot.json`, writes the next numbered `.sql` file, and updates the snapshot. Commit both files, review the SQL, then run `./myapp migrate` or `gofastr migrate up`.

If your project starts from an optional `gofastr.yml` app spec, `gofastr migrate generate <name> --from=gofastr.yml` runs the same diff engine offline against that YAML file.

- **Adds & drops:** Emits `CREATE TABLE`, `ADD COLUMN`, `DROP COLUMN`, `DROP TABLE`, and index/unique changes. New `Required` columns without defaults are added nullable first (backfill rows, then tighten in the next migration). Table drops referenced by remaining foreign keys are refused.
- **Relations:** A `BelongsTo`, or a foreign key of a raw table, that you add, remove, point at another table or give another `OnDelete` on a table that already exists changes its foreign key. Postgres drops the old one before the other changes and adds the new one after them, which fails if existing rows violate it. The new one takes the place of any foreign key the table already has on the same columns onto the same key. SQLite adds a new column together with its foreign key when the column has no default, and rebuilds the table for every other change; there too the file fails and is rolled back if existing rows violate the new foreign key. A `ManyToMany` whose generated pivot would point at another table, or whose table has no foreign keys yet, is refused; [change that pivot by hand](#changes-you-write-by-hand).
- **Two entities on one table:** The table has the `BelongsTo` foreign keys and the indexes of all of them. If two declare a relation on one column, or an index of one name, the entity whose name sorts first counts. A column that is the `Scope.OwnerField` of one of them has no foreign key. Declare the same `Fields` in all of them: a column that one of them lacks is dropped or added again by the next file.
- **A relation's column that becomes the owner:** The owner column has no foreign key. Postgres drops the old one. On SQLite the file leaves it in the database, and the app names it in a warning when it starts. Take it out with [`gofastr migrate repair`](#cli-reference) before you drop the column, because SQLite does not drop a column that a foreign key uses.
- **Renames:** Undeclared renames look like drop + add and print a warning. Declare renames explicitly (`EntityConfig.Renames: {"old": "new"}` or `renames:` in `gofastr.yml`) to emit a non-destructive `RENAME COLUMN`; the index of a `Unique` column and an index in `Indices` without a `Name` get the name that goes with the new column, while an index you named keeps its name. A hint may stay after its rename has run: it does nothing once both columns exist. To give the old name to a new column, generate the rename first, then declare the new column and generate again; doing both at once is refused. In `gofastr.yml`, remove the hint in the same edit that declares the new column, since a spec may not rename a field it declares. So is a rename onto a name the table still uses, such as a swap or a merge of two columns: split it over several migrations, or write that migration by hand and remove the hint.
- **Type changes:** Treated as destructive (refused by `ApplySchemaDiff` unless `AllowDestructive` is set). Type-change detection catches type classes (e.g., `TEXT → INTEGER`) and compares character widths on Postgres (`VARCHAR(50) → VARCHAR(100)` emits `ALTER COLUMN ... TYPE`; SQLite ignores widths). Decimal precision/scale changes (`DECIMAL(10,2) → DECIMAL(19,4)`) are normalized away and should be hand-written; `RawType` columns are skipped. On Postgres, a key that changes from text to a number takes its foreign keys along: they are dropped first and added back once both sides have the new type.
- **SQLite table rebuilds:** Because SQLite cannot alter column types, constraints, or drop unique/indexed/FK columns in place, `migrate generate` emits a full table rebuild (`CREATE` + `INSERT ... SELECT` + `DROP` + `RENAME`) with no `Down`. Rebuilds on tables referenced by foreign keys, the table's own included unless the same file removes it and it is not `ON DELETE RESTRICT`, are refused by `generate` ([write that migration by hand](#changes-you-write-by-hand)). The one exception is a table the same file creates: its `ON DELETE CASCADE` or `SET NULL` foreign key does not stop the rebuild, but the file checks that table first and stops, changing nothing, if it already holds rows (boot may have created and filled it). The error then reads `CHECK constraint failed: <table> already holds rows and rebuilding <other> would delete or unlink them`; write that migration by hand too. The file also stops before a rebuild when a table the migrations did not make, one written by hand, by a battery or for an `Unmanaged` entity, holds an `ON DELETE CASCADE`, `SET NULL` or `SET DEFAULT` foreign key to the rebuilt table; the error reads `a table the migrations did not make holds ...`. An `Unmanaged` entity that declares such an `OnDelete` is refused by `generate` already. A rebuild drops the indexes and triggers of the old table and creates the ones the app declares. If you added others by hand, create them again at the end of the file. `ApplySchemaDiff` has no file to add them to, so when it rebuilds a table it creates your hand-made indexes again itself, except one on a column the rebuild drops.
- **Identifiers:** Reserved SQL keywords (`order`, `user`, `group`, etc.) are quoted automatically (`core/query`). Index names past Postgres's 63-byte limit are deterministically truncated with an 8-hex hash (`query.FitIdent`); duplicate index names across tables are rejected.

### Changed indexes

An index is found by its name, and the default name comes from the table and the columns, so adding `Unique: true` to an index keeps its name. Each path treats a changed index its own way:

- **Boot:** Leaves the index in the database as it is and starts. When a declared unique index is not unique in the database, covers other columns, or is missing because another table's index has its name, each boot logs one warning with the table and the index, because rows the index should refuse are accepted. A partial or expression index in the database counts as deliberate and is not reported.
- **`DiffSchema`:** Returns a change that drops the index and creates the declared one, for `ApplySchemaDiff` to run. When the new index lets rows repeat that the old one refused, the change is destructive and needs `AllowDestructive`: it is no longer unique, or it is unique on other columns. If rows repeat a value of the new unique index, the whole change set is rolled back. On Postgres, a foreign key that depends on the index is dropped and put back in the same statement. A partial index in the database stays unless the declared index is unique and it is not. A changed `Expression` under the same name is not detected: give the index a new name.
- **`migrate generate`:** Compares with the recorded snapshot and writes the drop and the create.

### Changes you write by hand

`migrate generate` refuses some changes, such as a SQLite rebuild of a table that others reference, and then writes no file for any table. Do these in order:

1. Write the change as the next numbered file in the migrations folder, `0007_views.sql` here, where `views` of `posts` was text and is now an integer:

   ```sql
   -- +migrate Version 7
   -- +migrate Name views
   -- +migrate NoTransaction
   -- +migrate Up
   PRAGMA foreign_keys=OFF;
   PRAGMA legacy_alter_table=ON;
   BEGIN;
   CREATE TABLE posts_new (
   	id TEXT PRIMARY KEY NOT NULL,
   	title TEXT,
   	views INTEGER,
   	created_at DATETIME,
   	updated_at DATETIME
   );
   INSERT INTO posts_new (id, title, views, created_at, updated_at)
   	SELECT id, title, views, created_at, updated_at FROM posts;
   DROP TABLE posts;
   ALTER TABLE posts_new RENAME TO posts;
   COMMIT;
   PRAGMA legacy_alter_table=OFF;
   PRAGMA foreign_keys=ON;
   ```

   Copy the `CREATE TABLE` of the table as it is now, with every column, `created_at` and `updated_at` too, and change what you need. `DROP TABLE` also drops the table's indexes and triggers, so create them again before `COMMIT`. The first line needs `NoTransaction`: in a transaction SQLite ignores it. The second lets the rename pass when a view reads the table. If you change a primary key, rebuild every table that references it in the same file, and name those too in the next step.

2. Generate again, with the flag from the error. Name every table that your file changes, separated by commas:

   ```bash
   gofastr migrate generate next --from=gofastr.yml --by-hand=posts
   ```

The snapshot now has `posts` as the app declares it, and later runs need no flag. What else changed goes into a new file as usual. With nothing else, only the snapshot is written. A table that you drop by hand also needs a file in the folder and its name in the flag. The generator does not read your file, so it does not notice when the table differs from the declaration. `DiffSchema` on a migrated database lists what differs.

### Primary-key changes

Changing an entity's `PrimaryKey` (for example moving a join table from `id` to `(student_id, course_id)`) is flagged as destructive:

- **Postgres:** Drops dependent declared foreign keys, drops the old primary key, clears old implicit `NOT NULL` flags (unless `Required`), adds the new `PRIMARY KEY`, and re-adds declared foreign keys. A foreign key whose relation you remove in the same migration goes too. Any other foreign key that no relation declares blocks the change until you drop it. `DiffSchema`'s changes, run with `AllowDestructive`, drop one that an entity's table holds.
- **SQLite:** Rebuilds the table (forward-only, no `Down`). Refused by boot and `migrate generate` if other tables reference the old key.
- **Boot safety:** Auto-migrate only applies a primary-key change to an empty table; a populated table fails boot and directs you to `gofastr migrate generate`. On SQLite, a boot runs with foreign keys off when it changes the key of a table that references itself, references an `Unmanaged` table or is in a circle of relations. It turns them on again when it ends. If the plan has routines to run, that boot fails and rolls back when a row newly references nothing, and an `ON DELETE` action does not run for a row a routine deletes. Every other boot keeps foreign keys on.

### Tables that reference each other

Two entities can each have a relation to the other, directly or through further entities. Postgres refuses a foreign key onto a table that does not exist yet, so boot, `DiffSchema` and `migrate generate` create all the tables first and then add the foreign keys between these entities:

```sql
CREATE TABLE IF NOT EXISTS teams (
	id TEXT PRIMARY KEY DEFAULT gen_random_uuid(),
	lead_id TEXT
);
CREATE TABLE IF NOT EXISTS people (
	id TEXT PRIMARY KEY DEFAULT gen_random_uuid(),
	team_id TEXT
);
ALTER TABLE teams DROP CONSTRAINT IF EXISTS teams_lead_id_fkey, ADD CONSTRAINT teams_lead_id_fkey FOREIGN KEY (lead_id) REFERENCES people(id);
ALTER TABLE people DROP CONSTRAINT IF EXISTS people_team_id_fkey, ADD CONSTRAINT people_team_id_fkey FOREIGN KEY (team_id) REFERENCES teams(id);
```

The next boot finds the tables and changes nothing. The first migration you generate for a database that boot made runs on it too: `CREATE TABLE IF NOT EXISTS` leaves the tables alone, and each `ALTER TABLE` replaces the foreign key boot added, for which Postgres checks the rows again. A relation from an entity to itself stays inside its `CREATE TABLE`, and so does every foreign key on SQLite, which does not check that the referenced table exists.

- **Leave one of the columns nullable.** The database checks a foreign key on every write. If both are `Required`, the first create has no row to point at and is refused. Create the team without a lead, then the person, then set the lead.
- **Removing them:** when no entity is left that references them, `migrate generate` drops them in one `DROP TABLE teams, people`, because Postgres refuses to drop either one alone.
- **Rolling back on SQLite:** the `Down` of a file that created such tables can fail with `no such table`, or with `FOREIGN KEY constraint failed` once rows reference each other. It then changes nothing.
- **Moving a primary key on SQLite:** a file that makes another existing column the primary key and also creates tables that close a circle can fail with `foreign key mismatch`. It then changes nothing. Generate and apply the key change first, then add the tables.

### Generating programmatically (custom options)

`framework.Main` and `framework.MainFunc` handle `migrate generate <name>` (`--migrations`, `--snapshot`, `--driver`/`--db`, `--group`, `--by-hand`) directly with no extra code in `main.go`, sharing `migrate.GenerateMigrationReport`, `migrate.ParseDialect`, and `migrate.DestructiveDrops` with `gofastr migrate generate` (including destructive `DROP TABLE`/`DROP COLUMN` warnings and no-`Down` irreversibility notices). If you need custom options or a custom subcommand layout, call `migrate.GenerateMigrationFile` (or `migrate.GenerateMigrationReport` for the `MigrationReport` drops/reversibility summary) directly using the same snapshot format and diff engine:

<!-- gofastr:compile
import "fmt"
import "log"
import "os"
import "github.com/DonaldMurillo/gofastr/framework"
import "github.com/DonaldMurillo/gofastr/framework/migrate"
func buildApp() *framework.App { return framework.NewApp() }
-->
```go
func main() {
    app := buildApp()

    if len(os.Args) >= 4 && os.Args[1] == "migrate" && os.Args[2] == "generate" {
        name := os.Args[3]
        plan := app.MigrationPlan() // call app.InitPlugins() first if batteries declare schema
        path, err := migrate.GenerateMigrationFile(plan, name, migrate.MigrationFileOptions{
            MigrationsDir: "migrations",
            SnapshotPath:  "migrations/schema.snapshot.json",
            Dialect:       migrate.DialectPostgres,
        })
        if err != nil { log.Fatal(err) }
        if path == "" { fmt.Println("schema is up to date"); return }
        fmt.Printf("generated %s\n", path)
        return
    }

    framework.Main(app, ":8080") // serves, or applies the schema for `migrate`
}
```

For lower-level control, call `migrate.GeneratePlan`, `migrate.RenderMigrationFileChecked`, and `migrate.SaveSnapshot`.

## Raw tables, routines & views

### Raw tables (`app.Table`)

When you need a SQL table without auto-CRUD, HTTP routes, or injected columns (`id`, timestamps, `tenant_id`), declare a `migrate.Table`—it migrates and diffs alongside entities and participates in foreign keys:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework"
var app = framework.NewApp()
import migrate "github.com/DonaldMurillo/gofastr/framework/migrate"
import "github.com/DonaldMurillo/gofastr/core/schema"
-->
```go
app.Table(migrate.Table{
    Name: "user_roles",
    Columns: []migrate.Column{
        {Name: "user_id", Type: schema.String, NotNull: true},
        {Name: "role",    Type: schema.String, NotNull: true},
        {Name: "amount",  RawType: "NUMERIC(12,2)"},
    },
    Indices:     []migrate.Index{{Name: "ux_user_roles", Columns: []string{"user_id", "role"}, Unique: true}},
    ForeignKeys: []migrate.ForeignKey{{Columns: []string{"user_id"}, RefTable: "users"}},
})
```

### Stored routines (`app.Routine` / `app.RoutinesFS`)

Routines (Postgres functions, procedures, triggers; SQLite triggers) apply idempotently on every boot after tables migrate and are recorded by SHA-256 checksum in `gofastr_routines` (for drift reporting via the `app_routines` MCP tool; orphaned rows log a warning rather than auto-dropping).

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework"
var app = framework.NewApp()
import migrate "github.com/DonaldMurillo/gofastr/framework/migrate"
-->
```go
app.Routine(migrate.Routine{
    Name: "double_it",
    Up:   `CREATE OR REPLACE FUNCTION double_it(x int) RETURNS int
            AS $$ BEGIN RETURN x * 2; END; $$ LANGUAGE plpgsql`,
    Down: "DROP FUNCTION IF EXISTS double_it(int)",
})
```

For multi-line SQL, embed a directory with `app.RoutinesFS(routinesFS, "db/routines")`. Filenames control dialect and direction (sorted alphabetically, so name functions before triggers that call them):
- `<name>.sql` / `<name>.down.sql` — all dialects
- `<name>.pg.sql` / `<name>.pg.down.sql` — Postgres only (`DialectPostgres`)
- `<name>.sqlite.sql` / `<name>.sqlite.down.sql` — SQLite only (`DialectSQLite`)

When one generated migration changes a routine and also drops, renames or retypes a table or column that its old body names, the file drops the routine's triggers before it changes the tables, and its `Down` restores the old body after the tables have changed back. The generator takes those triggers from the `DROP TRIGGER` statements in the routine's `Down`, so give every routine that creates a trigger one.

`migrate.DialectLabel(d)` renders a routine's dialect the way the `app_routines` tool and the migrate logs show it: the dialect name, or `all` for a routine with no dialect.

### Views (`app.View`)

Declare SQL views with `DependsOn` ordering and optional `Materialized: true` (Postgres). Adding `Columns` automatically registers an `Unmanaged` read-only entity (`GET /<view>`, `GET /<view>/{id}`, `GET /<view>/_events`—no write routes, no table DDL):

```go
app.View(migrate.View{
    Name:      "active_users",
    Select:    "SELECT id, name FROM users WHERE active",
    DependsOn: []string{"users"},
    Columns: []migrate.Column{
        {Name: "id", Type: schema.String, PrimaryKey: true},
        {Name: "name", Type: schema.String},
    },
})
```

Two views with the same name, in any letter case, and different definitions stop the boot and `migrate generate` with an error that names them. The same view declared twice is created once.

## Auto-migrate, programmatic runner & placeholders

### Turning off boot DDL

For deployments that forbid schema changes on startup, disable boot auto-migrate and run versioned migrations in your deploy pipeline:

<!-- gofastr:compile
stmt: _ = app
import "github.com/DonaldMurillo/gofastr/framework"
import "database/sql"
var db *sql.DB
-->
```go
app := framework.NewApp(
    framework.WithDB(db),
    framework.WithoutAutoMigrate(), // Start performs no entity DDL
)
```

Note: entity seeds still run once globally via `_gofastr_seeded` (plus `_gofastr_seed_lock` on SQLite and a Postgres advisory lock). `WithOutbox` ensures `event_outbox` at boot unless you pass `outbox.WithoutEnsureTable()`.

### Creating the DB & running migrations in Go

<!-- gofastr:compile
import migrate "github.com/DonaldMurillo/gofastr/core/migrate"
var dsn string
stmt: _ = created
stmt: _ = err
-->
```go
created, err := migrate.EnsureDatabase("postgres", dsn)
```

```go
m := migrate.New(db,
    migrate.WithDialect(migrate.DialectPostgres), // or DialectSQLite
    migrate.WithTableName("_migrations"),
)
m.Register(migrate.Migration{Version: 1, Name: "create_posts", Up: "...", Down: "..."})
if err := m.Up(ctx); err != nil { ... }
st, _ := m.Status(ctx)
```

Use `RegisterFromReader` to load directive `.sql` files from an `embed.FS`.

### Portable SQL placeholders & types

- Always use `$1`, `$2`, … in hand-written SQL—both SQLite and Postgres drivers accept `$N` (`?` breaks on Postgres).
- `schema.Bool` maps to `BOOLEAN` on Postgres; `schema.Int` maps to `BIGINT` (`BIGSERIAL` for auto-increment); `AutoUUID` emits `DEFAULT gen_random_uuid()` on Postgres (app-managed on SQLite).
- Tables may be schema-qualified (`Table: "archive.widgets"`). Multi-version entities merge the union of all versions' columns at auto-migrate time.

## Production safety & database concurrency

- **Cross-replica locking:** Postgres uses `pg_advisory_lock`; SQLite uses a leased lock row in `_gofastr_migrate_lock` (60s lease renewed per migration). Dialect detection fails closed if the DB is unreachable rather than silently guessing SQLite.
- **SQLite lock waits:** SQLite migrations in the same process are serialized through `core/migrate.AcquireGate`, even across different databases. Waiting for that lock returns the caller's context error (wrapped) if the context is canceled or reaches its deadline. SQLite `RunSeeds` uses `AcquireGate` on a separate process lock, so seeds do not contend for the migration process lock. SQLite still allows only one writer at a time.
- **Atomicity & immutability:** Auto-migrate runs in one transaction; each versioned migration runs in its own transaction (unless `NoTransaction`). The `Up` SQL of an applied migration is SHA-256 checksummed in `_migrations`: editing it fails with `ChecksumMismatchError`. An edit to `Down` is not detected.
- **SQLite vs. Postgres:** SQLite serializes writes—set `MaxOpenConns(1)` for SQLite and switch to Postgres for concurrent write workloads. For pure-Go builds without CGO (smaller binaries, scratch containers), import `_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"` ([The SQLite driver](sqlite-driver.md)).

## Common mistakes

- **Editing an already-applied migration.** The runner verifies the SHA-256 checksum of its `Up` SQL and aborts with `ChecksumMismatchError`. Write a new migration instead.
- **Omitting `-- +migrate Down`.** `migrate down` refuses with `ErrNoDown` before rolling anything back.
- **Mixing auto-migrate and hand-written SQL on the same table.** Pick one strategy per table (or disable boot DDL with `WithoutAutoMigrate()` and use `migrate generate` + `migrate up`).
- **Using `?` placeholders in raw SQL.** Works in SQLite tests, fails in Postgres production—use `$1`, `$2`, … everywhere.
- **Renaming a column without declaring `Renames`.** Without `EntityConfig.Renames` (or `renames:` in YAML), the diff sees a drop + add and destroys row data.
