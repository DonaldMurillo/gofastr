package framework

import (
	"database/sql"
	"fmt"
	"io"
	"reflect"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/internal/stmtcache"
)

// defaultSQLiteStmtCache is the statement cache size a SQLite DB gets when
// the App sets none.
const defaultSQLiteStmtCache = 128

type stmtCacheSetting struct {
	size  int
	set   bool
	cache *stmtcache.Cache
}

// WithStatementCache keeps up to n prepared statements for the App's DB,
// reused by CRUD reads and writes, typed queries and relation loads. Zero
// turns the cache off. Without this option a SQLite DB caches 128 and any
// other DB caches none. App.StatementCache reads its counters.
func WithStatementCache(n int) AppOption {
	return func(a *App) {
		a.stmtCache.size = max(n, 0)
		a.stmtCache.set = true
	}
}

// StatementCache is a handle on an App's prepared statement cache. The
// zero value is a cache that is off: Stats reports zeros and Reset does
// nothing.
type StatementCache struct{ c *stmtcache.Cache }

// StatementCacheStats is a snapshot of the cache's counters. Prepares
// counts the prepares the cache asked for; database/sql also prepares a
// cached statement once on each pool connection that first runs it.
type StatementCacheStats struct {
	Hits, Misses, Prepares, Evictions uint64
	Len                               int
}

// StatementCache returns a handle on the App's prepared statement cache.
func (a *App) StatementCache() StatementCache { return StatementCache{a.stmtCache.cache} }

// Stats returns the cache's counters.
func (s StatementCache) Stats() StatementCacheStats {
	st := s.c.Stats()
	return StatementCacheStats{Hits: st.Hits, Misses: st.Misses, Prepares: st.Prepares, Evictions: st.Evictions, Len: st.Len}
}

// Reset drops every cached statement. Call it after DDL the App did not
// run itself, such as a direct migrate call.
func (s StatementCache) Reset() { s.c.Reset() }

// attachStmtCache builds the configured cache for a.DB and closes it on
// Shutdown.
func (a *App) attachStmtCache() {
	if a.DB == nil {
		return
	}
	if !a.stmtCache.set && isSQLiteDriver(a.DB) {
		a.stmtCache.size = defaultSQLiteStmtCache
	}
	c := stmtcache.New(a.DB, a.stmtCache.size)
	if c == nil {
		return
	}
	a.stmtCache.cache = c
	a.OnStop(c.Close)
}

// isSQLiteDriver reports a SQLite driver by its Go package, so NewApp
// decides without a query.
func isSQLiteDriver(pool *sql.DB) bool {
	t := reflect.TypeOf(pool.Driver())
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t != nil && strings.Contains(t.PkgPath(), "sqlite")
}

func writeStmtCacheMetrics(w io.Writer, s StatementCacheStats) {
	for _, m := range []struct {
		name, help, kind string
		v                uint64
	}{
		{"db_stmt_cache_hits_total", "Statements served from the prepared statement cache.", "counter", s.Hits},
		{"db_stmt_cache_misses_total", "Statements not found in the prepared statement cache.", "counter", s.Misses},
		{"db_stmt_cache_prepares_total", "Prepares the statement cache asked for.", "counter", s.Prepares},
		{"db_stmt_cache_evictions_total", "Statements dropped from the cache by its bound, a reset or a stale plan.", "counter", s.Evictions},
		{"db_stmt_cache_entries", "Statements the cache holds now.", "gauge", uint64(s.Len)},
	} {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n%s %d\n", m.name, m.help, m.name, m.kind, m.name, m.v)
	}
}
