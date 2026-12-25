package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// Converge takes d from the tables before declares to those after declares, keeping the rows; an error wraps ErrTableRestored when every table is as it was.
func Converge(d *sql.DB, before, after *framework.Registry) error {
	DeferDanglingRelations(after)
	p, err := planTables(before, after)
	if err == nil {
		err = tryDrops(d, p.drops)
	}
	if err == nil {
		err = p.rebuildStuckColumns(d)
	}
	if err != nil {
		return errors.Join(err, ErrTableRestored)
	}
	if err := rebuildTables(d, after, p.moves, p.drops); err != nil {
		return err
	}
	for table, cols := range p.trims {
		if err := DropColumns(d, after, table, cols); err != nil {
			return err
		}
	}
	for _, t := range p.keyed {
		err := rebuildTables(d, after, []tableMove{{from: t, to: t, loose: true}}, nil)
		if err != nil && !errors.Is(err, ErrTableRestored) {
			return err
		}
		if err != nil {
			log.Printf("kiln/db: %s has no new foreign key until the next reload: %v", t, err)
		}
	}
	return nil
}

func tryDrops(d *sql.DB, tables []string) error {
	if len(tables) == 0 {
		return nil
	}
	return tryOut(d, func(ctx context.Context, tx *sql.Tx) error { return dropTables(ctx, tx, tables) })
}

func tryOut(d *sql.DB, fn func(context.Context, *sql.Tx) error) error {
	ctx := context.Background()
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("kiln/db: drop: %w", err)
	}
	defer tx.Rollback()
	return fn(ctx, tx)
}

// rebuildStuckColumns moves each table SQLite will not drop a column of, so the one rebuild that can be put back whole takes it.
func (p *tablePlan) rebuildStuckColumns(d *sql.DB) error {
	for _, table := range slices.Sorted(maps.Keys(p.trims)) {
		t, err := MainName(table)
		if err != nil {
			return fmt.Errorf("kiln/db: drop columns: %w", err)
		}
		if tryOut(d, func(ctx context.Context, tx *sql.Tx) error { return dropInPlace(ctx, tx, t, p.trims[table]) }) != nil {
			p.moves = append(p.moves, tableMove{from: table, to: table})
			delete(p.trims, table)
		}
	}
	return nil
}

func dropTables(ctx context.Context, d execer, tables []string) error {
	for _, t := range tables {
		if err := dropTable(ctx, d, t); err != nil {
			return err
		}
	}
	return nil
}

type tablePlan struct {
	moves []tableMove
	drops []string
	trims map[string][]string
	keyed []string
}

func planTables(before, after *framework.Registry) (p tablePlan, err error) {
	defer recoverTo(&err)
	was, now := declaredTables(before), declaredTables(after)
	declared := map[string]bool{}
	for _, n := range now {
		declared[asciicase.Lower(n.name)] = true
	}
	p.trims = map[string][]string{}
	for _, key := range slices.Sorted(maps.Keys(was)) {
		w := was[key]
		n, stays := now[key]
		switch {
		case stays && asciicase.EqualFold(w.name, n.name):
			p.compare(w, n)
		case declared[asciicase.Lower(w.name)]:
		case stays:
			p.moves = append(p.moves, tableMove{from: w.name, to: n.name, loose: true})
		default:
			p.drops = append(p.drops, w.name)
		}
	}
	if len(p.moves)+len(p.drops) > 0 {
		for _, t := range slices.Sorted(maps.Keys(p.trims)) {
			p.moves = append(p.moves, tableMove{from: t, to: t, loose: true})
		}
		p.trims = nil
	}
	for _, m := range p.moves {
		p.setAsideTarget(m, was)
	}
	return p, nil
}

// setAsideTarget moves the table m's rows join as well, so a refused edit puts it back without the columns m would add.
func (p *tablePlan) setAsideTarget(m tableMove, was map[string]declaredTable) {
	for _, w := range was {
		joined := asciicase.EqualFold(w.name, m.to)
		if joined && !slices.ContainsFunc(p.moves, func(o tableMove) bool { return asciicase.EqualFold(o.from, m.to) }) {
			p.moves = append(p.moves, tableMove{from: w.name, to: w.name, loose: true})
		}
	}
}

