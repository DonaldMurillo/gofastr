package migrate

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// StaleOwnerFK is one SQLite table carrying a foreign key on the column its
// entity declares as Scope.OwnerField. The column holds the session identity
// (auth_users), so the key fails every create; SQLite has no DROP CONSTRAINT.
type StaleOwnerFK struct {
	Entity     string // the declaring entity's name
	Table      string // the SQLite table holding the constraint
	Column     string // the owner column the key is on
	References string // the table the stale key points at
}

// String renders one finding for a CLI report.
func (s StaleOwnerFK) String() string {
	return fmt.Sprintf("%s.%s → %s (entity %q, owner column)", s.Table, s.Column, s.References, s.Entity)
}

// FindStaleOwnerForeignKeys reports every table in the registry whose live
// SQLite schema carries a single-column foreign key on the entity's owner
// column, inline or table-level. Non-SQLite databases return no findings.
func FindStaleOwnerForeignKeys(ctx context.Context, db *sql.DB, registry entity.Registry) ([]StaleOwnerFK, error) {
	if db == nil || registry == nil {
		return nil, nil
	}
	dialect, err := DetectDialectStrictContext(ctx, db)
	if err != nil || dialect != DialectSQLite {
		return nil, err
	}
	var out []StaleOwnerFK
	for _, ent := range UnionEntities(registry) {
		owner := ent.Config.Scope.OwnerField
		if owner == "" || ent.Config.Unmanaged {
			continue
		}
		found, err := staleOwnerKeysForTable(ctx, db, ent.GetTable(), owner)
		if err != nil {
			return nil, err
		}
		for _, ref := range found {
			out = append(out, StaleOwnerFK{Entity: ent.GetName(), Table: ent.GetTable(), Column: owner, References: ref})
		}
	}
	return out, nil
}

