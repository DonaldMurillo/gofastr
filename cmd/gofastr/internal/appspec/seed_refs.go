package appspec

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework"
)

// seedRefs finds which seed rows a relation value of a later row can name.
type seedRefs struct {
	entities map[string]framework.EntityDeclaration
	hooks    []AppSpecHook
	blocks   map[string]AppSpecSeedEntity
	columns  map[[2]string]*seedColumnRows
}

// seedColumnRows maps each value of a seeded column to the first row that
// holds it; open says a row may also hold a value the spec does not show.
type seedColumnRows struct {
	first map[string]int
	open  bool
}

func newSeedRefs(bp AppSpec, entities map[string]framework.EntityDeclaration) *seedRefs {
	return &seedRefs{entities: entities, hooks: bp.Hooks, blocks: map[string]AppSpecSeedEntity{}, columns: map[[2]string]*seedColumnRows{}}
}

// check refuses the relation values in seed that no row before them holds.
func (r *seedRefs) check(errs *schemaErrors, seed AppSpecSeedEntity) {
	if _, dup := r.blocks[seed.Entity]; dup {
		return
	}
	r.blocks[seed.Entity] = seed
	for i, row := range seed.Rows {
		for _, name := range slices.Sorted(maps.Keys(row)) {
			f, _ := appSpecSeedFieldKind(r.entities[seed.Entity], name)
			value, _ := row[name].(string)
			if value == "" || !strings.EqualFold(strings.TrimSpace(f.Type), "relation") {
				continue
			}
			if want := r.missing(f, value, seed.Entity, i+1); want != "" {
				errs.add(fmt.Errorf("app spec: seed row %d for entity %q sets %q to %q, but no row seeded before it is %s: the generated app would refuse the row and abort startup. Correct the value, or seed that row first", i+1, seed.Entity, name, value, want))
			}
		}
	}
}

// missing describes the row value names when no row before row n of entity from is it.
func (r *seedRefs) missing(f framework.FieldDeclaration, value, from string, n int) string {
	entity, isRef := appSpecSeedRefTarget(value)
	if !isRef {
		entity = strings.TrimSpace(f.To)
	}
	block, seeded := r.blocks[entity]
	if !seeded || r.hooked(entity) {
		return ""
	}
	var col string
	if isRef {
		col, value, _ = strings.Cut(value[len(entity)+2:], "=")
	} else if keys := AppSpecKeyColNames(r.entities[entity]); len(keys) == 1 {
		col = keys[0]
		n++ // a row may name itself
	} else {
		return ""
	}
	rows := r.column(block, col)
	want := fmt.Sprintf("a %s row with %s %q", entity, col, value)
	if target, _ := appSpecSeedFieldKind(r.entities[entity], col); isRef && target.Hidden {
		return want + ", since a reference finds no row by a hidden field"
	}
	at, held := rows.first[seedRefText(value)]
	if rows.open || held && (entity != from || at < n) {
		return ""
	}
	return want
}

// hooked reports whether app code may change entity's rows or add some.
func (r *seedRefs) hooked(entity string) bool {
	return slices.ContainsFunc(r.hooks, func(h AppSpecHook) bool { return h.Entity == entity || h.When == "after_create" })
}

func (r *seedRefs) column(seed AppSpecSeedEntity, col string) *seedColumnRows {
	at := [2]string{seed.Entity, col}
	if rows := r.columns[at]; rows != nil {
		return rows
	}
	decl := r.entities[seed.Entity]
	f, declared := appSpecSeedFieldKind(decl, col)
	rows := &seedColumnRows{first: map[string]int{}, open: !seedRefComparable(f) || !declared && appSpecEntityHasSystemColumn(decl, col) || seed.Count > seedCheckedRows}
	r.columns[at] = rows
	if rows.open || !declared {
		return rows
	}
	f = withStoredDefault(decl, f)
	for i, row := range slices.Concat(seed.Rows, AppSpecGenerateSeedRows(decl, seed.Count, seed.Weights)) {
		rows.add(decl, f, row, i+1)
	}
	return rows
}

func (c *seedColumnRows) add(decl framework.EntityDeclaration, f framework.FieldDeclaration, row map[string]any, n int) {
	v, set := seedStored(decl, f, row)
	if !set {
		c.open = c.open || !strings.EqualFold(strings.TrimSpace(f.Type), "uuid")
		return
	}
	text := seedRefText(v)
	if _, held := c.first[text]; !held {
		c.first[text] = n
	}
}

// seedRefComparable reports whether the spec's spelling of a value of f is the stored one but for case and number form.
func seedRefComparable(f framework.FieldDeclaration) bool {
	switch strings.ToLower(strings.TrimSpace(f.Type)) {
	case "enum", "uuid", "float", "number", "decimal":
		return true
	}
	return appSpecTextType(f.Type) || appSpecIntType(f.Type)
}

func seedRefText(v any) string {
	s := strings.ToLower(strings.TrimSpace(fmt.Sprint(v)))
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		return strconv.FormatFloat(n, 'g', -1, 64)
	}
	return s
}
