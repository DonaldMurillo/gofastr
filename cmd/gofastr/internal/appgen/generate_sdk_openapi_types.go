package appgen

import (
	"fmt"
	"go/token"
	"slices"
	"sort"
	"strings"
)

type oaType struct {
	// Kind is string, integer, number, boolean, array, map, struct or raw
	// (any JSON value, kept as written).
	Kind         string
	Elem         *oaType
	ElemNullable bool
	Name         string
}

type oaField struct {
	Wire, Go           string
	Type               *oaType
	Required, Nullable bool
	Description        string
}

type oaStruct struct {
	Name       string
	Fields     []oaField
	Additional bool
}

type oaTypeSet struct {
	root        map[string]any
	structs     map[string]*oaStruct
	order       []string
	byRef       map[string]string
	refNullable map[string]bool
	owner       map[string]string
	inline      map[string]bool
	inlineTypes map[string]oaInlineType
}

type oaInlineType struct {
	t        *oaType
	nullable bool
}

var oaMaxStructs = 5000

func (ts *oaTypeSet) singleAllOf(schema map[string]any, hint string) (t *oaType, nullable, ok bool, err error) {
	raw, present := schema["allOf"]
	if !present {
		return nil, false, false, nil
	}
	members, isList := raw.([]any)
	if !isList {
		return nil, false, true, fmt.Errorf("allOf: want a list, got %T", raw)
	}
	if len(members) != 1 {
		return nil, false, false, nil
	}
	member, isMap := members[0].(map[string]any)
	if !isMap {
		return nil, false, false, nil
	}
	for _, k := range []string{"properties", "additionalProperties", "items", "oneOf", "anyOf"} {
		if _, has := schema[k]; has {
			return nil, false, false, nil
		}
	}
	t, n, err := ts.typeOf(member, hint)
	return t, n || oaNullable(schema), true, err
}

var oaReservedTypes = []string{
	"APIError", "APIPrefix", "ApiError", "Array", "ArrayBuffer", "ArrayBufferView",
	"Blob", "Client", "NewClient", "Promise", "Record",
}

func newOATypeSet(root map[string]any) *oaTypeSet {
	ts := &oaTypeSet{root: root, structs: map[string]*oaStruct{}, byRef: map[string]string{}, refNullable: map[string]bool{}, owner: map[string]string{}, inline: map[string]bool{}, inlineTypes: map[string]oaInlineType{}}
	for _, n := range oaReservedTypes {
		ts.owner[n] = "the SDK itself"
	}
	return ts
}

func (ts *oaTypeSet) claim(name, owner string) error {
	if !token.IsIdentifier(name) {
		return fmt.Errorf("%s derives the type name %q, which is not a Go identifier", owner, name)
	}
	if prev, taken := ts.owner[name]; taken {
		return fmt.Errorf("%s derives the type name %s, already declared by %s; rename one in the document (no auto-renaming)", owner, name, prev)
	}
	ts.owner[name] = owner
	return nil
}

var oaRaw = &oaType{Kind: "raw"}

func (ts *oaTypeSet) typeOf(schema map[string]any, hint string) (t *oaType, nullable bool, err error) {
	if schema == nil {
		return oaRaw, false, nil
	}
	if raw, isRef := schema["$ref"]; isRef {
		return ts.typeOfRef(schema, raw, hint)
	}
	if t, nullable, ok, err := ts.singleAllOf(schema, hint); ok {
		return t, nullable, err
	}
	if t, nullable, handled, err := ts.typeOfUnion(schema, hint); handled {
		return t, nullable, err
	}
	s, err := oaResolve(ts.root, schema)
	if err != nil {
		return nil, false, err
	}
	nullable = oaNullable(s)
	typ, ok := oaSchemaTypeName(s)
	if !ok {
		return oaRaw, nullable, nil
	}
	switch typ {
	case "string", "integer", "number", "boolean":
		return &oaType{Kind: typ}, nullable, nil
	case "array":
		return ts.typeOfArray(s, hint, nullable)
	case "object", "":
		return ts.typeOfObject(s, typ, hint, nullable)
	}
	return oaRaw, nullable, nil
}

func (ts *oaTypeSet) typeOfRef(schema map[string]any, raw any, hint string) (*oaType, bool, error) {
	ref, ok := raw.(string)
	if !ok {
		return nil, false, fmt.Errorf("$ref: want a string, got %T", raw)
	}
	if name, seen := ts.byRef[ref]; seen {
		return &oaType{Kind: "struct", Name: name}, ts.refNullable[ref], nil
	}
	resolved, err := oaResolve(ts.root, schema)
	if err != nil {
		return nil, false, err
	}
	if t, nullable, ok, err := ts.registerRefStruct(ref, resolved); ok || err != nil {
		return t, nullable, err
	}
	if cached, typed := ts.inlineTypes[ref]; typed {
		return cached.t, cached.nullable, nil
	}
	if ts.inline[ref] {
		return oaRaw, false, nil
	}
	if comp, ok := strings.CutPrefix(ref, "#/components/schemas/"); ok && oaValidIdent(oaGoName(comp)) {
		hint = oaGoName(comp)
	}
	ts.inline[ref] = true
	t, nullable, err := ts.typeOf(resolved, hint)
	delete(ts.inline, ref)
	if err == nil {
		ts.inlineTypes[ref] = oaInlineType{t, nullable}
	}
	return t, nullable, err
}

