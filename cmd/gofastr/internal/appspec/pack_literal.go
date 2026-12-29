package appspec

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	fwentity "github.com/DonaldMurillo/gofastr/framework/entity"
)

// UnreadableError names the entity, or the other Subject, and the key pack could not read and where the value is.
// Needed marks a value the derived generators use, so they refuse it as pack does.
type UnreadableError struct {
	Entity, Key string
	Subject     string
	Pos         token.Pos
	Needed      bool
	Err         error
}

func (e *UnreadableError) Error() string {
	return fmt.Sprintf("%s: %v", cmp.Or(e.Subject, fmt.Sprintf("entity %q", e.Entity)), e.Err)
}
func (e *UnreadableError) Unwrap() error { return e.Err }

// Unreadable returns the UnreadableError for a setting at node that subject holds outside an entity.
func Unreadable(subject, key string, node ast.Node, why string) error {
	return &UnreadableError{Subject: subject, Key: key, Pos: node.Pos(), Err: fmt.Errorf("%s: %s", key, why)}
}

// CheckLiteral returns an UnreadableError when e, the value subject gives key, is set and does not read back as a T.
func CheckLiteral[T any](subject, key string, e ast.Expr) error {
	if e == nil {
		return nil
	}
	c := &literalCheck{key: key}
	c.value(key, reflect.TypeFor[T](), e)
	if len(c.found) == 0 {
		return nil
	}
	c.found[0].Subject = subject
	return c.found[0]
}

var (
	configType = reflect.TypeFor[framework.EntityConfig]()
	fieldType  = reflect.TypeFor[schema.Field]()
	accessType = reflect.TypeFor[framework.AccessControl]()
)

// packReportedKeys are the EntityConfig keys pack does not read; the check names the file that sets one.
var packReportedKeys = keySet(
	"Name", "Endpoints", "Unmanaged", "Seed", "SeedFS", "SeedPath", "LenientFilters", "AllowedFilterParams", "Renames",
)

type scalarRead struct {
	reads  func(ast.Expr) bool
	needed func(ast.Expr) bool
	only   string
}

var scalarReads = map[reflect.Type]scalarRead{
	reflect.TypeFor[bool]():   {reads: isBoolLit, only: "pack reads only the literal true or false here"},
	reflect.TypeFor[string](): {reads: isStringLit, only: "pack reads only a string literal here"},
	reflect.TypeFor[int]():    {reads: isIntLit, only: "pack reads only a whole-number literal here"},
	reflect.TypeFor[*bool]():  {reads: isBoolPtrCall, only: "pack reads only boolPtr(true|false) or new(true|false) here"},
	reflect.TypeFor[*float64](): {
		reads: func(e ast.Expr) bool { _, ok := astPtrCallFloat(e); return ok }, needed: always,
		only: "pack reads only new(n) or a one-argument helper such as floatPtr(n), with a literal number, here",
	},
	reflect.TypeFor[schema.FieldType](): {
		reads: constantIn(schemaTypeToYAML), needed: always, only: "pack reads only a schema type the app spec has a name for here",
	},
	reflect.TypeFor[schema.AutoGenerate](): {
		reads: constantIn(autoGenConstToYAML), needed: always, only: "pack reads only a schema.Auto constant the app spec has a name for here",
	},
	reflect.TypeFor[framework.OnDeleteAction](): {
		reads: constantIn(onDeleteConstMap), needed: always, only: "unsupported OnDelete action; pack reads only a framework.OnDelete constant here",
	},
	reflect.TypeFor[framework.RelationType](): {
		reads: func(e ast.Expr) bool { _, ok := relationTypeFromConstName(AstSelName(e)); return ok },
		only:  "pack reads only a framework.Rel constant here",
	},
}

func always(ast.Expr) bool { return true }

func isIdent(e ast.Expr) bool     { _, ok := e.(*ast.Ident); return ok }
func isNilIdent(e ast.Expr) bool  { id, ok := e.(*ast.Ident); return ok && id.Name == "nil" }
func isBoolLit(e ast.Expr) bool   { _, ok := AstAny(e).(bool); return ok }
func isIntLit(e ast.Expr) bool    { _, ok := AstInt(e); return ok }
func isStringLit(e ast.Expr) bool { l, ok := e.(*ast.BasicLit); return ok && l.Kind == token.STRING }

func isAnyLit(e ast.Expr) bool {
	switch AstAny(e).(type) {
	case bool, int64, float64:
		return true
	}
	return isStringLit(e)
}

func constantIn[T any](names map[string]T) func(ast.Expr) bool {
	return func(e ast.Expr) bool { _, ok := names[AstSelName(e)]; return ok }
}

func isBoolPtrCall(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 || !isIdent(call.Fun) {
		return false
	}
	helper := AstSelName(call.Fun)
	return (helper == "boolPtr" || helper == "new") && isBoolLit(call.Args[0])
}

// literalCheck collects the values of an app.Entity call pack would misread or drop.
type literalCheck struct {
	key   string
	found []*UnreadableError
}

