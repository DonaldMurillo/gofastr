package framework

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
	"github.com/DonaldMurillo/gofastr/internal/sqllex"
)

const (
	devRowsDefault = 50
	devRowsMax     = 500
	devCellText    = 2 << 10
	devTablesMax   = 500
)

// devQueryBudget is a var so that a test need not wait it out.
var devQueryBudget = 15 * time.Second

func (a *App) devDBTools() []mcpToolSpec {
	return []mcpToolSpec{
		{
			name:        "dev_db_schema",
			description: "Return the app database as it is now, not as the code declares it: its dialect, tables, views, columns and indexes. Pass `table` for one table.",
			schema:      toolSchema(nil, map[string]any{"table": prop("string", "Return only this table or view.")}),
			handler:     a.toolDevDBSchema,
			hints:       readOnlyToolHints(),
		},
		{
			name: "dev_db_query",
			description: "Run one read-only SQL statement (SELECT, WITH, VALUES or EXPLAIN) on the app's database, in a read-only transaction, and return its rows. " +
				"A column named like a password, token or secret comes back as \"hidden\"; do not rename one to read it. To change data, use dev_request or the entity tools, so the app's own rules run.",
			schema: toolSchema([]string{"sql"}, map[string]any{
				"sql":   prop("string", "One statement, in the database's own dialect (see dev_db_schema)."),
				"args":  map[string]any{"type": "array", "description": "Values for its placeholders."},
				"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": devRowsMax, "description": "Rows to return. Default 50."},
			}),
			handler: a.toolDevDBQuery,
			hints:   readOnlyToolHints(),
		},
	}
}

func (a *App) toolDevDBQuery(ctx context.Context, params map[string]any) (any, error) {
	var text string
	var args []any
	limit := float64(devRowsDefault)
	if err := errors.Join(devstate.Arg(params, "sql", &text), devstate.Arg(params, "args", &args), devstate.Arg(params, "limit", &limit)); err != nil {
		return nil, err
	}
	dialect, err := a.txDialect()
	if err != nil {
		return nil, err
	}
	if err := oneReadStatement(text, dialect == migrate.DialectPostgres); err != nil {
		return nil, err
	}
	return a.devQuery(ctx, text, args, within(limit, 1, devRowsMax))
}

func (a *App) devQuery(ctx context.Context, text string, args []any, limit int) (out map[string]any, err error) {
	ctx, cancel := context.WithTimeout(ctx, devQueryBudget)
	defer cancel()
	err = a.inDevReadTx(ctx, func(ctx context.Context, tx devReadTx) error {
		// Postgres prepares one statement and refuses a second. SQLite's driver runs them all, and one can end the
		// read-only mode, so there oneReadStatement alone stands in the way.
		stmt, err := tx.PrepareContext(ctx, text)
		if err != nil {
			return err
		}
		defer stmt.Close()
		ctx, stop := context.WithCancel(ctx)
		defer stop()
		rows, err := stmt.QueryContext(ctx, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		out, err = readDevRows(rows, limit)
		stop()
		return err
	})
	if end := ctx.Err(); err != nil && end != nil && !errors.Is(err, end) {
		err = fmt.Errorf("%w: %w", end, err)
	}
	return out, err
}

type devReadTx interface {
	PrepareContext(ctx context.Context, query string) (*sql.Stmt, error)
}

// inDevReadTx runs fn in a read-only transaction. On Postgres a read can still change its session, with set_config or
// an advisory lock, so there the connection is closed, which rolls the transaction back, and never serves the app again.
func (a *App) inDevReadTx(ctx context.Context, fn func(context.Context, devReadTx) error) error {
	dialect, err := a.txDialect()
	if err != nil {
		return err
	}
	if dialect != migrate.DialectPostgres {
		return a.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error { return fn(ctx, tx) }, TxReadOnly())
	}
	conn, err := a.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	defer func() { _ = conn.Raw(func(any) error { return driver.ErrBadConn }) }()
	end, _ := ctx.Deadline()
	limit := max(time.Until(end), 0) + time.Second
	if _, err := conn.ExecContext(ctx, fmt.Sprintf(devPostgresBegin, limit.Milliseconds())); err != nil {
		return err
	}
	return fn(ctx, conn)
}