func (ts *oaTypeSet) registerRefStruct(ref string, resolved map[string]any) (*oaType, bool, bool, error) {
	comp, ok := strings.CutPrefix(ref, "#/components/schemas/")
	if !ok || !oaStructShaped(resolved) {
		return nil, false, false, nil
	}
	name := oaGoName(comp)
	if !oaValidIdent(name) || !oaFieldsNameable(resolved) {
		return nil, false, false, nil
	}
	if err := ts.claim(name, fmt.Sprintf("component schema %q", comp)); err != nil {
		return nil, false, false, err
	}
	ts.byRef[ref] = name
	ts.refNullable[ref] = oaNullable(resolved)
	if err := ts.addStruct(name, resolved); err != nil {
		return nil, false, false, err
	}
	return &oaType{Kind: "struct", Name: name}, oaNullable(resolved), true, nil
}

func (ts *oaTypeSet) typeOfUnion(schema map[string]any, hint string) (*oaType, bool, bool, error) {
	for _, union := range []string{"oneOf", "anyOf"} {
		raw, present := schema[union]
		if !present {
			continue
		}
		branches, isList := raw.([]any)
		if !isList {
			return nil, false, true, fmt.Errorf("%s: want a list, got %T", union, raw)
		}
		var nullable bool
		var nonNull []map[string]any
		for _, b := range branches {
			member, _ := b.(map[string]any)
			if member["type"] == "null" {
				nullable = true
				continue
			}
			nonNull = append(nonNull, member)
		}
		if len(nonNull) != 1 {
			return oaRaw, nullable, true, nil
		}
		t, n, err := ts.typeOf(nonNull[0], hint)
		return t, nullable || n, true, err
	}
	return nil, false, false, nil
}

func (ts *oaTypeSet) typeOfArray(s map[string]any, hint string, nullable bool) (*oaType, bool, error) {
	items, _ := s["items"].(map[string]any)
	if items == nil {
		return &oaType{Kind: "array", Elem: oaRaw}, nullable, nil
	}
	elem, elemNullable, err := ts.typeOf(items, hint+"Item")
	if err != nil {
		return nil, false, err
	}
	return &oaType{Kind: "array", Elem: elem, ElemNullable: elemNullable}, nullable, nil
}

func (ts *oaTypeSet) typeOfObject(s map[string]any, typ, hint string, nullable bool) (*oaType, bool, error) {
	if oaStructShaped(s) {
		if !oaFieldsNameable(s) {
			return oaRaw, nullable, nil
		}
		if err := ts.claim(hint, "an inline object schema"); err != nil {
			return nil, false, err
		}
		if err := ts.addStruct(hint, s); err != nil {
			return nil, false, err
		}
		return &oaType{Kind: "struct", Name: hint}, nullable, nil
	}
	if rawAP, hasAP := s["additionalProperties"]; hasAP {
		if ap, isSchema := rawAP.(map[string]any); isSchema && len(ap) > 0 {
			elem, elemNullable, err := ts.typeOf(ap, hint+"Value")
			if err != nil {
				return nil, false, err
			}
			return &oaType{Kind: "map", Elem: elem, ElemNullable: elemNullable}, nullable, nil
		}
	}
	if typ == "object" {
		return &oaType{Kind: "map", Elem: oaRaw}, nullable, nil
	}
	return oaRaw, nullable, nil
}

func oaStructShaped(s map[string]any) bool {
	props, _ := s["properties"].(map[string]any)
	return len(props) > 0
}

func oaNullable(s map[string]any) bool {
	if s["nullable"] == true {
		return true
	}
	list, _ := s["type"].([]any)
	return slices.Contains(list, any("null"))
}

func oaFieldsNameable(s map[string]any) bool {
	props, _ := s["properties"].(map[string]any)
	seen := map[string]bool{}
	for wire := range props {
		g := oaGoName(wire)
		if !oaValidIdent(g) || seen[g] {
			return false
		}
		seen[g] = true
	}
	return true
}

