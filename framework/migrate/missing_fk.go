package migrate

import (
	"context"
	"database/sql"
	"log/slog"
	"slices"

	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func warnMissingForeignKeys(ctx context.Context, db *sql.DB, ordered []*entity.Entity, all map[string]*entity.Entity, dialect Dialect) {
	live, err := readLiveForeignKeysQ(ctx, db, slices.Compact(slices.Sorted(slices.Values(managedTables(ordered)))), dialect)
	if err != nil {
		slog.Warn("migrate: could not check the declared foreign keys against the database", "err", err)
		return
	}
	warned := map[string]bool{}
	for _, ent := range ordered {
		declared, err := declaredForeignKeys(ent, all)
		if err != nil || ent.Config.Unmanaged || len(ent.GetFields()) == 0 {
			continue
		}
		table := ent.GetTable()
		for _, fk := range declared {
			key := fkKeepKey(table, fk.cols)
			held := fk.liveOnes(ent, live[table], dialect)
			if warned[key] || slices.ContainsFunc(held, func(l liveFK) bool { return sameForeignKey(l, fk) }) {
				continue
			}
			warned[key] = true
			warnMissingForeignKey(table, fk, held)
		}
	}
}

// liveOnes is the foreign keys of live on fk's columns, named as fk names them.
func (fk declaredFK) liveOnes(ent *entity.Entity, live []liveFK, dialect Dialect) []liveFK {
	var out []liveFK
	for _, l := range live {
		if l.cols = uncutKey(ent, l.cols, dialect); sameColumnSet(l.cols, fk.cols) {
			out = append(out, fk.named(l, dialect))
		}
	}
	return out
}

// named is l with the table and columns it references spelled as fk spells
// them, when both are foreign keys on the same columns onto one table.
func (fk declaredFK) named(l liveFK, dialect Dialect) liveFK {
	if sameColumnSet(l.cols, fk.cols) && refIsTable(l, fk.refTable, dialect) {
		l.refTable, l.refCols = fk.refTable, uncutKey(fk.target, l.refCols, dialect)
	}
	return l
}

func warnMissingForeignKey(table string, fk declaredFK, held []liveFK) {
	holds := "no foreign key on these columns"
	if len(held) > 0 {
		holds = describeFK(held[0].cols, held[0].refTable, held[0].refCols) + " ON DELETE " + canonicalOnDelete(held[0].onDelete)
	}
	slog.Warn("migrate: a declared foreign key is not in the database: boot adds none to a table that is already there",
		"table", table,
		"declared", describeFK(fk.cols, fk.refTable, fk.refCols)+" ON DELETE "+canonicalOnDelete(string(fk.onDelete)),
		"database", holds,
		"fix", "run `gofastr migrate generate`; if it writes nothing for this key, apply DiffSchema's changes or add the key in a migration by hand")
}
