package migrate

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// colConstraint is a column's NOT NULL and " DEFAULT …" clause ("" for none).
type colConstraint struct {
	notNull bool
	dflt    string
}

// declaredConstraint is f's NOT NULL and DEFAULT as columnDefs writes them.
func declaredConstraint(f schema.Field, keys []string, dialect Dialect, colType string) colConstraint {
	inKey := slices.Contains(keys, f.Name)
	rowid := len(keys) == 1 && strings.EqualFold(strings.TrimSpace(colType), "INTEGER")
	return colConstraint{
		notNull: (f.Required && f.AutoGenerate == schema.AutoNone) || (inKey && len(keys) > 1) ||
			(inKey && dialect == DialectSQLite && !rowid),
		dflt: ColumnDefaultClause(f, dialect),
	}
}

// recordedConstraints reads the NOT NULL and DEFAULT of each column a
// buildCreateTableSQL statement defines, keyed by lower-cased name.
func recordedConstraints(ddl string) (map[string]colConstraint, bool) {
	defs, ok := recordedColumnDefs(ddl)
	if !ok {
		return nil, false
	}
	out := make(map[string]colConstraint, len(defs))
	for _, def := range defs {
		c := colConstraint{notNull: strings.Contains(" "+def.head+" ", " NOT NULL ")}
		if def.dflt != "" {
			c.dflt = " DEFAULT " + def.dflt
		}
		out[strings.ToLower(def.name)] = c
	}
	return out, true
}

type recordedColumnDef struct {
	name, head, dflt string
}

// recordedColumnDefs reads the column definitions of a buildCreateTableSQL
// statement, leaving out its PRIMARY KEY and FOREIGN KEY table constraints.
func recordedColumnDefs(ddl string) ([]recordedColumnDef, bool) {
	_, defs, ok := recordedDefs(ddl)
	if !ok {
		return nil, false
	}
	var out []recordedColumnDef
	for _, def := range defs {
		name, rest, _ := strings.Cut(def, " ")
		if (strings.EqualFold(name, "PRIMARY") || strings.EqualFold(name, "FOREIGN")) && strings.HasPrefix(strings.ToUpper(rest), "KEY") {
			continue
		}
		head, dflt, _ := strings.Cut(rest, " DEFAULT ")
		out = append(out, recordedColumnDef{name: unquoteDDLIdent(name), head: head, dflt: dflt})
	}
	return out, true
}

func recordedDefs(ddl string) (head string, defs []string, ok bool) {
	head, body, ok := strings.Cut(ddl, " (\n\t")
	if !ok {
		return ddl, nil, false
	}
	return head, splitColumnDefs(strings.TrimSuffix(body, "\n)")), true
}

func splitColumnDefs(body string) []string {
	var out []string
	start := 0
	for i := 0; i < len(body); {
		if j := skipInert(body, i); j > i {
			i = j
		} else if strings.HasPrefix(body[i:], ",\n\t") {
			out = append(out, body[start:i])
			i += len(",\n\t")
			start = i
		} else {
			i++
		}
	}
	return append(out, body[start:])
}

func pgConstraintAlters(entName, qtable, col, qcol string, was, now colConstraint, nullFlip, dfltFlip bool) []SchemaChange {
	var alters []SchemaChange
	if nullFlip {
		set, unset, summary := "SET NOT NULL", "DROP NOT NULL", fmt.Sprintf("%s: set %s NOT NULL (fails while a row holds NULL)", entName, col)
		if !now.notNull {
			set, unset, summary = unset, set, fmt.Sprintf("%s: drop NOT NULL on %s", entName, col)
		}
		alters = append(alters, SchemaChange{
			Summary: summary,
			SQL:     fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s %s", ddlIdent(qtable), ddlIdent(qcol), set),
			Down:    fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s %s", ddlIdent(qtable), ddlIdent(qcol), unset),
		})
	}
	if dfltFlip {
		summary := fmt.Sprintf("%s: set %s%s", entName, col, now.dflt)
		if now.dflt == "" {
			summary = fmt.Sprintf("%s: drop default on %s", entName, col)
		}
		alters = append(alters, SchemaChange{
			Summary: summary,
			SQL:     alterDefaultSQL(qtable, qcol, now.dflt),
			Down:    alterDefaultSQL(qtable, qcol, was.dflt),
		})
	}
	return alters
}

// constraintChanges compares each existing column's declared NOT NULL and
// DEFAULT with prevDDL's: one ALTER per change on Postgres, the changed
// columns on SQLite.
func constraintChanges(ent *entity.Entity, dialect Dialect, qtable, prevDDL string, renameOldByNew map[string]string, defaultOwned map[string]bool) (alters []SchemaChange, changed []string, err error) {
	prev, ok := recordedConstraints(prevDDL)
	if !ok {
		return nil, nil, nil
	}
	keys := ent.KeyColumns()
	for _, f := range ent.GetFields() {
		low := strings.ToLower(f.Name)
		was, ok := prev[cmp.Or(renameOldByNew[low], low)]
		if !ok || slices.Contains(keys, f.Name) {
			continue
		}
		now := declaredConstraint(f, keys, dialect, "")
		nullFlip, dfltFlip := now.notNull != was.notNull, now.dflt != was.dflt && !defaultOwned[low]
		if !nullFlip && !dfltFlip {
			continue
		}
		changed = append(changed, f.Name)
		if dialect == DialectSQLite {
			continue
		}
		qcol, err := query.SafeIdent(f.Name)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid column name %q: %w", f.Name, err)
		}
		alters = append(alters, pgConstraintAlters(ent.GetName(), qtable, f.Name, qcol, was, now, nullFlip, dfltFlip)...)
	}
	return alters, changed, nil
}

func alterDefaultSQL(qtable, qcol, clause string) string {
	qtable, qcol = ddlIdent(qtable), ddlIdent(qcol)
	if clause == "" {
		return fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP DEFAULT", qtable, qcol)
	}
	return fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET%s", qtable, qcol, clause)
}
