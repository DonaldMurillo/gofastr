package handler

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"mime"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

// Bind fills dst, a non-nil pointer, from header, query and path tags,
// then the JSON body, each later present value replacing an earlier one.
// A tagged type with UnmarshalText binds through it; an empty value is
// absent unless the tag carries ",empty". A body that is not strict JSON
// is a 400, one over 1 MiB a 413.
func Bind(r *http.Request, dst any) error {
	if dst == nil {
		return errors.New("bind: nil destination")
	}

	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return errors.New("bind: destination must be a non-nil pointer")
	}

	rv = rv.Elem()
	st := derefType(rv.Type())
	if st.Kind() != reflect.Struct {
		hasBody := r.Body != nil && r.ContentLength != 0
		if hasBody || r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
			if IsJSONContentType(r.Header.Get("Content-Type")) {
				return bindBody(r, dst)
			}
		}
		return nil
	}

	if err := bindHeaders(r, rv, st); err != nil {
		return err
	}

	if err := bindQuery(r, rv, st); err != nil {
		return err
	}

	if err := bindPath(r, rv, st); err != nil {
		return err
	}

	hasBody := r.Body != nil && r.ContentLength != 0
	if hasBody || r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
		if IsJSONContentType(r.Header.Get("Content-Type")) {
			if err := bindBody(r, dst); err != nil {
				return err
			}
		}
	}

	return nil
}

// IsJSONContentType reports whether ct parses as application/json or a
// +json structured-syntax type.
func IsJSONContentType(ct string) bool {
	if ct == "" {
		return false
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	if mt == "application/json" {
		return true
	}
	return strings.HasSuffix(mt, "+json")
}

const maxBodyBytes = int(bodylimit.MaxJSONBodyBytes)

func bindBody(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	defer r.Body.Close()

	limited := http.MaxBytesReader(nil, r.Body, int64(maxBodyBytes))
	body, err := io.ReadAll(limited)
	if err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			return WrapError(http.StatusRequestEntityTooLarge, i18n.StatusPhrase(http.StatusRequestEntityTooLarge), err)
		}
		e := Fail(400, ReasonInvalidJSON, map[string]any{"detail": BodyReadDetail(err)})
		e.Err = err
		return e
	}
	if len(body) == 0 {
		return nil
	}
	if err := UnmarshalStrict(body, dst, UseNumber(), disallowUnknownFields(), bodySkipsSourceFields()); err != nil {
		return err
	}
	if err := jsonexact.Settle(dst); err != nil {
		return Fail(400, ReasonInvalidJSON, map[string]any{"detail": JSONErrorDetail(err)})
	}
	return nil
}

func validateBodyKeys(body []byte, dst any, skipSources bool) error {
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return nil
	}
	t := derefType(rv.Type().Elem())
	if t.Kind() == reflect.Struct {
		if err := checkTopLevelKeys(body, jsonFieldsOf(t).exact); err != nil {
			return err
		}
	}
	if !skipSources || !reachesOwned(t) {
		return nil
	}
	var tree any
	if err := jsonexact.Unmarshal(body, &tree); err != nil {
		return nil // the strict decoder reports malformed JSON
	}
	return checkOwnedKeys(tree, t)
}

// checkTopLevelKeys refuses a duplicate or unknown key of the body's
// top-level object; a body that is not an object is left to the decoder.
func checkTopLevelKeys(body []byte, allowed map[string]reflect.StructField) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	first, err := dec.Token()
	if err != nil {
		return nil
	}
	delim, ok := first.(json.Delim)
	if !ok || delim != '{' {
		return nil
	}

	seen := make(map[string]struct{}, len(allowed))
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil
		}
		key, ok := tok.(string)
		if !ok {
			return nil
		}
		if _, dup := seen[key]; dup {
			return Fail(400, ReasonJSONDuplicateKey, map[string]any{"key": strconv.Quote(key)})
		}
		seen[key] = struct{}{}
		if _, allowedKey := allowed[key]; !allowedKey {
			return Fail(400, ReasonJSONUnknownField, map[string]any{"key": strconv.Quote(key)})
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil
		}
	}
	return nil
}

var ownedReach sync.Map

// reachesOwned reports whether a body decoded into t can meet a field only
// a header, query or path tag owns.
func reachesOwned(t reflect.Type) bool {
	known, ok := ownedReach.Load(t)
	if !ok {
		known, _ = ownedReach.LoadOrStore(t, findsOwned(t, map[reflect.Type]bool{}))
	}
	return known.(bool)
}