func scanPragmaMaps(ctx context.Context, q queryer, pragma string) ([]map[string]string, error) {
	rows, err := q.QueryContext(ctx, pragma)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []map[string]string
	for rows.Next() {
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := make(map[string]string, len(cols))
		for i, c := range cols {
			m[strings.ToLower(c)] = fmt.Sprintf("%v", vals[i])
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func staleOwnerKeysForTable(ctx context.Context, db *sql.DB, table, ownerCol string) ([]string, error) {
	pragma, err := sqlitePragma("foreign_key_list", table)
	if err != nil {
		return nil, fmt.Errorf("repair scan: invalid table name %q: %w", table, err)
	}
	records, err := scanPragmaMaps(ctx, db, pragma)
	if err != nil {
		return nil, fmt.Errorf("read foreign keys of %s: %w", table, err)
	}
	byKey, refOf := map[string][]string{}, map[string]string{}
	var order []string
	for _, rec := range records {
		id := rec["id"]
		if _, seen := refOf[id]; !seen {
			order = append(order, id)
		}
		byKey[id], refOf[id] = append(byKey[id], rec["from"]), rec["table"]
	}
	var out []string
	for _, id := range order {
		if len(byKey[id]) == 1 && strings.EqualFold(byKey[id][0], ownerCol) {
			out = append(out, refOf[id])
		}
	}
	return out, nil
}

// RepairStaleOwnerForeignKeys rebuilds each affected table without the stale
// key from its stored DDL, keeping its rows, indexes and triggers, and returns
// an error when a foreign key violation remains afterwards.
func RepairStaleOwnerForeignKeys(ctx context.Context, db *sql.DB, stale []StaleOwnerFK) error {
	if len(stale) == 0 {
		return nil
	}
	tables := make([]StaleOwnerFK, 0, len(stale))
	seen := map[string]bool{}
	for _, s := range stale {
		if !seen[s.Table] {
			seen[s.Table] = true
			tables = append(tables, s)
		}
	}
	return withSQLiteRebuildConn(ctx, db, func(conn *sql.Conn) error {
		for _, s := range tables {
			if err := rebuildWithoutOwnerFK(ctx, conn, s); err != nil {
				return fmt.Errorf("repair %s: %w", s.Table, err)
			}
		}
		violations, err := foreignKeyViolations(ctx, conn, false)
		if err != nil {
			return fmt.Errorf("verify foreign keys after the rebuild: %w", err)
		}
		if len(violations) > 0 {
			return fmt.Errorf("the rebuilt schema still has %d foreign key violation(s): %s — these are dangling rows, not stale constraints; fix or delete them",
				len(violations), strings.Join(violations, ", "))
		}
		return nil
	})
}

// withSQLiteRebuildConn runs fn on one dedicated connection with
// foreign_keys OFF and legacy_alter_table ON, then restores both.
func withSQLiteRebuildConn(ctx context.Context, db *sql.DB, fn func(conn *sql.Conn) error) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	return withoutForeignKeys(ctx, conn, func() error {
		if _, err := conn.ExecContext(ctx, "PRAGMA legacy_alter_table=ON"); err != nil {
			return fmt.Errorf("enable legacy_alter_table for the rebuild: %w", err)
		}
		return fn(conn)
	})
}

func withoutForeignKeys(ctx context.Context, conn *sql.Conn, fn func() error) (err error) {
	defer func() {
		if rerr := enforceForeignKeys(context.WithoutCancel(ctx), conn); rerr != nil {
			if err == nil {
				err = rerr
			} else {
				err = fmt.Errorf("%w; additionally: %v", err, rerr)
			}
		}
	}()
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=off"); err != nil {
		return fmt.Errorf("disable foreign keys for the rebuild: %w", err)
	}
	return fn()
}

func enforceForeignKeys(ctx context.Context, conn *sql.Conn) error {
	_, legacyErr := conn.ExecContext(ctx, "PRAGMA legacy_alter_table=OFF")
	_, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=on")
	if err = cmp.Or(err, legacyErr); err == nil {
		// Inside a transaction the PRAGMA does nothing and says nothing.
		var on bool
		if on, err = enforcesForeignKeys(ctx, conn); err == nil && !on {
			err = errors.New("foreign_keys stayed off")
		}
	}
	if err == nil {
		return nil
	}
	bad := conn.Raw(func(any) error { return driver.ErrBadConn })
	cerr := conn.Close()
	return fmt.Errorf("could not re-enable foreign keys after the rebuild (%w); "+
		"the connection was retired so it cannot serve unenforced writes (retire: %v, close: %v)", err, bad, cerr)
}

func enforcesForeignKeys(ctx context.Context, conn *sql.Conn) (on bool, err error) {
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&on); err != nil {
		return false, fmt.Errorf("read foreign_keys: %w", err)
	}
	return on, nil
}

// refusingOrphans fails when fn has a row reference nothing. byRow tells rows
// apart, which a rebuild of a table with rows can number anew.
func refusingOrphans(ctx context.Context, tx *sql.Tx, byRow bool, fn func() error) error {
	before, err := foreignKeyViolations(ctx, tx, byRow)
	if err != nil {
		return fmt.Errorf("verify foreign keys before the rebuild: %w", err)
	}
	if err := fn(); err != nil {
		return err
	}
	after, err := foreignKeyViolations(ctx, tx, byRow)
	if err != nil {
		return fmt.Errorf("verify foreign keys after the rebuild: %w", err)
	}
	if violations := newViolations(before, after); len(violations) > 0 {
		return fmt.Errorf("the rebuild would leave %d foreign key violation(s): %s; rolled back",
			len(violations), strings.Join(violations, ", "))
	}
	return nil
}

// foreignKeyViolations runs PRAGMA foreign_key_check in every schema and
// names each violation as "child → parent", the child qualified outside main,
// and byRow its row where the table numbers them.
func foreignKeyViolations(ctx context.Context, q queryer, byRow bool) ([]string, error) {
	schemas, err := sqliteSchemas(ctx, q)
	if err != nil {
		return nil, err
	}
	var violations []string
	for _, schema := range schemas {
		if violations, err = appendViolations(ctx, q, violations, schema, byRow); err != nil {
			return nil, err
		}
	}
	return violations, nil
}

