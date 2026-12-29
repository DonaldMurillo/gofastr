package migrate

import (
	"github.com/DonaldMurillo/gofastr/core/lazyre"
	"strings"
)

// ParseDialect resolves a driver flag value (sqlite, sqlite3, postgres,
// postgresql, pgx) in any case to its DDL dialect.
func ParseDialect(driver string) (Dialect, bool) {
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "sqlite", "sqlite3":
		return DialectSQLite, true
	case "postgres", "postgresql", "pgx":
		return DialectPostgres, true
	}
	return "", false
}

// MigrationReport summarizes a generated migration file: its path (empty when
// the schema is up to date), every destructive DROP TABLE or DROP COLUMN its
// Up section runs, and whether the file has a Down section.
type MigrationReport struct {
	Path       string
	Drops      []string
	Reversible bool
}

// DestructiveDrops returns every DROP TABLE and DROP COLUMN statement in the
// Up section of a rendered migration file, including SQLite table-rebuild
// column-drop notes. Drops inside string literals, quoted identifiers,
// comments, dollar-quoted routine bodies and the Down section are ignored,
// and so is the drop of a rebuild guard's own temporary table.
func DestructiveDrops(content string) []string {
	up, ok := upSection(content)
	if !ok {
		return nil
	}
	var drops []string
	walkSQL(up, func(stmt string) {
		stmt = strings.TrimSpace(stmt)
		if m := dropTableRe.FindStringSubmatch(stmt); m != nil {
			for _, t := range qualNameRe.FindAllString(m[1], -1) {
				if name := unquoteQualIdent(t); name != rebuildGuardTable {
					drops = append(drops, "DROP TABLE "+name)
				}
			}
		} else if m := dropColumnRe.FindStringSubmatch(stmt); m != nil {
			drops = append(drops, "DROP COLUMN "+unquoteQualIdent(m[1])+"."+unquoteQualIdent(m[2]))
		}
	}, func(comment string) {
		if m := rebuildDropNote.FindStringSubmatch(comment); m != nil {
			drops = append(drops, "DROP COLUMN "+unquoteQualIdent(m[1])+"."+unquoteQualIdent(m[2]))
		}
	})
	return drops
}

func upSection(content string) (string, bool) {
	var b strings.Builder
	in := false
	for line := range strings.SplitSeq(content, "\n") {
		if strings.HasPrefix(line, "-- +migrate") {
			if in {
				break
			}
			in = strings.HasPrefix(line, "-- +migrate Up")
			continue
		}
		if in {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return b.String(), in
}

func walkSQL(sql string, onStmt, onLineComment func(string)) {
	var cur []byte
	for i := 0; i < len(sql); {
		switch c := sql[i]; {
		case c == '\'', c == '"':
			end := scanQuoted(sql, i, c, c == '\'' && i > 0 && (sql[i-1] == 'E' || sql[i-1] == 'e'))
			cur, i = append(cur, sql[i:end]...), end
		case c == '$':
			if end, ok := scanDollarQuoted(sql, i); ok {
				cur, i = append(cur, sql[i:end]...), end
				continue
			}
			cur, i = append(cur, c), i+1
		case c == '-' && i+1 < len(sql) && sql[i+1] == '-':
			end := skipComment(sql, i)
			onLineComment(sql[i:end])
			cur, i = append(cur, ' '), end
		case c == '/' && i+1 < len(sql) && sql[i+1] == '*':
			cur, i = append(cur, ' '), scanBlockComment(sql, i)
		case c == ';':
			onStmt(string(cur))
			cur, i = cur[:0], i+1
		default:
			cur, i = append(cur, c), i+1
		}
	}
	if strings.TrimSpace(string(cur)) != "" {
		onStmt(string(cur))
	}
}

func scanQuoted(sql string, start int, quote byte, escapes bool) int {
	for i := start + 1; i < len(sql); i++ {
		if escapes && sql[i] == '\\' && i+1 < len(sql) {
			i++
			continue
		}
		if sql[i] != quote {
			continue
		}
		if i+1 < len(sql) && sql[i+1] == quote {
			i++
			continue
		}
		return i + 1
	}
	return len(sql)
}

func scanDollarQuoted(sql string, start int) (int, bool) {
	delim := dollarQuoteRe.FindString(sql[start:])
	if delim == "" {
		return 0, false
	}
	if end := strings.Index(sql[start+len(delim):], delim); end >= 0 {
		return start + len(delim)*2 + end, true
	}
	return len(sql), true
}

func scanBlockComment(sql string, start int) int {
	depth, i := 1, start+2
	for i < len(sql) && depth > 0 {
		switch {
		case strings.HasPrefix(sql[i:], "/*"):
			depth, i = depth+1, i+2
		case strings.HasPrefix(sql[i:], "*/"):
			depth, i = depth-1, i+2
		default:
			i++
		}
	}
	return i
}

const (
	identPart = `(?:\"[^\"]+\"|[A-Za-z_][A-Za-z0-9_$]*)`
	qualName  = identPart + `(?:\.` + identPart + `)*`
)

var (
	dollarQuoteRe   = lazyre.Pattern{Expr: `^\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$`}
	dropTableRe     = lazyre.Pattern{Expr: `(?i)^DROP\s+TABLE\s+(?:IF\s+EXISTS\s+)?(` + qualName + `(?:\s*,\s*` + qualName + `)*)`}
	qualNameRe      = lazyre.Pattern{Expr: qualName}
	dropColumnRe    = lazyre.Pattern{Expr: `(?i)^ALTER\s+TABLE\s+(` + qualName + `)\s+DROP\s+COLUMN\s+(?:IF\s+EXISTS\s+)?(` + identPart + `)`}
	rebuildDropNote = lazyre.Pattern{Expr: `^-- DROP COLUMN (` + qualName + `)\.(` + identPart + `) by table rebuild`}
)

func unquoteQualIdent(s string) string {
	parts := strings.Split(s, ".")
	for i, p := range parts {
		parts[i] = strings.Trim(p, `"`)
	}
	return strings.Join(parts, ".")
}
