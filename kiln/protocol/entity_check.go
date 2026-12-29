package protocol

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"github.com/DonaldMurillo/gofastr/internal/casing"
	kilndb "github.com/DonaldMurillo/gofastr/kiln/db"
	"github.com/DonaldMurillo/gofastr/kiln/render"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

const nameForm = " holds ASCII letters, digits and _, and starts with a letter or _"

const tableNameForm = nameForm + ", and does not start with sqlite_"

// tableName reports whether SQLite takes name for a table or an index.
func tableName(name string) bool {
	n, err := kilndb.MainName(name)
	return err == nil && !strings.HasPrefix(asciicase.Lower(n), "sqlite_")
}

// entityInvalid words what the runtime would refuse in e, before the edit is applied.
func entityInvalid(e *world.Entity) Result {
	if r := fieldsInvalid(e.Name, e.Fields); !r.OK {
		return r
	}
	if r := namesInvalid(e); !r.OK {
		return r
	}
	if r := relationsInvalid(e); !r.OK {
		return r
	}
	cfg, err := render.EntityConfig(e)
	if err != nil {
		return internalFailure("read entity", err)
	}
	if r := columnClash(e.Name, cfg); !r.OK {
		return r
	}
	cols := columns{entity: e.Name, fields: cfg.WithSystemFields().Fields}
	for _, check := range []func(*world.Entity) Result{cols.foreignKeysInvalid, cols.searchInvalid, cols.cursorInvalid, cols.indicesInvalid} {
		if r := check(e); !r.OK {
			return r
		}
	}
	return Result{OK: true}
}

func fieldsInvalid(entityName string, fields []world.Field) Result {
	for _, f := range fields {
		if !query.IsSafeSingleIdent(f.Name) {
			return invalid("entity %q: field name %q cannot be a column name", entityName, f.Name).
				withHint("a field name" + nameForm)
		}
		if _, err := (entity.FieldDeclaration{Name: f.Name, Type: f.Type}).Field(); err != nil {
			return invalid("entity %q: field %q: %v", entityName, f.Name, err).
				withHint("field types: " + strings.Join(entity.FieldTypeNames(), ", "))
		}
		declared, err := (entity.FieldDeclaration{
			Name: f.Name, Type: f.Type, AutoGenerate: f.AutoGenerate, Default: f.Default,
			Min: f.Min, Max: f.Max, Pattern: f.Pattern, Values: f.Values, To: f.To, Many: f.Many,
		}).Field()
		if err != nil {
			return invalid("entity %q: field %q has the unknown auto_generate %q", entityName, f.Name, f.AutoGenerate).
				withHint("auto_generate takes uuid, timestamp or increment; leave it out for a field the client sends")
		}
		if name := unstorable(entityName, declared); name != "" {
			return invalid("entity %q: field %q holds files, which are kept in a folder named %q, and file storage refuses that name", entityName, f.Name, name).
				withHint("rename it: letters, digits, - and _, and none of the names Windows keeps, such as con; set table to keep the entity's table")
		}
		if what, hint := fieldProblem(declared); what != "" {
			return invalid("entity %q: field %q %s", entityName, f.Name, what).withHint(hint)
		}
	}
	return Result{OK: true}
}

func unstorable(entityName string, f schema.Field) string {
	if f.Type != schema.File && f.Type != schema.Image {
		return ""
	}
	for _, name := range []string{entityName, f.Name} {
		if upload.CheckKeySegment(name) != nil {
			return name
		}
	}
	return ""
}

func fieldProblem(f schema.Field) (what, hint string) {
	defines := func(name string, f schema.Field) bool {
		f.Name = name
		return entity.ValidateDefaults("probe", entity.EntityConfig{Fields: []schema.Field{f}}) == nil
	}
	if f.Type == schema.Enum && len(f.Values) == 0 {
		return "is an enum with no values", `list what it can hold in values, e.g. ["open", "done"]`
	}
	if f.Type == schema.Relation && f.To == "" {
		return "is a relation with no target", "name the entity it points at in to"
	}
	if _, err := regexp.Compile(f.Pattern); err != nil {
		return fmt.Sprintf("has the pattern %q, which is not a regular expression, so no value would fit it", f.Pattern),
			"write the pattern in Go's regexp syntax, which has no look-ahead and no back-references, or leave it out"
	}
	if !defines("probed", f) {
		return fmt.Sprintf("has the default %v, which the field itself would refuse", f.Default),
			"make the default a value of the field's type that fits its values, min, max and pattern, or leave it out"
	}
	if f.Default = nil; f.Name == "id" && !defines("id", f) {
		return "is the record's key, and its type cannot be one", "make id a uuid, a string or an int, or leave it out and the runtime adds a uuid"
	}
	return "", ""
}

func namesInvalid(e *world.Entity) Result {
	if !tableName(e.TableName()) {
		return invalid("entity %q: %q cannot be a table name", e.Name, e.TableName()).
			withHint("set table: a table name" + tableNameForm)
	}
	if e.OwnerField != "" && !query.IsSafeSingleIdent(e.OwnerField) {
		return invalid("entity %q: owner_field %q cannot be a column name", e.Name, e.OwnerField).
			withHint("a column name" + nameForm + ", e.g. user_id")
	}
	if e.CrossOwnerRead != "" && e.OwnerField == "" {
		return invalid("entity %q sets cross_owner_read, which lifts owner scoping, and has no owner_field", e.Name).
			withHint("set owner_field, e.g. user_id, or leave cross_owner_read out")
	}
	return Result{OK: true}
}