func (ts *oaTypeSet) addStruct(name string, s map[string]any) error {
	if len(ts.structs) >= oaMaxStructs {
		return fmt.Errorf("the document derives more than %d types; the SDK refuses it rather than generate a package that size", oaMaxStructs)
	}
	props, _ := s["properties"].(map[string]any)
	required := map[string]bool{}
	if rq, ok := s["required"].([]any); ok {
		for _, r := range rq {
			if rs, ok := r.(string); ok {
				required[rs] = true
			}
		}
	}
	st := &oaStruct{Name: name, Additional: oaAllowsAdditionalProperties(s)}
	ts.structs[name] = st
	ts.order = append(ts.order, name)
	wires := make([]string, 0, len(props))
	for w := range props {
		wires = append(wires, w)
	}
	sort.Strings(wires)
	for _, wire := range wires {
		ps, _ := props[wire].(map[string]any)
		g := oaGoName(wire)
		ft, nullable, err := ts.typeOf(ps, name+g)
		if err != nil {
			return fmt.Errorf("property %q of %s: %w", wire, name, err)
		}
		desc, _ := ps["description"].(string)
		st.Fields = append(st.Fields, oaField{Wire: wire, Go: g, Type: ft, Required: required[wire], Nullable: nullable, Description: desc})
	}
	return nil
}

func (t *oaType) goExpr() string {
	switch t.Kind {
	case "string":
		return "string"
	case "integer":
		return "int64"
	case "number":
		return "float64"
	case "boolean":
		return "bool"
	case "array", "map":
		elem := t.Elem.goExpr()
		if t.ElemNullable && t.Elem.goPointer() {
			elem = "*" + elem
		}
		if t.Kind == "array" {
			return "[]" + elem
		}
		return "map[string]" + elem
	case "struct":
		return t.Name
	}
	return "json.RawMessage"
}

func (t *oaType) goPointer() bool {
	switch t.Kind {
	case "string", "integer", "number", "boolean", "struct":
		return true
	}
	return false
}

func (t *oaType) usesRaw() bool {
	switch t.Kind {
	case "array", "map":
		return t.Elem.usesRaw()
	case "string", "integer", "number", "boolean", "struct":
		return false
	}
	return true
}

func (t *oaType) tsExpr() string {
	switch t.Kind {
	case "string":
		return "string"
	case "integer":
		return "number | string"
	case "number":
		return "number"
	case "boolean":
		return "boolean"
	case "array", "map":
		elem := t.Elem.tsExpr()
		if t.ElemNullable && elem != "unknown" {
			elem += " | null"
		}
		if t.Kind == "array" {
			return "Array<" + elem + ">"
		}
		return "Record<string, " + elem + ">"
	case "struct":
		return t.Name
	}
	return "unknown"
}

func (ts *oaTypeSet) goRecursiveCodecs() map[string]bool {
	recursive := make(map[string]bool)
	for _, name := range ts.order {
		st := ts.structs[name]
		if !st.Additional {
			continue
		}
		seen := make(map[string]bool)
		var reaches func(*oaType) bool
		reaches = func(t *oaType) bool {
			switch t.Kind {
			case "map", "array":
				return reaches(t.Elem)
			case "struct":
				if t.Name == name {
					return true
				}
				if seen[t.Name] {
					return false
				}
				seen[t.Name] = true
				nested := ts.structs[t.Name]
				return slices.ContainsFunc(nested.Fields, func(f oaField) bool { return reaches(f.Type) })
			default:
				return false
			}
		}
		if slices.ContainsFunc(st.Fields, func(f oaField) bool { return reaches(f.Type) }) {
			recursive[name] = true
		}
	}
	return recursive
}

func (ts *oaTypeSet) renderGo(sb *strings.Builder, recursive map[string]bool) {
	hasExtras := false
	for _, name := range ts.order {
		st := ts.structs[name]
		if !token.IsIdentifier(name) {
			continue
		}
		fmt.Fprintf(sb, "\n// %s is the schema %s.\ntype %s struct {\n", name, name, name)
		for _, f := range st.Fields {
			if d := oaCommentText(f.Description); d != "" {
				fmt.Fprintf(sb, "\t// %s\n", d)
			}
			typ := f.Type.goExpr()
			if (!f.Required || f.Nullable) && f.Type.goPointer() || f.Type.Kind == "struct" {
				typ = "*" + typ
			}
			tag := f.Wire
			if !f.Required {
				tag += ",omitempty"
			}
			fmt.Fprintf(sb, "\t%s %s `json:%q`\n", f.Go, typ, tag)
		}
		if st.Additional {
			hasExtras = true
			sb.WriteString("\t// AdditionalProperties holds JSON properties not declared by the schema.\n\tAdditionalProperties map[string]json.RawMessage `json:\"-\"`\n}\n")
			st.renderGoObjectCodec(sb, recursive[name])
		} else {
			sb.WriteString("}\n")
		}
	}
	if hasExtras {
		sb.WriteString(oaGoAdditionalPropertyCodecs)
	}
	if len(recursive) > 0 {
		sb.WriteString(oaGoJSONCycleGuard)
	}
}

