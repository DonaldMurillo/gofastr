// Package headless renders the structure and accessibility half of a
// design system: tags, roles, labelling, state attributes and data-hui-*
// hooks, with no classes and no CSS. A component is a function from its
// props and a Classes to HTML, and a nil Classes renders no class attribute.
package headless

import (
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// Part names an element inside a component, the unit a class map styles.
type Part string

// The parts shared across components.
const (
	PartRoot    Part = "root"
	PartLabel   Part = "label"
	PartControl Part = "control"
	PartHint    Part = "hint"
	PartError   Part = "error"
	PartIcon    Part = "icon"
	PartText    Part = "text"
	PartFooter  Part = "footer"
	PartHeader  Part = "header"
	PartTitle   Part = "title"
	PartDesc    Part = "desc"
	PartBody    Part = "body"
	PartMarker  Part = "marker"
	PartActions Part = "actions"
	PartStatus  Part = "status"
	// PartVisuallyHidden is text read aloud and clipped from view, never display:none.
	PartVisuallyHidden Part = "visually-hidden"
	// PartDefaultAction is a form's hidden default submit, before every other submit control.
	PartDefaultAction Part = "default-action"
)

// Classes maps parts to class names. Nil is valid and renders unstyled.
type Classes map[Part]string

// Class returns the class for a part, or "" when the class map has none.
func (s Classes) Class(p Part) string { return s[p] }

// Variant returns the class for "<part>--<variant>", or "" for an empty variant.
func (s Classes) Variant(p Part, variant string) string {
	if variant == "" {
		return ""
	}
	return s[Part(string(p)+"--"+variant)]
}

// El renders one element carrying the part's class joined to own's class.
func El(tag string, s Classes, p Part, own html.Attrs, children ...render.HTML) render.HTML {
	partCls := s.Class(p)
	if partCls == "" {
		if isVoid(tag) {
			return render.VoidTag(tag, own)
		}
		return render.Tag(tag, own, children...)
	}
	return elWithClass(tag, partCls, "", own, children...)
}

func elWithClass(tag, partCls, extraCls string, own html.Attrs, children ...render.HTML) render.HTML {
	safeName := render.SafeTagName(tag)
	ownCls, hasOwnCls := own["class"]
	addClass := partCls != "" || extraCls != "" || hasOwnCls
	mergedCls := joinClasses3(partCls, ownCls, extraCls)
	void := isVoid(tag)

	var b strings.Builder
	b.Grow(estimateElSize(safeName, own, mergedCls, addClass, void, children))
	b.WriteByte('<')
	b.WriteString(safeName)
	writeElAttrs(&b, own, mergedCls, addClass, hasOwnCls)
	b.WriteByte('>')
	if void {
		return render.HTML(b.String())
	}
	for _, child := range children {
		b.WriteString(string(child))
	}
	b.WriteString("</")
	b.WriteString(safeName)
	b.WriteByte('>')
	return render.HTML(b.String())
}

func writeElAttr(b *strings.Builder, key, val string) {
	if !render.SafeAttrName(key) {
		return
	}
	b.WriteByte(' ')
	b.WriteString(key)
	b.WriteString(`="`)
	b.WriteString(render.Escape(val))
	b.WriteByte('"')
}

func writeElAttrs(b *strings.Builder, own html.Attrs, mergedCls string, addClass, hasOwnCls bool) {
	n := len(own)
	if addClass && !hasOwnCls {
		n++
	}
	if n == 0 {
		return
	}
	if n == 1 && addClass && !hasOwnCls {
		writeElAttr(b, "class", mergedCls)
		return
	}
	var stack [16]string
	var keys []string
	if n <= len(stack) {
		keys = stack[:0]
	} else {
		keys = make([]string, 0, n)
	}
	for k := range own {
		keys = append(keys, k)
	}
	if addClass && !hasOwnCls {
		keys = append(keys, "class")
	}
	slices.Sort(keys)
	for _, k := range keys {
		if k == "class" && addClass {
			writeElAttr(b, k, mergedCls)
		} else {
			writeElAttr(b, k, own[k])
		}
	}
}

func estimateElSize(name string, own html.Attrs, mergedCls string, addClass, void bool, children []render.HTML) int {
	total := len(name) + 2
	if !void {
		total += len(name) + 3
		for _, child := range children {
			total += len(child)
		}
	}
	for k, v := range own {
		total += len(k) + len(v) + 4
	}
	if addClass {
		total += len(mergedCls) + 10
	}
	return total
}

func joinClasses3(a, b, c string) string {
	switch {
	case a == "":
		return joinClasses2(b, c)
	case b == "":
		return joinClasses2(a, c)
	case c == "":
		return a + " " + b
	default:
		return a + " " + b + " " + c
	}
}

func joinClasses2(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + " " + b
}

// Attrs copies pairs dropping empty values; set a presence attribute with Mark or Flag.
func Attrs(pairs map[string]string) html.Attrs {
	if len(pairs) == 0 {
		return html.Attrs{}
	}
	out := make(html.Attrs, len(pairs))
	for k, v := range pairs {
		if v != "" {
			out[k] = v
		}
	}
	return out
}

// Mark sets each named attribute present with an empty value.
func Mark(a html.Attrs, names ...string) html.Attrs {
	if a == nil {
		a = html.Attrs{}
	}
	for _, n := range names {
		a[n] = ""
	}
	return a
}

// Internal returns a copy of own with data-cui-internal set, the mark an
// owned style's @scope stops at.
func Internal(own html.Attrs) html.Attrs {
	out := make(html.Attrs, len(own)+1)
	for k, v := range own {
		out[k] = v
	}
	out["data-cui-internal"] = ""
	return out
}

func putKV(a html.Attrs, pairs ...string) html.Attrs {
	if a == nil {
		a = html.Attrs{}
	}
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] != "" {
			a[pairs[i]] = pairs[i+1]
		}
	}
	return a
}