// unreadableSetting returns a value of an app.Entity(name, config) call the readers would misread or drop, a needed one first.
func unreadableSetting(call *ast.CallExpr) error {
	c := &literalCheck{key: "name"}
	c.value("name", reflect.TypeFor[string](), call.Args[0])
	c.config(call.Args[1])
	if len(c.found) == 0 {
		return nil
	}
	first := c.found[max(0, slices.IndexFunc(c.found, func(e *UnreadableError) bool { return e.Needed }))]
	first.Entity = AstString(call.Args[0])
	return first
}

func (c *literalCheck) refuse(path string, at ast.Node, needed bool, why string) {
	c.found = append(c.found, &UnreadableError{
		Key: c.key, Pos: at.Pos(), Needed: needed, Err: fmt.Errorf("%s: %s", strings.TrimSuffix(path, ":"), why),
	})
}

func (c *literalCheck) config(e ast.Expr) {
	config, builders := unwrapBuilderCalls(e)
	for _, method := range slices.Sorted(maps.Keys(builders)) {
		c.key = "config"
		args := builders[method]
		if method != "WithTimestamps" || len(args) != 1 {
			c.refuse(c.key, e, false, "pack cannot read what the method "+method+" sets; write the value as a config field")
			continue
		}
		c.key = "Timestamps"
		c.value(method, reflect.TypeFor[bool](), args[0])
	}
	c.key = "config"
	c.fields(c.key, configType, config)
}

func (c *literalCheck) value(path string, t reflect.Type, e ast.Expr) {
	if isNilIdent(e) && slices.Contains([]reflect.Kind{reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface, reflect.Func}, t.Kind()) {
		return
	}
	if read, ok := scalarReads[t]; ok {
		if !read.reads(e) {
			c.refuse(path, e, read.needed != nil && read.needed(e), read.only+"; write the value inline")
		}
		return
	}
	switch t.Kind() {
	case reflect.Pointer:
		c.fields(path, t.Elem(), e)
	case reflect.Struct:
		c.fields(path, t, e)
	case reflect.Slice, reflect.Map:
		c.items(path, t.Elem(), e)
	case reflect.Interface:
		if _, ok := e.(*ast.CompositeLit); ok {
			c.items(path, t, e)
		} else if !isAnyLit(e) {
			c.refuse(path, e, false, "pack reads only a literal here; write the value inline")
		}
	default:
		c.refuse(path, e, false, "pack cannot read a "+t.String())
	}
}

func (c *literalCheck) fields(path string, t reflect.Type, e ast.Expr) {
	cl, ok := unwrapPtr(e).(*ast.CompositeLit)
	if !ok {
		c.refuse(path, e, false, "pack reads only an inline struct literal here; write the value inline")
		return
	}
	for _, el := range cl.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok && isIdent(kv.Key) {
			c.field(path, t, AstSelName(kv.Key), kv.Value)
		} else {
			c.refuse(path, el, false, "pack reads only keyed struct fields here; name each field")
		}
	}
}

func (c *literalCheck) field(path string, t reflect.Type, key string, e ast.Expr) {
	if t == configType {
		path, c.key = key, key
	} else if strings.HasSuffix(path, ":") {
		path += " " + key
	} else {
		path += "." + key
	}
	f, known := t.FieldByName(key)
	switch {
	case t == configType && packReportedKeys[key], t == accessType && astAccessPerm(e) == fwentity.Anyone:
	case t == fieldType && !packHeldFieldKeys[key]:
		if !packZeroLiteral(e) {
			c.refuse(path, e, true, "this schema.Field key has no app spec equivalent; pack would drop it")
		}
	case !known:
		c.refuse(path, e, false, t.String()+" has no field of this name, so pack cannot read it")
	default:
		c.value(path, f.Type, e)
	}
}

func (c *literalCheck) items(path string, elem reflect.Type, e ast.Expr) {
	cl, ok := e.(*ast.CompositeLit)
	if ok && cl.Type != nil {
		switch cl.Type.(type) {
		case *ast.ArrayType, *ast.MapType:
		default:
			ok = false
		}
	}
	if !ok {
		c.refuse(path, e, false, "pack reads only an inline slice or map literal here; write the value inline")
		return
	}
	for _, el := range cl.Elts {
		kv, keyed := el.(*ast.KeyValueExpr)
		switch {
		case !keyed:
			named := FieldVals(el)
			c.value(itemPath(path, cmp.Or(AstString(named["Name"]), AstString(named["Key"]))), elem, el)
		case isStringLit(kv.Key):
			c.value(itemPath(path, AstString(kv.Key)), elem, kv.Value)
		default:
			c.refuse(path, el, false, "pack reads only string literal keys here; write the key inline")
		}
	}
}

func itemPath(list, name string) string {
	if name != "" {
		return fmt.Sprintf("%s %q:", list, name)
	}
	return strings.TrimSuffix(list, ":") + ":"
}