func relationsInvalid(e *world.Entity) Result {
	for _, r := range e.Relations {
		cfg, err := render.EntityConfig(&world.Entity{Name: e.Name, Relations: []world.Relation{r}})
		if err != nil {
			return invalid("entity %q: relation %q has the unknown type %q", e.Name, r.Name, r.Type).
				withHint("relation types: has_one, has_many, belongs_to, many_to_many")
		}
		if cfg.Relations[0].Entity == "" {
			return invalid("entity %q: relation %q names no entity", e.Name, r.Name).
				withHint("name the entity it points at in entity")
		}
		if cfg.Relations[0].Type != framework.RelManyToMany || r.Through == "" {
			continue
		}
		if !tableName(r.Through) || !query.IsSafeSingleIdent(r.LocalKey) || !query.IsSafeSingleIdent(r.ForeignKeyTarget) {
			return invalid("entity %q: relation %q needs a table name in through and column names in local_key and foreign_key_target", e.Name, r.Name).
				withHint("a name" + tableNameForm + "; local_key points at this entity and foreign_key_target at the other")
		}
	}
	return Result{OK: true}
}

// columnClash answers two fields with one JSON name, and a relation named like a plain field.
func columnClash(entityName string, cfg entity.EntityConfig) Result {
	fields := cfg.WithSystemFields().Fields
	for i, f := range fields {
		for _, earlier := range fields[:i] {
			if earlier.Name != f.Name && casing.ToCamel(earlier.Name) == casing.ToCamel(f.Name) {
				return conflict("entity %q: fields %q and %q are both %q in JSON", entityName, earlier.Name, f.Name, casing.ToCamel(f.Name)).
					withHint("rename or leave out one; the runtime adds id, created_at, updated_at and deleted_at itself")
			}
		}
		for _, r := range cfg.Relations {
			ownKey := r.Type == framework.RelManyToOne && slices.Equal(r.ForeignKey, []string{f.Name})
			if r.Name == f.Name && f.Type != schema.Relation && !ownKey {
				return conflict("entity %q: %q names both a field and a relation", entityName, f.Name).
					withHint("rename one of them")
			}
		}
	}
	return Result{OK: true}
}

// columns are the fields an entity's table has, the runtime's own included.
type columns struct {
	entity string
	fields []schema.Field
}

func (c columns) find(name string) *schema.Field {
	i := slices.IndexFunc(c.fields, func(f schema.Field) bool { return f.Name == name })
	if i < 0 {
		return nil
	}
	return &c.fields[i]
}

func (c columns) has(name string) bool {
	return slices.ContainsFunc(c.fields, func(f schema.Field) bool { return asciicase.EqualFold(f.Name, name) })
}

func (c columns) missing(where, name string) Result {
	var names []string
	for _, f := range c.fields {
		if !f.Hidden {
			names = append(names, f.Name)
		}
	}
	return invalid("entity %q: %s names %q, which is not one of its fields", c.entity, where, name).
		withHint("add that field first, or change " + where + " with update_entity; the fields are " + strings.Join(names, ", "))
}

func (c columns) foreignKeysInvalid(e *world.Entity) Result {
	cfg, err := render.EntityConfig(&world.Entity{Name: e.Name, Relations: e.Relations})
	if err != nil {
		return internalFailure("read relations", err)
	}
	for _, r := range cfg.Relations {
		if r.Type == framework.RelManyToOne && len(r.ForeignKey) == 1 && !c.has(r.ForeignKey[0]) {
			return c.missing(fmt.Sprintf("the foreign_key of relation %q", r.Name), r.ForeignKey[0])
		}
	}
	return Result{OK: true}
}

func (c columns) searchInvalid(e *world.Entity) Result {
	for _, name := range e.SearchFields {
		f := c.find(name)
		if f == nil {
			return c.missing("search_fields", name)
		}
		if f.Hidden || (f.Type != schema.String && f.Type != schema.Text) {
			return invalid("entity %q: search_fields names %q, which search cannot read", c.entity, name).
				withHint("search reads string and text fields that are not hidden")
		}
	}
	return Result{OK: true}
}

func (c columns) cursorInvalid(e *world.Entity) Result {
	where, names := "cursor_fields", e.CursorFields
	if len(names) == 0 && e.CursorField != "" {
		where, names = "cursor_field", []string{e.CursorField}
	}
	for i, name := range names {
		f := c.find(name)
		if f == nil {
			return c.missing(where, name)
		}
		if slices.Contains(names[:i], name) {
			return invalid("entity %q: cursor_fields names %q twice", c.entity, name).withHint("name each field once")
		}
		if f.Hidden || f.Type == schema.JSON || entity.CanHoldNull(*f, []string{"id"}) {
			return invalid("entity %q: %s names %q, which a list cannot be paged by", c.entity, where, name).
				withHint("page by a required field that is not hidden and not json, or by created_at or id")
		}
	}
	return Result{OK: true}
}

func (c columns) indicesInvalid(e *world.Entity) Result {
	for _, ix := range e.Indices {
		if ix.Name != "" && !tableName(ix.Name) {
			return invalid("entity %q: %q cannot be an index name", c.entity, ix.Name).
				withHint("an index name" + tableNameForm + "; leave it out and the runtime picks one")
		}
		if len(ix.Columns) == 0 {
			return invalid("entity %q: index %q names no columns", c.entity, ix.Name).
				withHint("list the fields it covers in columns, or leave the index out")
		}
		for i, col := range ix.Columns {
			if !c.has(col) {
				return c.missing("indices", col)
			}
			if slices.ContainsFunc(ix.Columns[:i], func(prev string) bool { return asciicase.EqualFold(prev, col) }) {
				return invalid("entity %q: index %q names %q twice", c.entity, ix.Name, col).
					withHint("name each field once; an index's field names are compared without case")
			}
		}
	}
	return Result{OK: true}
}
