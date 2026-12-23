package migrate_test

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// randomTable is a table before and after a change: its links, by the table
// they lead to, are columns with or without a relation.
type randomTable struct {
	name                 string
	exists, retyped      bool
	columns, from, links map[string]bool
	actions              map[string]entity.OnDeleteAction
}

func randomTables(rng *rand.Rand) []randomTable {
	out := make([]randomTable, 3+rng.Intn(3))
	names := []string{"a", "b", "c", "d", "e"}[:len(out)]
	for i := range out {
		out[i] = randomTable{name: names[i], exists: rng.Intn(5) < 2, retyped: rng.Intn(4) == 0,
			columns: map[string]bool{}, from: map[string]bool{}, links: map[string]bool{}, actions: map[string]entity.OnDeleteAction{}}
	}
	actions := []entity.OnDeleteAction{"", entity.OnDeleteCascade, entity.OnDeleteSetNull, entity.OnDeleteRestrict}
	for _, tab := range out {
		for _, to := range out {
			if rng.Intn(5) < 2 {
				tab.links[to.name], tab.actions[to.name] = true, actions[rng.Intn(len(actions))]
				tab.columns[to.name] = rng.Intn(3) > 0
				tab.from[to.name] = tab.columns[to.name] && to.exists && rng.Intn(3) == 0
			}
		}
	}
	return out
}

func (r randomTable) entity(columns, links map[string]bool, n schema.FieldType) *entity.Entity {
	cfg := keyedOn(r.name, "id", schema.Field{Name: "n", Type: n})
	for _, to := range []string{"a", "b", "c", "d", "e"} {
		if columns[to] {
			cfg.Fields = append(cfg.Fields, schema.Field{Name: to + "_id", Type: schema.String})
		}
		if links[to] {
			cfg.Relations = append(cfg.Relations, onDelete(entity.BelongsTo("to_"+to, to, to+"_id"), r.actions[to]))
		}
	}
	return entity.Define(r.name, cfg)
}

func randomChange(rng *rand.Rand) (before, after fkReg) {
	for _, r := range randomTables(rng) {
		n := schema.String
		if r.exists {
			before = append(before, r.entity(r.columns, r.from, n))
			if r.retyped {
				n = schema.Int
			}
		}
		after = append(after, r.entity(r.links, r.links, n))
	}
	return before, after
}

// A generated file runs over tables with rows, whatever tables and relations
// it adds, and leaves nothing to generate or to repair.
func TestGeneratedFileOfRandomRelationsRuns(t *testing.T) {
	for d, runs := range map[migrate.Dialect]int64{migrate.DialectSQLite: 200, migrate.DialectPostgres: 20} {
		var ran int64
		for seed := range runs {
			before, after := randomChange(rand.New(rand.NewSource(seed)))
			t.Run(fmt.Sprint(d, " ", seed), func(t *testing.T) {
				_, _, _, err := migrate.GenerateMigration(after, migrate.SnapshotFromRegistry(before, d), d)
				if err != nil && strings.Contains(err.Error(), "cannot generate this SQLite table rebuild") {
					return
				}
				ran++
				runRandomChange(t, d, before, after)
			})
		}
		if ran < runs/4 {
			t.Errorf("%s: %d of %d changes were generated", d, ran, runs)
		}
	}
}

func runRandomChange(t *testing.T, d migrate.Dialect, before, after fkReg) {
	db := testdb.Open(t, d)
	from, to := migrate.Plan{Registry: before}, migrate.Plan{Registry: after}
	genChain(t, db, d, from)
	for _, ent := range before {
		fkExec(t, db, "INSERT INTO "+ent.GetTable()+" (id) VALUES ('1')")
	}
	for _, ent := range before {
		for _, f := range ent.GetFields()[2:] {
			if before.All()[strings.TrimSuffix(f.Name, "_id")] != nil {
				fkExec(t, db, "UPDATE "+ent.GetTable()+" SET "+f.Name+" = '1'")
			}
		}
	}
	genChain(t, db, d, from, to)
	for _, ent := range before {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM " + ent.GetTable()).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s has %d rows, %v; want its one", ent.GetTable(), n, err)
		}
	}
	if up, _, _, err := migrate.GeneratePlan(to, migrate.SnapshotFromPlan(to, d), d); err != nil || up != "" {
		t.Errorf("generating again = %q, %v; want nothing", up, err)
	}
	if left, err := migrate.DiffSchema(t.Context(), db, after); err != nil || len(left) > 0 {
		t.Errorf("DiffSchema still finds %v, %v", left, err)
	}
}
