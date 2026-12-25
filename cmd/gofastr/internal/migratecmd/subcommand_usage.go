package migratecmd

import (
	"fmt"
)

func printMigrateUsage() {
	fmt.Println(`Usage: gofastr migrate [up|down|status|generate|force|repair] [flags]

Run database migrations. The subcommand defaults to 'up'.

  up       apply pending migrations (default)
  down N   roll back the last N migrations (default 1)
  status   show applied/pending migrations
  generate <name>  emit a reviewable migration from an app spec (--from=<yml>)
                   --migrations=<dir> where migration files live (default migrations)
                   --snapshot=<path> the committed schema snapshot (default
                   <migrations>/schema.snapshot.json)
                   --by-hand=<table>[,<table>] tables that a migration you wrote
                   makes what the app spec declares: the snapshot records
                   them, the new file leaves them out
  force <V>        mark version V applied without running its SQL (--not-applied removes it)
  repair           report stale owner-column foreign keys on SQLite (--from=<yml>, --apply rebuilds)

Common flags:
  --db-url=<url>   database URL (default: DATABASE_URL, then .env)
  --db=<driver>    sqlite or postgres (aliases: sqlite3, postgresql;
                   --driver=<driver> is the same flag). Without it, a URL that
                   starts with postgres:// or postgresql:// uses postgres and
                   anything else sqlite, except that a host=... dbname=...
                   string is refused; generate takes the app spec's
                   app.db instead. Any other driver is refused: the
                   runner and generate speak SQLite and Postgres only.
  --group=<name>   scope to a migration group (repeatable)
  --create-db      (up) create the database first if it does not exist`)
}