func appendViolations(ctx context.Context, q queryer, violations []string, schema string, byRow bool) ([]string, error) {
	prefix := ""
	if schema != "main" {
		prefix = schema + "."
	}
	//gofastr:allow(quoteident) schema was read from PRAGMA database_list with its case kept
	err := forEachRow(ctx, q, "PRAGMA "+query.QuoteIdent(schema)+".foreign_key_check", nil, func(rows *sql.Rows) error {
		var table, rowid, parent, fkid any
		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			return err
		}
		violation := fmt.Sprintf("%s%v → %v", prefix, table, parent)
		if byRow && rowid != nil {
			violation += fmt.Sprintf(" (row %v)", rowid)
		}
		violations = append(violations, violation)
		return nil
	})
	return violations, err
}

func sqliteSchemas(ctx context.Context, q queryer) ([]string, error) {
	var out []string
	err := forEachRow(ctx, q, "PRAGMA database_list", nil, func(rows *sql.Rows) error {
		var seq int
		var name string
		var file sql.NullString
		if err := rows.Scan(&seq, &name, &file); err != nil {
			return err
		}
		out = append(out, name)
		return nil
	})
	return out, err
}

func sqliteTableObjects(ctx context.Context, conn *sql.Conn, master, schema, stored string) ([]string, error) {
	var replays []string
	stmt := "SELECT sql FROM " + master + " WHERE tbl_name = ? COLLATE NOCASE AND type IN ('index','trigger') AND sql IS NOT NULL"
	err := forEachRow(ctx, conn, stmt, []any{stored}, func(rows *sql.Rows) error {
		var ddl string
		if err := rows.Scan(&ddl); err != nil {
			return err
		}
		replays = append(replays, inSchema(ddl, schema))
		return nil
	})
	return replays, err
}

func sqliteRebuildPlan(ctx context.Context, conn *sql.Conn, s StaleOwnerFK, schema, master string) (stored string, stmts []string, err error) {
	var createSQL string
	err = conn.QueryRowContext(ctx, "SELECT name, sql FROM "+master+" WHERE type='table' AND name = ? COLLATE NOCASE", tableBase(s.Table)).Scan(&stored, &createSQL)
	if err == sql.ErrNoRows {
		return "", nil, fmt.Errorf("table not found")
	}
	if err != nil {
		return "", nil, err
	}
	replays, err := sqliteTableObjects(ctx, conn, master, schema, stored)
	if err != nil {
		return "", nil, err
	}
	newTable := stored + "__gofastr_repair"
	newDDL, removed, err := ddlWithoutForeignKeyOn(createSQL, s.Column, newTable)
	if err != nil {
		return "", nil, err
	}
	if !removed {
		return "", nil, fmt.Errorf("found a foreign key on %q via PRAGMA foreign_key_list but could not locate it in the stored DDL; rebuild this table by hand:\n%s", s.Column, createSQL)
	}
	cols, err := tableColumnNames(ctx, conn, s.Table)
	if err != nil {
		return "", nil, err
	}
	if len(cols) == 0 {
		return "", nil, fmt.Errorf("no columns found")
	}
	quoted := make([]string, len(cols))
	for i, c := range cols {
		//gofastr:allow(quoteident) c was read from PRAGMA table_info with its case kept
		quoted[i] = query.QuoteIdent(c)
	}
	prefix := ""
	if schema != "" {
		//gofastr:allow(quoteident) schema is split from the SafeIdent-checked SQLite table name being rebuilt and keeps its supplied spelling for the attached schema
		prefix = query.QuoteIdent(schema) + "."
	}
	//gofastr:allow(quoteident) stored was read from sqlite_master with its case kept
	qualified, colList := prefix+query.QuoteIdent(stored), strings.Join(quoted, ", ")
	stmts = append([]string{
		inSchema(newDDL, schema),
		//gofastr:allow(quoteident) newTable is the sqlite_master name plus a literal repair suffix
		fmt.Sprintf("INSERT INTO %s (%s) SELECT %s FROM %s", prefix+query.QuoteIdent(newTable), colList, colList, qualified),
		fmt.Sprintf("DROP TABLE %s", qualified),
		//gofastr:allow(quoteident) newTable is the sqlite_master name plus a literal repair suffix, stored came from sqlite_master
		fmt.Sprintf("ALTER TABLE %s RENAME TO %s", prefix+query.QuoteIdent(newTable), query.QuoteIdent(stored)),
	}, replays...)
	return stored, stmts, nil
}

