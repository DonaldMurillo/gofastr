package migrate

import (
	"maps"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// tableKey is the name two spellings of one table share: lower case, the
// default schema (main, public) dropped.
func tableKey(dialect Dialect, table string) string {
	return strings.TrimPrefix(asciicase.Lower(table), defaultSchema(dialect)+".")
}

func defaultSchema(dialect Dialect) string { return pgOr(dialect, "public", "main") }

// refersTo reports whether ref, the parent a REFERENCES clause in child's
// CREATE TABLE names, is table.
func refersTo(dialect Dialect, child, ref, table string) bool {
	if dialect == DialectSQLite && !strings.Contains(ref, ".") {
		if i := strings.LastIndexByte(child, '.'); i >= 0 {
			ref = child[:i+1] + ref
		}
	}
	return tableKey(dialect, ref) == tableKey(dialect, table)
}

func declaredTableNames(all map[string]*entity.Entity) []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(all)) {
		ent := all[name]
		out = append(out, ent.GetTable())
		for _, rel := range ent.Config.Relations {
			if rel.Type == entity.RelManyToMany && rel.Through != "" {
				out = append(out, rel.Through)
			}
		}
	}
	return out
}

func respellRenames(keys, declared []string, dialect Dialect) map[string]string {
	named := make(map[string]bool, len(declared))
	for _, want := range declared {
		named[strings.ToLower(want)] = true
	}
	renames := map[string]string{}
	for _, want := range declared {
		if keyHas(keys, want) {
			continue
		}
		for _, k := range keys {
			if !named[strings.ToLower(k)] && tableKey(dialect, k) == tableKey(dialect, want) {
				renames[k] = want
				break
			}
		}
	}
	return renames
}

// respellTables re-keys prev's per-table records to the spelling the plan
// declares when the two differ by the default schema. prev's maps are not
// modified.
func respellTables(prev SchemaSnapshot, declared []string, dialect Dialect) SchemaSnapshot {
	renames := respellRenames(slices.Sorted(maps.Keys(prev.Tables)), declared, dialect)
	if len(renames) == 0 {
		return prev
	}
	out := prev
	out.Tables = rekeyTables(prev.Tables, renames)
	out.TableDDL = rekeyTables(prev.TableDDL, renames)
	out.PrimaryKeys = rekeyTables(prev.PrimaryKeys, renames)
	out.UniqueColumns = rekeyTables(prev.UniqueColumns, renames)
	out.Indices = rekeyTables(prev.Indices, renames)
	sqlite := dialect == DialectSQLite
	for from, to := range renames {
		ddls, ok := out.Indices[to]
		if !ok {
			continue
		}
		respelled := make([]string, len(ddls))
		for i, ddl := range ddls {
			name := parseIndexName(ddl)
			respelled[i] = strings.Replace(ddl, " "+query.IndexOn(sqlite, ddlIdent(name), ddlIdent(from))+" (", " "+query.IndexOn(sqlite, ddlIdent(name), ddlIdent(to))+" (", 1)
		}
		out.Indices[to] = respelled
	}
	return out
}

func rekeyTables[V any](m map[string]V, renames map[string]string) map[string]V {
	if m == nil {
		return nil
	}
	out := make(map[string]V, len(m))
	for k, v := range m {
		if to, ok := renames[k]; ok {
			k = to
		}
		out[k] = v
	}
	return out
}