func (p *tablePlan) compare(w, n declaredTable) {
	if w.shared || n.shared {
		return
	}
	if w.outgrownBy(n) {
		p.moves = append(p.moves, tableMove{from: w.name, to: n.name, loose: true})
		return
	}
	if gone := w.columnsNotIn(n); len(gone) > 0 {
		p.trims[w.name] = gone
	}
	if !subset(n.keys, w.keys) {
		p.keyed = append(p.keyed, n.name)
	}
}

type declaredTable struct {
	name    string
	columns []declaredColumn
	keys    []string
	uniques []string
	shared  bool
}

type declaredColumn struct {
	name, storage, dflt string
	required, unique    bool
}

func (w declaredTable) outgrownBy(n declaredTable) bool {
	if !subset(w.keys, n.keys) || !subset(w.uniques, n.uniques) {
		return true
	}
	return slices.ContainsFunc(w.columns, func(c declaredColumn) bool {
		i := n.column(c.name)
		return i >= 0 && c.outgrownBy(n.columns[i])
	})
}

func (c declaredColumn) outgrownBy(n declaredColumn) bool {
	return c.name != n.name || c.storage != n.storage || c.dflt != n.dflt ||
		(c.required && !n.required) || (c.unique && !n.unique)
}

func (w declaredTable) columnsNotIn(n declaredTable) []string {
	var gone []string
	for _, c := range w.columns {
		if n.column(c.name) < 0 {
			gone = append(gone, c.name)
		}
	}
	return gone
}

func (w declaredTable) column(name string) int {
	return slices.IndexFunc(w.columns, func(c declaredColumn) bool { return asciicase.EqualFold(c.name, name) })
}

func subset(a, b []string) bool {
	return !slices.ContainsFunc(a, func(s string) bool { return !slices.Contains(b, s) })
}

func declaredTables(registry *framework.Registry) map[string]declaredTable {
	snap := migrate.SnapshotFromRegistry(registry, migrate.DialectSQLite)
	out := map[string]declaredTable{}
	users := map[string]int{}
	entityTable := map[string]bool{}
	for name, e := range registry.All() {
		types, managed := snap.Tables[e.GetTable()]
		if !managed {
			continue
		}
		t := declaredIn(snap, e.GetTable())
		for _, f := range e.GetFields() {
			t.columns = append(t.columns, declaredColumn{
				name: f.Name, storage: storageOf(types[f.Name]), dflt: migrate.ColumnDefaultClause(f, migrate.DialectSQLite),
				required: f.Required, unique: slices.Contains(snap.UniqueColumns[t.name], f.Name),
			})
		}
		out["entity "+name] = t
		entityTable[t.name] = true
		users[asciicase.Lower(t.name)]++
	}
	for key, t := range out {
		t.shared = users[asciicase.Lower(t.name)] > 1
		out[key] = t
	}
	for table, types := range snap.Tables {
		if entityTable[table] {
			continue
		}
		t := declaredIn(snap, table)
		for _, c := range slices.Sorted(maps.Keys(types)) {
			t.columns = append(t.columns, declaredColumn{name: c, storage: storageOf(types[c])})
		}
		out["pivot "+asciicase.Lower(table)] = t
	}
	return out
}

func declaredIn(snap migrate.SchemaSnapshot, table string) declaredTable {
	t := declaredTable{name: table}
	for line := range strings.SplitSeq(snap.TableDDL[table], "\n") {
		if key := strings.Trim(line, "\t,"); strings.HasPrefix(key, "FOREIGN KEY (") {
			t.keys = append(t.keys, key)
		}
	}
	for _, ix := range snap.Indices[table] {
		if strings.HasPrefix(ix, "CREATE UNIQUE INDEX") {
			t.uniques = append(t.uniques, ix)
		}
	}
	return t
}

func storageOf(sqlType string) string {
	base, _, _ := strings.Cut(sqlType, "(")
	if base == "VARCHAR" {
		return "TEXT"
	}
	return base
}
