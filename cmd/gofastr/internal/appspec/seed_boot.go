package appspec

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/file"
)

const seedCheckedRows = 100_000

func appSpecHasBeforeCreate(hooks []AppSpecHook, entity string) bool {
	return slices.ContainsFunc(hooks, func(h AppSpecHook) bool { return h.Entity == entity && h.When == "before_create" })
}

// validateSeedOwner refuses a seed of owned rows in a spec that creates no admin to own them.
func validateSeedOwner(errs *schemaErrors, bp AppSpec, decl framework.EntityDeclaration) {
	owner := EntityDeclarationScope(decl).OwnerField
	if owner == "" || bp.appless {
		return
	}
	var missing []string
	if !bp.App.Auth.Enabled {
		missing = append(missing, "app.auth.enabled")
	}
	if bp.App.Admin.SeedEmail == "" {
		missing = append(missing, "app.admin.seed_email")
	}
	if bp.App.Admin.SeedPassword == "" {
		missing = append(missing, "app.admin.seed_password")
	}
	if len(missing) > 0 {
		errs.add(fmt.Errorf("app spec: seed for entity %q has no user to own its rows (owner_field %q): the generated app seeds them as the admin it creates, and without one the first start aborts. Set %s, or leave the entity out of seed", decl.Name, owner, strings.Join(missing, ", ")))
	}
}

func validateSeedBoots(errs *schemaErrors, bp AppSpec, decl framework.EntityDeclaration, seed AppSpecSeedEntity) {
	fields, err := AppSpecEntityFields(decl)
	if err != nil || appSpecHasBeforeCreate(bp.Hooks, decl.Name) {
		return
	}
	driver, err := bp.App.DatabaseDriver()
	sqlite := err == nil && !bp.appless && !strings.HasPrefix(driver, "postgres")
	c := &seedBootCheck{decl: decl, fields: fields, keys: AppSpecKeyColNames(decl), uniques: newSeedUniques(decl), sqlite: sqlite}
	for i, row := range seed.Rows {
		c.writtenRow(errs, i+1, row)
	}
	c.generatedRows(errs, seed)
}

type seedBootCheck struct {
	decl    framework.EntityDeclaration
	fields  []schema.Field
	keys    []string
	uniques []*seedUnique
	sqlite  bool
}

func (c *seedBootCheck) writtenRow(errs *schemaErrors, n int, row map[string]any) {
	for _, f := range c.missing(row) {
		way := "Set it on the row, or give the field a default"
		if f.Hidden || f.ReadOnly {
			way = "A seed cannot set a hidden or read-only field, so give it a default"
		}
		errs.add(fmt.Errorf("app spec: seed row %d for entity %q stores no value in the required field %q: the generated app would refuse the row and abort startup. %s", n, c.decl.Name, f.Name, way))
	}
	for _, f := range c.fields {
		if why := c.refusal(f, row[f.Name]); why != "" {
			errs.add(fmt.Errorf("app spec: seed row %d for entity %q sets %q to %q: %s", n, c.decl.Name, f.Name, fmt.Sprint(row[f.Name]), why))
		}
	}
	for _, u := range c.uniques {
		if held, ok := u.take(row, n); !ok {
			errs.add(fmt.Errorf("app spec: seed rows %d and %d for entity %q hold the same %s, which is unique: the second insert would abort startup", held, n, c.decl.Name, u.names()))
		}
	}
}

func (c *seedBootCheck) refusal(f schema.Field, v any) string {
	if f.Type == schema.Decimal {
		return c.decimalRefusal(f, v)
	}
	address, isText := v.(string)
	switch {
	case !isText || address == "" || f.Type != schema.Image && f.Type != schema.File:
		return ""
	case !file.IsExternalURL(address):
		return "a seed uploads nothing, so the generated app would refuse the row and abort startup. Use an http or https URL"
	case !urlsafe.Media(address):
		return "the generated app would refuse the address as unsafe and abort startup. Use one without \"..\" or a backslash"
	default:
		return ""
	}
}

func (c *seedBootCheck) decimalRefusal(f schema.Field, v any) string {
	number := AppSpecDecimalLiteral(v)
	if !c.sqlite || v == nil || schema.Validate(f, number) != nil {
		return ""
	}
	if violation, refused := schema.SQLiteDecimalRefusal(f.RawType, number); refused {
		return "the generated app would refuse the row and abort startup, because a decimal on SQLite " + violation.Error()
	}
	return ""
}

// needs reports whether a create without a value in f fails. SQLite numbers a lone integer key itself.
func (c *seedBootCheck) needs(f schema.Field) bool {
	if f.AutoGenerate != schema.AutoNone || f.Name == EntityDeclarationScope(c.decl).OwnerField {
		return false
	}
	return f.Required || slices.Contains(c.keys, f.Name) && (len(c.keys) > 1 || f.Type != schema.Int)
}

// missing lists the needed fields row stores nothing in; a null counts as nothing even where the field has a default.
func (c *seedBootCheck) missing(row map[string]any) []schema.Field {
	var out []schema.Field
	for _, f := range c.fields {
		v, set := row[f.Name]
		if c.needs(f) && (set && v == nil || f.Default == nil && (!set || f.Hidden || f.ReadOnly)) {
			out = append(out, f)
		}
	}
	return out
}