func readDevRows(rows *sql.Rows, limit int) (map[string]any, error) {
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	cells, into := make([]any, len(columns)), make([]any, len(columns))
	for i := range cells {
		into[i] = &cells[i]
	}
	out, more := [][]any{}, false
	for rows.Next() {
		if len(out) == limit {
			more = true
			break
		}
		if err := rows.Scan(into...); err != nil {
			return nil, err
		}
		row := make([]any, len(cells))
		for i, v := range cells {
			row[i] = shownCell(columns[i], v)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return map[string]any{"columns": columns, "rows": out, "more": more}, nil
}

func shownCell(column string, v any) any {
	if v == nil {
		return nil
	}
	if isDefaultSensitiveField(column) {
		return "hidden"
	}
	switch v := v.(type) {
	case []byte:
		if !utf8.Valid(v) {
			return fmt.Sprintf("(%d bytes)", len(v))
		}
		return textsafe.Truncate(string(v), devCellText)
	case string:
		return textsafe.Truncate(v, devCellText)
	}
	return v
}

var errNotOneRead = errors.New("only one SELECT, WITH, VALUES or EXPLAIN statement is run")

// oneReadStatement refuses a text that holds a second statement, or opens with a keyword that does not read. The
// read-only transaction is what stops a write; this stops a text that would end that transaction first.
func oneReadStatement(text string, postgres bool) error {
	first := ""
	for i := 0; i < len(text); {
		if next := skipSQLRun(text, i, postgres); next > i {
			i = next
			continue
		}
		switch c := text[i]; {
		case c == ';':
			if !blankSQL(text[i+1:], postgres) {
				return errNotOneRead
			}
			i = len(text)
			continue
		case opensSQLWord(c):
			word := sqlWord(text[i:])
			first = cmp.Or(first, strings.ToUpper(word))
			i += len(word)
			if postgres && strings.EqualFold(word, "E") && strings.HasPrefix(text[i:], "'") {
				i = sqllex.SkipQuoted(text, i, true)
			}
			continue
		case first == "" && !strings.ContainsRune(" \t\r\n(", rune(c)):
			return errNotOneRead
		}
		i++
	}
	switch first {
	case "SELECT", "WITH", "VALUES", "EXPLAIN":
		return nil
	}
	return errNotOneRead
}

// skipSQLRun returns the index after the comment or quoted run that opens at i, or i when none does.
func skipSQLRun(text string, i int, postgres bool) int {
	rest := text[i:]
	switch {
	case strings.HasPrefix(rest, "--"):
		if n := strings.IndexByte(rest, '\n'); n >= 0 {
			return i + n + 1
		}
		return len(text)
	case strings.HasPrefix(rest, "/*"):
		return sqllex.SkipBlockComment(text, i, postgres)
	case rest[0] == '\'' || rest[0] == '"' || (!postgres && rest[0] == '`'):
		return sqllex.SkipQuoted(text, i, false)
	case !postgres && rest[0] == '[':
		if n := strings.IndexByte(rest, ']'); n >= 0 {
			return i + n + 1
		}
		return len(text)
	case postgres && rest[0] == '$':
		if tag := sqllex.DollarTag(rest); tag != "" {
			if n := strings.Index(rest[len(tag):], tag); n >= 0 {
				return i + len(tag) + n + len(tag)
			}
			return len(text)
		}
	}
	return i
}

func opensSQLWord(c byte) bool {
	return c|0x20 >= 'a' && c|0x20 <= 'z' || c == '_' || c >= utf8.RuneSelf
}

// sqlWord is the keyword or name that opens text. A $ within a name opens no quoted run.
func sqlWord(text string) string {
	end := 1
	for end < len(text) && (opensSQLWord(text[end]) || text[end] >= '0' && text[end] <= '9' || text[end] == '$') {
		end++
	}
	return text[:end]
}

func blankSQL(text string, postgres bool) bool {
	for i := 0; i < len(text); {
		if strings.IndexByte(" \t\r\n;", text[i]) >= 0 {
			i++
			continue
		}
		next := skipSQLRun(text, i, postgres)
		if next == i || text[i] == '\'' || text[i] == '"' {
			return false
		}
		i = next
	}
	return true
}

const devSQLiteObjects = `SELECT name, type, tbl_name, COALESCE(sql, '') FROM sqlite_master WHERE name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY type DESC, name`

const devPostgresBegin = `BEGIN READ ONLY; SELECT set_config(name, LEAST(NULLIF(setting::bigint, 0), %d)::text, true)
	FROM pg_settings WHERE name = 'statement_timeout'`

const devPostgresObjects = `SELECT c.table_name, t.table_type, string_agg(c.column_name || ' ' || c.data_type ||
	CASE WHEN c.is_nullable = 'NO' THEN ' NOT NULL' ELSE '' END, ', ' ORDER BY c.ordinal_position)
	FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
	WHERE table_schema = current_schema() GROUP BY c.table_name, t.table_type ORDER BY c.table_name`

const devPostgresIndexes = `SELECT tablename, indexdef FROM pg_indexes WHERE schemaname = current_schema() ORDER BY tablename, indexname`

type devTable struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Definition is the CREATE statement on SQLite and the column list on Postgres.
	Definition string   `json:"definition"`
	Indexes    []string `json:"indexes,omitempty"`
}

func (a *App) toolDevDBSchema(ctx context.Context, params map[string]any) (any, error) {
	var only string
	if err := devstate.Arg(params, "table", &only); err != nil {
		return nil, err
	}
	dialect, err := a.txDialect()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, devQueryBudget)
	defer cancel()
	read := a.sqliteTables
	if dialect == migrate.DialectPostgres {
		read = a.postgresTables
	}
	all, err := read(ctx)
	if err != nil {
		return nil, err
	}
	out := []devTable{}
	for _, t := range all {
		if only == "" || strings.EqualFold(t.Name, only) {
			out = append(out, t)
		}
	}
	if only != "" && len(out) == 0 {
		return nil, fmt.Errorf("no table or view named %q", only)
	}
	return map[string]any{"dialect": migrate.DialectLabel(dialect), "tables": out[:min(len(out), devTablesMax)], "count": len(out)}, nil
}

