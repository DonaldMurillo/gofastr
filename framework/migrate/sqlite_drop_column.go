package migrate

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/entity"
)

var reOwnForeignKey = regexp.MustCompile(`(?i)\bFOREIGN\s+KEY\s*\(([^)]*)\)`)

// sqliteHeldColumns returns the lower-cased columns of ent's table that
// SQLite will not DROP COLUMN: unique, indexed, or in a foreign key.
func sqliteHeldColumns(ent *entity.Entity, env *fkDiffEnv) map[string]bool {
	held := map[string]bool{}
	if env == nil {
		return held
	}
	table := ent.GetTable()
	if cols, ok := lookupKeyCase(env.uniques, table); ok {
		for _, c := range cols {
			held[strings.ToLower(c)] = true
		}
	}
	for _, m := range reOwnForeignKey.FindAllStringSubmatch(ddlWithoutLiterals(lookupStringCase(env.tableDDL, table)), -1) {
		for c := range strings.SplitSeq(m[1], ",") {
			if c = unquoteDDLIdent(strings.TrimSpace(c)); c != "" {
				held[strings.ToLower(c)] = true
			}
		}
	}
	for _, fk := range lookupFKsCase(env.fks, table) {
		for _, c := range fk.cols {
			held[strings.ToLower(c)] = true
		}
	}
	for k, cols := range env.indexed {
		if strings.EqualFold(k, table) {
			for c := range cols {
				held[c] = true
			}
		}
	}
	return held
}

// sqliteRebuildDropNote is the comment line a rebuild carries for each
// column it leaves out.
func sqliteRebuildDropNote(qtable, qcol string) string {
	return fmt.Sprintf("-- DROP COLUMN %s.%s by table rebuild: SQLite cannot drop a column that is UNIQUE, indexed or part of a key in place\n",
		ddlIdent(qtable), ddlIdent(qcol))
}

// indexedColumns returns, per table, the columns its indexes cover, automatic
// ones included.
func indexedColumns(indexes map[string]map[string]liveIndex) map[string]map[string]bool {
	out := make(map[string]map[string]bool, len(indexes))
	for table, held := range indexes {
		cols := map[string]bool{}
		for _, x := range held {
			for _, c := range x.cols {
				cols[c] = true
			}
		}
		out[table] = cols
	}
	return out
}