func (st *oaStruct) renderGoObjectCodec(sb *strings.Builder, recursive bool) {
	wires := make([]string, 0, len(st.Fields))
	for _, f := range st.Fields {
		wires = append(wires, fmt.Sprintf("%q", f.Wire))
	}
	fmt.Fprintf(sb, "\nfunc (v %s) MarshalJSON() ([]byte, error) {\n", st.Name)
	if recursive {
		sb.WriteString(`	value := reflect.ValueOf(v)
	if openAPIJSONHasCycle(value, make(map[openAPIJSONVisit]bool)) {
		return nil, &json.UnsupportedValueError{Value: value, Str: "encountered a cycle via " + value.Type().String()}
	}
`)
	}
	fmt.Fprintf(sb, `
	type plain %[1]s
	data, err := json.Marshal(plain(v))
	if err != nil || len(v.AdditionalProperties) == 0 {
		return data, err
	}
	return openAPIAppendExtras(data, v.AdditionalProperties, %[2]s)
}

func (v *%[1]s) UnmarshalJSON(data []byte) error {
	return openAPIDecodeObject(data, &v.AdditionalProperties, map[string]any{
`, st.Name, strings.Join(wires, ", "))
	for _, f := range st.Fields {
		fmt.Fprintf(sb, "\t\t%q: &v.%s,\n", f.Wire, f.Go)
	}
	sb.WriteString("\t})\n}\n")
}

const oaGoAdditionalPropertyCodecs = `
func openAPIAppendExtras(data []byte, extras map[string]json.RawMessage, declared ...string) ([]byte, error) {
	for _, key := range declared {
		if _, exists := extras[key]; exists {
			extras = maps.Clone(extras)
			for _, key := range declared {
				delete(extras, key)
			}
			break
		}
	}
	if len(extras) == 0 {
		return data, nil
	}
	additional, err := json.Marshal(extras)
	if err != nil || len(data) == 2 {
		return additional, err
	}
	return append(append(data[:len(data)-1], ','), additional[1:]...), nil
}

func openAPIDecodeObject(data []byte, extras *map[string]json.RawMessage, declared map[string]any) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for key, raw := range fields {
		if field, ok := declared[key]; ok {
			if err := json.Unmarshal(raw, field); err != nil {
				return err
			}
			delete(fields, key)
		}
	}
	if len(fields) != 0 {
		if *extras == nil {
			*extras = fields
		} else {
			maps.Copy(*extras, fields)
		}
	}
	return nil
}
`

const oaGoJSONCycleGuard = `
type openAPIJSONVisit struct {
	typ reflect.Type
	ptr uintptr
	length int
}

func openAPIJSONHasCycle(v reflect.Value, path map[openAPIJSONVisit]bool) bool {
	kind := v.Kind()
	switch kind {
	case reflect.Ptr, reflect.Map, reflect.Slice:
		if v.IsNil() || kind == reflect.Slice && v.Type().Elem().Kind() == reflect.Uint8 {
			return false
		}
		visit := openAPIJSONVisit{typ: v.Type(), ptr: v.Pointer()}
		if kind == reflect.Slice {
			visit.length = v.Len()
		}
		if path[visit] {
			return true
		}
		path[visit] = true
		defer delete(path, visit)
	}
	switch kind {
	case reflect.Ptr:
		return openAPIJSONHasCycle(v.Elem(), path)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).Tag.Get("json") != "-" && openAPIJSONHasCycle(v.Field(i), path) {
				return true
			}
		}
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			if openAPIJSONHasCycle(iter.Value(), path) {
				return true
			}
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			if openAPIJSONHasCycle(v.Index(i), path) {
				return true
			}
		}
	}
	return false
}

`

func (ts *oaTypeSet) renderTS(sb *strings.Builder) {
	for _, name := range ts.order {
		st := ts.structs[name]
		if !token.IsIdentifier(name) {
			continue
		}
		fmt.Fprintf(sb, "export interface %s {\n", name)
		for _, f := range st.Fields {
			if d := oaCommentText(f.Description); d != "" {
				fmt.Fprintf(sb, "  /** %s */\n", sdkCommentSafe(d))
			}
			opt := ""
			if !f.Required {
				opt = "?"
			}
			typ := f.Type.tsExpr()
			if f.Nullable {
				typ += " | null"
			}
			fmt.Fprintf(sb, "  %s%s: %s;\n", jsQuote(f.Wire), opt, typ)
		}
		sb.WriteString("}\n\n")
	}
}

func oaCommentText(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' || r == 0x7f || r >= 0x80 && r <= 0x9f {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}
