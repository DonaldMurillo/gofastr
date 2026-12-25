package migrate

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

func checkSharedPivotMatch(ent *entity.Entity, rel entity.Relation, spec, previous pivotSpec, dialect Dialect) error {
	if len(spec.Cols) != len(previous.Cols) {
		return fmt.Errorf("entity %q relation %q: inconsistent link columns for shared pivot table %q", ent.GetName(), rel.Name, spec.Safe)
	}
	if err := checkPivotColumns(spec, previous.Cols, dialect); err != nil {
		return fmt.Errorf("entity %q relation %q: inconsistent shared declaration: %w", ent.GetName(), rel.Name, err)
	}
	for _, expected := range spec.fks {
		if !slices.ContainsFunc(previous.fks, func(c declaredFK) bool {
			return sameForeignKey(liveFK{cols: c.cols, refTable: c.refTable, refCols: c.refCols, onDelete: string(c.onDelete)}, expected)
		}) {
			return fmt.Errorf("entity %q relation %q: inconsistent referenced table or key for shared pivot table %q", ent.GetName(), rel.Name, spec.Safe)
		}
	}
	return nil
}

func checkGeneratedPivotDeclarations(ordered []*entity.Entity, all map[string]*entity.Entity, dialect Dialect) error {
	canonical := map[string]pivotSpec{}
	for _, ent := range ordered {
		if err := checkEntityPivots(ent, all, dialect, canonical); err != nil {
			return err
		}
	}
	return nil
}

func checkEntityPivots(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, canonical map[string]pivotSpec) error {
	for _, rel := range ent.Config.Relations {
		if rel.Type != entity.RelManyToMany || rel.Through == "" || pivotHasEntity(rel.Through, all) {
			continue
		}
		spec, err := buildPivotSpec(ent, rel, all, dialect)
		if err != nil {
			return err
		}
		key := asciicase.Lower(spec.Safe)
		previous, exists := canonical[key]
		if !exists {
			canonical[key] = spec
			continue
		}
		if err := checkSharedPivotMatch(ent, rel, spec, previous, dialect); err != nil {
			return err
		}
	}
	return nil
}

func checkLivePivotConstraints(ctx context.Context, database queryer, spec pivotSpec, dialect Dialect) ([]liveFK, error) {
	keys, err := readLiveKeysQ(ctx, database, []string{spec.Safe}, dialect)
	if err != nil {
		return nil, err
	}
	if !sameColumnSet(uncutKey(spec.links, keys[spec.Safe].cols, dialect), slices.Sorted(maps.Keys(spec.Cols))) {
		return nil, fmt.Errorf("pivot table %q: composite primary key drifted; migrate the pivot explicitly", spec.Safe)
	}
	foreignKeys, err := readLiveForeignKeysQ(ctx, database, []string{spec.Safe}, dialect)
	if err != nil {
		return nil, err
	}
	return foreignKeys[spec.Safe], spec.checkKeys(foreignKeys[spec.Safe], dialect)
}

func (spec pivotSpec) checkKeys(fks []liveFK, dialect Dialect) error {
	for _, expected := range spec.fks {
		if !slices.ContainsFunc(expected.liveOnes(spec.links, fks, dialect), func(actual liveFK) bool { return sameForeignKey(actual, expected) }) {
			return fmt.Errorf("pivot table %q: cascading foreign key for %v drifted; migrate the pivot explicitly", spec.Safe, expected.cols)
		}
	}
	return nil
}

// PivotTable is one many_to_many pivot table AutoMigrate creates itself
// (no registered entity owns it): two link columns, each a foreign key
// to one end's one-column primary key, both ON DELETE CASCADE.
type PivotTable struct {
	Table       string // the relation's Through table
	LocalKey    string // pivot column referencing SourceTable(SourceKey)
	SourceTable string
	SourceKey   string
	TargetFK    string // pivot column referencing TargetTable(TargetKey)
	TargetTable string
	TargetKey   string
}

// GeneratedPivotTables lists the pivot tables AutoMigrate creates for reg,
// resolved as the migrator resolves them; a relation the migrator refuses
// has no table and is left out.
func GeneratedPivotTables(reg entity.Registry) []PivotTable {
	if reg == nil {
		return nil
	}
	all := UnionEntities(reg)
	var out []PivotTable
	for ent, rel := range generatedPivots(pivotOrder(all), all) {
		target := all[rel.Entity]
		if target == nil {
			continue
		}
		sourceKey, serr := ent.KeyColumn()
		targetKey, terr := target.KeyColumn()
		if serr != nil || terr != nil {
			continue
		}
		out = append(out, PivotTable{
			Table: rel.Through, LocalKey: rel.LocalKey, SourceTable: ent.GetTable(), SourceKey: sourceKey,
			TargetFK: rel.ForeignKeyTarget, TargetTable: target.GetTable(), TargetKey: targetKey,
		})
	}
	return out
}