func rebuildWithoutOwnerFK(ctx context.Context, conn *sql.Conn, s StaleOwnerFK) error {
	if _, err := query.SafeIdent(s.Table); err != nil {
		return fmt.Errorf("invalid table name %q: %w", s.Table, err)
	}
	schema, _ := splitTable(s.Table)
	master, seqTable := "sqlite_master", "sqlite_sequence"
	if schema != "" {
		//gofastr:allow(quoteident) schema is split from the SafeIdent-checked SQLite table name being rebuilt and keeps its supplied spelling for the attached schema
		master, seqTable = query.QuoteIdent(schema)+".sqlite_master", query.QuoteIdent(schema)+".sqlite_sequence"
	}
	stored, stmts, err := sqliteRebuildPlan(ctx, conn, s, schema, master)
	if err != nil {
		return err
	}
	seq, hasSeq, err := autoincrementSeq(ctx, conn, seqTable, stored)
	if err != nil {
		return err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("%w\nwhile running: %s", err, stmt)
		}
	}
	if hasSeq {
		if err := restoreAutoincrementSeq(ctx, tx, seqTable, stored, seq); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func autoincrementSeq(ctx context.Context, conn *sql.Conn, seqTable, table string) (int64, bool, error) {
	var seq int64
	err := conn.QueryRowContext(ctx, `SELECT seq FROM `+seqTable+` WHERE name = ?`, table).Scan(&seq)
	switch {
	case err == nil:
		return seq, true, nil
	case errors.Is(err, sql.ErrNoRows), strings.Contains(strings.ToLower(err.Error()), "no such table"):
		return 0, false, nil
	default:
		return 0, false, err
	}
}

func restoreAutoincrementSeq(ctx context.Context, tx *sql.Tx, seqTable, table string, seq int64) error {
	res, err := tx.ExecContext(ctx, `UPDATE `+seqTable+` SET seq = ? WHERE name = ?`, seq, table)
	if err != nil {
		return err
	}
	if n, aerr := res.RowsAffected(); aerr == nil && n > 0 {
		return nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO `+seqTable+` (name, seq) VALUES (?, ?)`, table, seq)
	return err
}

func tableColumnNames(ctx context.Context, conn *sql.Conn, table string) ([]string, error) {
	pragma, err := sqlitePragma("table_info", table)
	if err != nil {
		return nil, err
	}
	records, err := scanPragmaMaps(ctx, conn, pragma)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(records))
	for _, rec := range records {
		if name, ok := rec["name"]; ok {
			out = append(out, name)
		}
	}
	return out, nil
}

// ddlWithoutForeignKeyOn rewrites a stored CREATE TABLE, removing the foreign
// key on ownerCol and renaming the table to newName; it reports whether a key
// was removed.
func ddlWithoutForeignKeyOn(createSQL, ownerCol, newName string) (string, bool, error) {
	open := indexAtDepthZero(createSQL, '(')
	if open < 0 {
		return "", false, fmt.Errorf("stored DDL has no column list:\n%s", createSQL)
	}
	closeIdx := matchingParen(createSQL, open)
	if closeIdx < 0 {
		return "", false, fmt.Errorf("stored DDL has an unbalanced column list:\n%s", createSQL)
	}
	items := splitTopLevel(createSQL[open+1 : closeIdx])
	kept, removed := make([]string, 0, len(items)), false
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		if isTableLevelFKOn(trimmed, ownerCol) {
			removed = true
			continue
		}
		if rewritten, dropped := columnDefWithoutReferences(trimmed, ownerCol); dropped {
			removed, kept = true, append(kept, rewritten)
		} else {
			kept = append(kept, trimmed)
		}
	}
	if !removed {
		return "", false, nil
	}
	return fmt.Sprintf("CREATE TABLE %q (\n  %s\n)%s", newName, strings.Join(kept, ",\n  "), createSQL[closeIdx+1:]), true, nil
}

func isSQLSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }

// skipComment returns the index just past a comment beginning at i, or i.
// A line comment stops at the newline, leaving it in place: it separates
// tokens.
func skipComment(s string, i int) int {
	if i+1 >= len(s) {
		return i
	}
	if s[i] == '-' && s[i+1] == '-' {
		if nl := strings.IndexByte(s[i:], '\n'); nl >= 0 {
			return i + nl
		}
		return len(s)
	}
	if s[i] == '/' && s[i+1] == '*' {
		if end := strings.Index(s[i+2:], "*/"); end >= 0 {
			return i + 4 + end
		}
		return len(s)
	}
	return i
}

func trimLeadingInert(s string) string {
	i := 0
	for i < len(s) {
		if isSQLSpace(s[i]) {
			i++
		} else if j := skipComment(s, i); j > i {
			i = j
		} else {
			break
		}
	}
	return s[i:]
}

func isTableLevelFKOn(item, ownerCol string) bool {
	tok, after := nextSQLToken(trimLeadingInert(item))
	if strings.EqualFold(tok, "CONSTRAINT") {
		_, after = nextSQLToken(after)
		tok, after = nextSQLToken(after)
	}
	if !strings.EqualFold(tok, "FOREIGN") {
		return false
	}
	if tok, after = nextSQLToken(after); !strings.EqualFold(tok, "KEY") {
		return false
	}
	rest := trimLeadingInert(after)
	if !strings.HasPrefix(rest, "(") {
		return false
	}
	closeIdx := matchingParen(rest, 0)
	if closeIdx < 0 {
		return false
	}
	cols := splitTopLevel(rest[1:closeIdx])
	return len(cols) == 1 && strings.EqualFold(unquoteIdent(strings.TrimSpace(cols[0])), ownerCol)
}

func fkClauseTokenCount(toks []sqlToken) int {
	tok := func(i int) string {
		if i < len(toks) {
			return toks[i].up
		}
		return ""
	}
	switch {
	case tok(0) == "ON" && (tok(1) == "DELETE" || tok(1) == "UPDATE"):
		if tok(2) == "SET" || tok(2) == "NO" {
			return 4
		}
		return 3
	case tok(0) == "NOT" && tok(1) == "DEFERRABLE":
		return 2
	case tok(0) == "DEFERRABLE":
		return 1
	case tok(0) == "INITIALLY", tok(0) == "MATCH":
		return 2
	}
	return 0
}

func columnDefWithoutReferences(item, ownerCol string) (string, bool) {
	fields := strings.Fields(trimLeadingInert(item))
	if len(fields) == 0 || !strings.EqualFold(unquoteIdent(fields[0]), ownerCol) {
		return item, false
	}
	idx := indexKeywordAtDepthZero(item, "REFERENCES")
	if idx < 0 {
		return item, false
	}
	head := strings.TrimRight(item[:idx], " \t\r")
	_, rest := nextSQLToken(item[idx+len("REFERENCES"):])
	rest = trimLeadingInert(rest)
	if strings.HasPrefix(rest, "(") {
		if end := matchingParen(rest, 0); end >= 0 {
			rest = rest[end+1:]
		}
	}
	rest = trimLeadingInert(rest)
	for {
		toks := sqlTokens(rest)
		n := fkClauseTokenCount(toks)
		if n == 0 || n > len(toks) {
			break
		}
		rest = rest[toks[n-1].end:]
	}
	if rest = strings.TrimRight(rest, " \t\n\r"); rest != "" {
		return terminateLineComment(head + " " + rest), true
	}
	return terminateLineComment(head), true
}

type sqlToken struct {
	up         string
	start, end int
}

func scanSQLWordEnd(s string, start int) int {
	i := start
	for i < len(s) {
		if j := skipQuoted(s, i); j > i {
			i = j
			continue
		}
		if isSQLSpace(s[i]) || s[i] == '(' || s[i] == ',' || skipComment(s, i) > i {
			break
		}
		i++
	}
	if i == start {
		i++
	}
	return i
}

func sqlTokens(s string) []sqlToken {
	var out []sqlToken
	for i := 0; i < len(s); {
		if isSQLSpace(s[i]) {
			i++
			continue
		}
		if j := skipComment(s, i); j > i {
			i = j
			continue
		}
		start := i
		if s[i] == '(' || s[i] == ',' {
			i++
		} else {
			i = scanSQLWordEnd(s, start)
		}
		out = append(out, sqlToken{up: strings.ToUpper(s[start:i]), start: start, end: i})
	}
	return out
}

// terminateLineComment appends a newline when s ends inside a comment.
func terminateLineComment(s string) string {
	for i := 0; i < len(s); {
		if j := skipQuoted(s, i); j > i {
			i = j
			continue
		}
		if j := skipComment(s, i); j > i {
			if j == len(s) && !(s[i] == '/' && strings.HasSuffix(s, "*/")) {
				return s + "\n"
			}
			i = j
			continue
		}
		i++
	}
	return s
}

func nextSQLToken(s string) (string, string) {
	s = trimLeadingInert(s)
	if s == "" {
		return "", ""
	}
	if s[0] == '(' {
		return "(", s[1:]
	}
	i := 0
	for i < len(s) {
		if j := skipQuoted(s, i); j > i {
			i = j
			continue
		}
		if isSQLSpace(s[i]) || s[i] == '(' {
			break
		}
		i++
	}
	return s[:i], s[i:]
}

// skipQuoted returns the index just past the quoted run opening at i, or i.
func skipQuoted(s string, i int) int {
	if i < len(s) && (s[i] == '"' || s[i] == '\'' || s[i] == '`' || s[i] == '[') {
		return skipInert(s, i)
	}
	return i
}

func unquoteIdent(s string) string {
	s = strings.TrimSpace(s)
	if len(s) < 2 {
		return s
	}
	switch s[0] {
	case '"', '`', '\'':
		if s[len(s)-1] == s[0] {
			return s[1 : len(s)-1]
		}
	case '[':
		if s[len(s)-1] == ']' {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func walkSQLDepth(s string, start int, fn func(i, depth int) bool) {
	depth := 0
	for i := start; i < len(s); i++ {
		if skip := skipInert(s, i); skip > i {
			i = skip - 1
			continue
		}
		switch s[i] {
		case '(':
			if fn(i, depth) {
				return
			}
			depth++
		case ')':
			depth--
			if fn(i, depth) {
				return
			}
		default:
			if fn(i, depth) {
				return
			}
		}
	}
}

func indexAtDepthZero(s string, c byte) int {
	found := -1
	walkSQLDepth(s, 0, func(i, depth int) bool {
		if depth == 0 && s[i] == c {
			found = i
			return true
		}
		return false
	})
	return found
}

func matchingParen(s string, open int) int {
	found := -1
	walkSQLDepth(s, open, func(i, depth int) bool {
		if s[i] == ')' && depth == 0 {
			found = i
			return true
		}
		return false
	})
	return found
}

func splitTopLevel(body string) []string {
	var out []string
	start := 0
	walkSQLDepth(body, 0, func(i, depth int) bool {
		if depth == 0 && body[i] == ',' {
			out = append(out, body[start:i])
			start = i + 1
		}
		return false
	})
	return append(out, body[start:])
}

func indexKeywordAtDepthZero(s, keyword string) int {
	found := -1
	walkSQLDepth(s, 0, func(i, depth int) bool {
		end := i + len(keyword)
		if depth != 0 || s[i] == '(' || s[i] == ')' || end > len(s) || !asciicase.EqualFold(s[i:end], keyword) {
			return false
		}
		if (i > 0 && isIdentByte(s[i-1])) || (end < len(s) && isIdentByte(s[end])) {
			return false
		}
		found = i
		return true
	})
	return found
}

func isIdentByte(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// skipInert returns the index just past a quoted run or comment starting at i,
// or i.
func skipInert(s string, i int) int {
	if i >= len(s) {
		return i
	}
	if next := skipComment(s, i); next > i {
		return next
	}
	var closer byte
	switch s[i] {
	case '"', '\'', '`':
		closer = s[i]
	case '[':
		closer = ']'
	default:
		return i
	}
	for j := i + 1; j < len(s); j++ {
		if s[j] != closer {
			continue
		}
		if closer != ']' && j+1 < len(s) && s[j+1] == closer {
			j++
			continue
		}
		return j + 1
	}
	return len(s)
}
