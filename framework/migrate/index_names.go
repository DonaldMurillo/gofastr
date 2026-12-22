package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

type indexClaim struct {
	table    string
	def      string
	declared string
}

// indexClaims holds the index names a plan uses in each schema; home is the
// schema of a table named without one.
type indexClaims struct {
	home string
	held map[string]indexClaim
}

func (c indexClaims) add(table, name string, idx entity.Index) error {
	schema, base := splitTable(asciicase.Lower(table))
	if schema == "" {
		schema = c.home
	}
	schema = pgIdentCut(schema)
	key := schema + "." + pgIdentCut(asciicase.Lower(name))
	want := indexClaim{table: schema + "." + base, def: indexSignature(idx), declared: asciicase.Lower(table)}
	prev, ok := c.held[key]
	switch {
	case !ok:
		c.held[key] = want
		return nil
	case prev.table != want.table:
		return fmt.Errorf("index name %q is used on both table %s and table %s; both engines keep one index per name in a schema, "+
			"so the second would never be created: give one of them its own Index.Name", name, prev.declared, want.declared)
	case prev.def != want.def:
		return fmt.Errorf("table %s declares two different indexes named %q; only the first would be created: give each its own Index.Name", table, name)
	}
	return nil
}

func (c indexClaims) addEntity(ent *entity.Entity) error {
	table := ent.GetTable()
	for _, col := range uniqueColumns(ent) {
		name, err := uniqueIndexName(ent, col)
		if err != nil {
			return err
		}
		if err := c.add(table, name, entity.Index{Columns: []string{col}, Unique: true}); err != nil {
			return err
		}
	}
	for _, idx := range entityIndices(ent) {
		name := idx.Name
		if name == "" {
			if len(idx.Columns) == 0 {
				continue
			}
			name = defaultIndexName(table, idx.Columns)
		}
		if err := c.add(table, name, idx); err != nil {
			return err
		}
	}
	return nil
}

// checkIndexNames refuses two different indexes with one name in one schema,
// home being the schema of a table named without one.
func checkIndexNames(ordered []*entity.Entity, all map[string]*entity.Entity, home string) error {
	claims := indexClaims{home: home, held: map[string]indexClaim{}}
	for _, ent := range ordered {
		if ent.Config.Unmanaged || len(ent.GetFields()) == 0 {
			continue
		}
		if err := claims.addEntity(ent); err != nil {
			return fmt.Errorf("migrate %s: %w", ent.GetName(), err)
		}
	}
	for ent, rel := range generatedPivots(ordered, all) {
		cols := []string{rel.ForeignKeyTarget}
		if err := claims.add(rel.Through, defaultIndexName(rel.Through, cols), entity.Index{Columns: cols}); err != nil {
			return fmt.Errorf("migrate %s: pivot %s: %w", ent.GetName(), rel.Through, err)
		}
	}
	return nil
}

// checkLiveIndexNames is checkIndexNames with the schema db puts an
// unqualified table in.
func checkLiveIndexNames(ctx context.Context, db *sql.DB, ordered []*entity.Entity, all map[string]*entity.Entity, dialect Dialect) error {
	home := defaultSchema(dialect)
	qualified := slices.ContainsFunc(declaredTableNames(all), func(t string) bool { return strings.Contains(t, ".") })
	if dialect == DialectPostgres && qualified {
		if err := db.QueryRowContext(ctx, `SELECT coalesce(current_schema(), '')`).Scan(&home); err != nil {
			return fmt.Errorf("migrate: read the current schema: %w", wrapConnErr(err))
		}
	}
	return checkIndexNames(ordered, all, home)
}

func indexSignature(idx entity.Index) string {
	cols := slices.Clone(idx.Columns)
	for i, c := range cols {
		cols[i] = asciicase.Lower(c)
	}
	return fmt.Sprintf("unique=%t cols=%s expr=%s", idx.Unique, strings.Join(cols, ","), strings.TrimSpace(idx.Expression))
}