func (a *App) sqliteTables(ctx context.Context) ([]devTable, error) {
	var out []devTable
	indexes := map[string][]string{}
	err := a.eachDevRow(ctx, devSQLiteObjects, 4, func(v []string) {
		switch name, kind, table, def := v[0], v[1], v[2], v[3]; kind {
		case "table", "view":
			out = append(out, devTable{Name: name, Kind: kind, Definition: def})
		case "index":
			indexes[table] = append(indexes[table], def)
		}
	})
	return withIndexes(out, indexes), err
}

func (a *App) postgresTables(ctx context.Context) ([]devTable, error) {
	var out []devTable
	indexes := map[string][]string{}
	err := a.eachDevRow(ctx, devPostgresObjects, 3, func(v []string) {
		kind := "table"
		if v[1] == "VIEW" {
			kind = "view"
		}
		out = append(out, devTable{Name: v[0], Kind: kind, Definition: v[2]})
	})
	if err != nil {
		return nil, err
	}
	err = a.eachDevRow(ctx, devPostgresIndexes, 2, func(v []string) { indexes[v[0]] = append(indexes[v[0]], v[1]) })
	return withIndexes(out, indexes), err
}

func withIndexes(tables []devTable, indexes map[string][]string) []devTable {
	for i := range tables {
		tables[i].Indexes = indexes[tables[i].Name]
	}
	return tables
}

func (a *App) eachDevRow(ctx context.Context, query string, columns int, row func([]string)) error {
	rows, err := a.DB.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	values, into := make([]string, columns), make([]any, columns)
	for i := range values {
		into[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(into...); err != nil {
			return err
		}
		row(values)
	}
	return rows.Err()
}