func (c *seedBootCheck) generatedRows(errs *schemaErrors, seed AppSpecSeedEntity) {
	refused := map[string]bool{}
	for i, row := range AppSpecGenerateSeedRows(c.decl, min(seed.Count, seedCheckedRows), seed.Weights) {
		c.generatedRow(func(col, format string, args ...any) {
			if !refused[col] {
				refused[col] = true
				errs.add(fmt.Errorf("app spec: seed count %d for entity %q "+format+", so startup aborts. Seed explicit rows instead", append([]any{seed.Count, c.decl.Name}, args...)...))
			}
		}, len(seed.Rows)+i+1, i+1, row)
	}
}

func (c *seedBootCheck) generatedRow(refuse func(col, format string, args ...any), n, i int, row map[string]any) {
	for _, f := range c.missing(row) {
		if f.Type != schema.Relation && !slices.Contains(c.keys, f.Name) {
			refuse(f.Name, "generates no value for the required field %q, which has no default", f.Name)
		}
	}
	for _, f := range c.decl.Fields {
		if v, ok := row[f.Name]; ok && !slices.Contains(c.keys, f.Name) {
			if why := seedConstraintRejection(f, v); why != "" {
				refuse(f.Name, "gives the required field %q the value %v on row %d, which the app refuses (%s)", f.Name, v, i, why)
			}
		}
	}
	for _, u := range c.uniques {
		if held, ok := u.take(row, n); !ok && !u.key {
			refuse(u.names(), "has no unused value left for %s on row %d: it repeats row %d, and the column is unique", u.names(), i, held)
		}
	}
}

// withStoredDefault gives f the default the app registers it with: a state field's is its first initial value.
func withStoredDefault(decl framework.EntityDeclaration, f framework.FieldDeclaration) framework.FieldDeclaration {
	fields, err := AppSpecEntityFields(decl)
	if i := slices.IndexFunc(fields, func(x schema.Field) bool { return x.Name == f.Name }); err == nil && i >= 0 {
		f.Default = fields[i].Default
	}
	return f
}

// seedStored returns the value a create stores in f for row, and whether there is one.
// It skips a field the server fills and a hidden or read-only one, but a seed may set a state field and its stamps.
func seedStored(decl framework.EntityDeclaration, f framework.FieldDeclaration, row map[string]any) (any, bool) {
	if FieldAutoGenerated(f) {
		return nil, false
	}
	st := decl.States
	stateful := st != nil && !st.Advisory && slices.Contains(st.Guarded(), f.Name)
	if v, set := row[f.Name]; set && (stateful || !f.Hidden && !f.ReadOnly) {
		return v, true
	}
	return f.Default, f.Default != nil
}

type seedUnique struct {
	decl framework.EntityDeclaration
	cols []framework.FieldDeclaration
	key  bool
	rows map[string]int
}

func newSeedUniques(decl framework.EntityDeclaration) []*seedUnique {
	var out []*seedUnique
	for i, names := range seedUniqueSets(decl) {
		u := &seedUnique{decl: decl, key: i == 0, rows: map[string]int{}}
		for _, f := range decl.Fields {
			if slices.Contains(names, f.Name) && !FieldAutoGenerated(f) {
				u.cols = append(u.cols, withStoredDefault(decl, f))
			}
		}
		if len(names) > 0 && len(u.cols) == len(names) {
			out = append(out, u)
		}
	}
	return out
}

// seedUniqueSets lists the key's columns, then those of each unique field and index.
func seedUniqueSets(decl framework.EntityDeclaration) [][]string {
	sets := [][]string{AppSpecKeyColNames(decl)}
	for _, f := range decl.Fields {
		if f.Unique && !slices.Equal(sets[0], []string{f.Name}) {
			sets = append(sets, []string{f.Name})
		}
	}
	for _, idx := range decl.Indices {
		if idx.Unique {
			sets = append(sets, idx.Columns)
		}
	}
	return sets
}

func (u *seedUnique) names() string {
	names := make([]string, len(u.cols))
	for i, f := range u.cols {
		names[i] = strconv.Quote(f.Name)
	}
	return strings.Join(names, " and ")
}

// take records row n's values and returns the row that already holds them; a row with a NULL among them repeats nothing.
func (u *seedUnique) take(row map[string]any, n int) (held int, ok bool) {
	parts := make([]string, len(u.cols))
	for i, f := range u.cols {
		v, _ := seedStored(u.decl, f, row)
		if f.Name == EntityDeclarationScope(u.decl).OwnerField {
			v = "the seeded admin"
		}
		if v == nil || v == "" && !appSpecTextType(f.Type) {
			return 0, true
		}
		parts[i] = strconv.Quote(seedKeyText(f, v))
	}
	key := strings.Join(parts, ", ")
	if held, taken := u.rows[key]; taken {
		return held, false
	}
	u.rows[key] = n
	return 0, true
}