func findsOwned(t reflect.Type, seen map[reflect.Type]bool) bool {
	t = derefType(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		return findsOwned(t.Elem(), seen)
	case reflect.Struct:
		for _, f := range jsonFieldsOf(t).exact {
			if sourceOwned(f) || findsOwned(f.Type, seen) {
				return true
			}
		}
	}
	return false
}

// checkOwnedKeys refuses, at any depth, a JSON key that names a field only
// a header, query or path tag owns. A key no field answers is left to the
// strict decoder.
func checkOwnedKeys(v any, t reflect.Type) error {
	t = derefType(t)
	switch v := v.(type) {
	case map[string]any:
		return checkOwnedObject(v, t)
	case []any:
		if t.Kind() != reflect.Slice && t.Kind() != reflect.Array {
			return nil
		}
		for _, elem := range v {
			if err := checkOwnedKeys(elem, t.Elem()); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkOwnedObject(obj map[string]any, t reflect.Type) error {
	for _, key := range slices.Sorted(maps.Keys(obj)) {
		target := t
		switch t.Kind() {
		case reflect.Map:
			target = t.Elem()
		case reflect.Struct:
			fits := jsonFieldsOf(t).fitting(key)
			if len(fits) == 0 {
				continue
			}
			if len(fits) > 1 || sourceOwned(fits[0]) {
				return Fail(400, ReasonJSONUnknownField, map[string]any{"key": strconv.Quote(key)})
			}
			target = fits[0].Type
		default:
			return nil
		}
		if err := checkOwnedKeys(obj[key], target); err != nil {
			return err
		}
	}
	return nil
}

// sourceOwned reports whether only a header, query or path tag names f:
// a field with no json tag is that source's alone.
func sourceOwned(f reflect.StructField) bool {
	if f.Tag.Get("json") != "" {
		return false
	}
	for _, key := range []string{"header", "query", "path"} {
		if tag := f.Tag.Get(key); tag != "" && tag != "-" {
			return true
		}
	}
	return false
}

// jsonFields is the fields encoding/json can write in a struct, by JSON name
// and by folded name.
type jsonFields struct {
	exact  map[string]reflect.StructField
	folded map[string][]reflect.StructField
}

var jsonFieldCache sync.Map

func jsonFieldsOf(t reflect.Type) jsonFields {
	known, ok := jsonFieldCache.Load(t)
	if !ok {
		known, _ = jsonFieldCache.LoadOrStore(t, newJSONFields(t))
	}
	return known.(jsonFields)
}

func newJSONFields(t reflect.Type) jsonFields {
	out := jsonFields{exact: map[string]reflect.StructField{}, folded: map[string][]reflect.StructField{}}
	all := appendJSONFields(nil, t, nil, nil)
	for _, f := range all {
		if slices.ContainsFunc(all, func(g reflect.StructField) bool { return hidesField(g, f) }) {
			continue
		}
		name := jsonName(f)
		out.exact[name] = f
		out.folded[FoldJSONKey(name)] = append(out.folded[FoldJSONKey(name)], f)
	}
	return out
}

// fitting is the field with key as its exact name, else each whose name
// differs only by case: Go's two JSON decoders pick another one of several.
func (fs jsonFields) fitting(key string) []reflect.StructField {
	if f, ok := fs.exact[key]; ok {
		return []reflect.StructField{f}
	}
	return fs.folded[FoldJSONKey(key)]
}

// appendJSONFields appends t's JSON-visible fields, a field's Index leading
// to it from the outermost struct. A struct embedded, or tagged ",embed", with
// no json name promotes its own.
func appendJSONFields(out []reflect.StructField, t reflect.Type, prefix []int, within []reflect.Type) []reflect.StructField {
	if slices.Contains(within, t) {
		return out
	}
	within = append(slices.Clip(within), t)
	for f := range t.Fields() {
		if f.Tag.Get("json") == "-" {
			continue
		}
		f.Index = append(slices.Clone(prefix), f.Index...)
		ft := derefType(f.Type)
		promotes := !jsonNamed(f) && ft.Kind() == reflect.Struct
		if promotes && (f.Anonymous || slices.Contains(strings.Split(f.Tag.Get("json"), ","), "embed")) {
			out = appendJSONFields(out, ft, f.Index, within)
		}
		if f.IsExported() && !(f.Anonymous && promotes) {
			out = append(out, f)
		}
	}
	return out
}

// hidesField reports whether g keeps f from being written: it has the same
// name and is shallower, or as deep and not less tagged.
func hidesField(g, f reflect.StructField) bool {
	if jsonName(g) != jsonName(f) || slices.Equal(g.Index, f.Index) {
		return false
	}
	if len(g.Index) != len(f.Index) {
		return len(g.Index) < len(f.Index)
	}
	return jsonNamed(g) || !jsonNamed(f)
}

func jsonNamed(f reflect.StructField) bool {
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	return name != ""
}

// jsonName is the key the decoder matches f by: its json tag's name, or
// its Go name when the tag names none.
func jsonName(f reflect.StructField) string {
	if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" {
		return name
	}
	return f.Name
}

func sanitizeQueryParam(s string) string {
	for i := range s {
		if c := s[i]; c < 0x20 || c == 0x7f {
			return s[:i]
		}
	}
	return s
}

type taggedField struct {
	name  string
	empty bool
	index []int
}

const tagOptionEmpty = "empty"

type bindPlan struct {
	headers []taggedField
	queries []taggedField
	paths   []taggedField
	hdrErr  error
	qryErr  error
	pathErr error
}

var bindPlanCache sync.Map

func bindPlanOf(t reflect.Type) *bindPlan {
	if cached, ok := bindPlanCache.Load(t); ok {
		return cached.(*bindPlan)
	}
	p := &bindPlan{}
	p.headers, p.hdrErr = collectTaggedList(t, "header")
	p.queries, p.qryErr = collectTaggedList(t, "query")
	p.paths, p.pathErr = collectTaggedList(t, "path")
	actual, _ := bindPlanCache.LoadOrStore(t, p)
	return actual.(*bindPlan)
}

func collectTaggedList(t reflect.Type, key string) ([]taggedField, error) {
	var out []taggedField
	if err := collectTagged(t, key, nil, map[reflect.Type]bool{}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func taggedFields(t reflect.Type, key string) ([]taggedField, error) {
	p := bindPlanOf(t)
	switch key {
	case "header":
		return p.headers, p.hdrErr
	case "query":
		return p.queries, p.qryErr
	case "path":
		return p.paths, p.pathErr
	default:
		return collectTaggedList(t, key)
	}
}

func collectTagged(t reflect.Type, key string, prefix []int, active map[reflect.Type]bool, out *[]taggedField) error {
	if active[t] {
		return nil
	}
	active[t] = true
	defer delete(active, t)
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get(key)
		index := append(slices.Clone(prefix), i)
		if tag == "" && f.Anonymous {
			ft := f.Type
			if ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				if err := collectTagged(ft, key, index, active, out); err != nil {
					return err
				}
			}
			continue
		}
		if tag == "" || tag == "-" {
			continue
		}
		name, opts, hasOpts := strings.Cut(tag, ",")
		if name == "" {
			return fmt.Errorf("bind: field %s: tag %s:%q has no name", f.Name, key, tag)
		}
		tf := taggedField{name: name, index: index}
		if hasOpts {
			for opt := range strings.SplitSeq(opts, ",") {
				if opt == tagOptionEmpty && key != "path" {
					tf.empty = true
					continue
				}
				return fmt.Errorf("bind: field %s: tag %s:%q has unknown option %q", f.Name, key, tag, opt)
			}
		}
		*out = append(*out, tf)
	}
	return nil
}

func derefType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer && t.Elem() != t {
		t = t.Elem()
	}
	return t
}

func settableField(rv reflect.Value, index []int) reflect.Value {
	v := rv
	for _, i := range index {
		for v.Kind() == reflect.Pointer {
			if v.IsNil() {
				if !v.CanSet() {
					return reflect.Value{}
				}
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		}
		v = v.Field(i)
	}
	if !v.CanSet() {
		return reflect.Value{}
	}
	return v
}

func bindQuery(r *http.Request, rv reflect.Value, st reflect.Type) error {
	p := bindPlanOf(st)
	if p.qryErr != nil {
		return p.qryErr
	}
	if len(p.queries) == 0 || r.URL == nil || r.URL.RawQuery == "" {
		return nil
	}
	q := r.URL.Query()
	for _, tf := range p.queries {
		values, ok := q[tf.name]
		if !ok || len(values) == 0 {
			continue
		}
		if err := bindTaggedValue(rv, tf, "query", sanitizeQueryParam(values[0])); err != nil {
			return err
		}
	}

	return nil
}

func bindPath(r *http.Request, rv reflect.Value, st reflect.Type) error {
	p := bindPlanOf(st)
	if p.pathErr != nil {
		return p.pathErr
	}
	if len(p.paths) == 0 {
		return nil
	}
	var declared map[string]string
	if r.Pattern != "" {
		declared = router.Params(r)
	}
	for _, tf := range p.paths {
		var value string
		if declared != nil {
			value = declared[tf.name]
		} else {
			value = router.Param(r, tf.name)
		}
		if value == "" {
			continue
		}
		if err := bindTaggedValue(rv, tf, "path", value); err != nil {
			return err
		}
	}

	return nil
}

func bindHeaders(r *http.Request, rv reflect.Value, st reflect.Type) error {
	p := bindPlanOf(st)
	if p.hdrErr != nil {
		return p.hdrErr
	}
	if len(p.headers) == 0 {
		return nil
	}
	for _, tf := range p.headers {
		values := r.Header.Values(tf.name)
		if len(values) == 0 || tf.absent(values[0]) {
			continue
		}

		fv := settableField(rv, tf.index)
		if !fv.IsValid() {
			continue
		}

		if err := setTagged(fv, values[0]); err != nil {
			return Fail(400, ReasonInvalidHeader, map[string]any{"name": strconv.Quote(tf.name), "detail": err.Error()})
		}
	}

	return nil
}

// bindTaggedValue sets the field tf names from a query or path value, Bind's and ToolAdapter's one step after each
// has read and screened the value: an absent value is skipped and a value the field cannot hold is a 400 naming source.
func bindTaggedValue(rv reflect.Value, tf taggedField, source, value string) error {
	if tf.absent(value) {
		return nil
	}
	fv := settableField(rv, tf.index)
	if !fv.IsValid() {
		return nil
	}
	if err := setTagged(fv, value); err != nil {
		return Fail(400, ReasonInvalidParameter, map[string]any{"source": source, "name": strconv.Quote(tf.name), "detail": err.Error()})
	}
	return nil
}

func (tf taggedField) absent(s string) bool {
	return s == "" && !tf.empty
}

func setTagged(fv reflect.Value, s string) error {
	if s == "" {
		return setEmpty(fv)
	}
	return setField(fv, s)
}

func setEmpty(fv reflect.Value) error {
	if fv.Kind() == reflect.Pointer {
		pt := reflect.New(fv.Type().Elem())
		if err := setEmpty(pt.Elem()); err != nil {
			return err
		}
		fv.Set(pt)
		return nil
	}
	if !isTextUnmarshaler(fv) && !scalarKind(fv.Kind()) {
		return errors.New("unsupported type " + fv.Kind().String())
	}
	fv.SetZero()
	return nil
}

func isTextUnmarshaler(fv reflect.Value) bool {
	return fv.CanAddr() && fv.Addr().Type().Implements(textUnmarshalerType)
}

func scalarKind(k reflect.Kind) bool {
	switch k {
	case reflect.String, reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}

func setField(fv reflect.Value, s string) error {
	if fv.Kind() == reflect.Pointer {
		pt := reflect.New(fv.Type().Elem())
		if err := setField(pt.Elem(), s); err != nil {
			return err
		}
		fv.Set(pt)
		return nil
	}

	if isTextUnmarshaler(fv) {
		return fv.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(s))
	}

	switch fv.Kind() {
	case reflect.String:
		fv.SetString(s)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(s, 10, fv.Type().Bits())
		if err != nil {
			return err
		}
		fv.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(s, 10, fv.Type().Bits())
		if err != nil {
			return err
		}
		fv.SetUint(n)
	case reflect.Float32, reflect.Float64:
		n, err := strconv.ParseFloat(s, fv.Type().Bits())
		if err != nil {
			return err
		}
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return fmt.Errorf("%q is not a finite number", s)
		}
		fv.SetFloat(n)
	case reflect.Bool:
		b, err := strconv.ParseBool(s)
		if err != nil {
			return err
		}
		fv.SetBool(b)
	default:
		return errors.New("unsupported type " + fv.Kind().String())
	}
	return nil
}