func kv(pairs ...string) html.Attrs {
	return putKV(make(html.Attrs, len(pairs)/2), pairs...)
}

func internalKV(pairs ...string) html.Attrs { return Internal(kv(pairs...)) }

func rootAttrs(extra html.Attrs, id string, owned ...string) html.Attrs {
	out := Safe(extra, owned...)
	if id != "" {
		out["id"] = id
	}
	return out
}

// Flag sets a boolean attribute when on.
func Flag(a html.Attrs, name string, on bool) html.Attrs {
	if on {
		if a == nil {
			a = html.Attrs{}
		}
		a[name] = ""
	}
	return a
}

func refused(key string) bool {
	k := strings.ToLower(key)
	switch k {
	case "style", "data-behavior", "data-island", "data-widget", "data-component", "data-bind", "data-action":
		return true
	}
	if strings.HasPrefix(k, "on") {
		return true
	}
	//gofastr:allow(layerprefix) Safe names every reserved prefix to refuse it from ExtraAttrs
	for _, prefix := range []string{"data-hui-", "data-cui-", "data-fui-", "data-action-", "data-param-", "data-kiln-"} {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

// SafeKey reports whether a lowercased extra-attribute key passes [Safe]
// filtering (not class, id, an owned key, or a refused prefix/key).
func SafeKey(key string, owned ...string) bool {
	return key != "class" && key != "id" && !isOwnedKey(key, owned) && !refused(key)
}

// Safe copies caller extras with keys lowercased, dropping class, id, the
// owned keys and every refused key; one key under two spellings panics.
func Safe(extra html.Attrs, owned ...string) html.Attrs {
	if len(extra) == 0 {
		return html.Attrs{}
	}
	out := make(html.Attrs, len(extra))
	for k, v := range extra {
		key := strings.ToLower(k)
		if !SafeKey(key, owned...) {
			continue
		}
		if _, twice := out[key]; twice {
			panic("headless: extra attrs repeat " + key + " under two spellings")
		}
		out[key] = v
	}
	return out
}

func isOwnedKey(key string, owned []string) bool {
	for _, o := range owned {
		if strings.EqualFold(key, o) {
			return true
		}
	}
	return false
}

// Merge returns a copy of a with b written over it.
func Merge(a, b html.Attrs) html.Attrs {
	out := make(html.Attrs, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// Describe returns an input's aria-describedby value, the error id before
// the hint id, and the two ids; an empty id yields nothing.
func Describe(id, hint, errText string) (describedBy, hintID, errID string) {
	if id == "" {
		return "", "", ""
	}
	var ids []string
	if errText != "" {
		errID = id + "-error"
		ids = append(ids, errID)
	}
	if hint != "" {
		hintID = id + "-hint"
		ids = append(ids, hintID)
	}
	return strings.Join(ids, " "), hintID, errID
}

func joinClasses(parts ...string) string {
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	case 2:
		return joinClasses2(parts[0], parts[1])
	case 3:
		return joinClasses3(parts[0], parts[1], parts[2])
	}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}

// IsVoidTag reports whether tag is an HTML void element (emits no children or closing tag).
func IsVoidTag(tag string) bool { return isVoid(tag) }

func isVoid(tag string) bool {
	switch tag {
	case "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "source", "track", "wbr":
		return true
	}
	return false
}
