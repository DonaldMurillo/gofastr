package noderender

import (
	"cmp"
	"fmt"
	stdhtml "html"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/node"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// RenderNode renders an untrusted tree, dropping the attributes the runtime acts on.
func RenderNode(n node.Node) render.HTML {
	return renderTree(n, false)
}

// RenderTrustedNode renders a first-party tree, keeping its action attributes.
func RenderTrustedNode(n node.Node) render.HTML {
	return renderTree(n, true)
}

func renderTree(n node.Node, trusted bool) render.HTML {
	w := render.AcquireBuf(256)
	r := nodeRenderer{w: w, trusted: trusted}
	r.attrs.items = r.attrs.buf[:0]
	r.writeNode(n)
	out := w.HTML()
	render.ReleaseBuf(w)
	return out
}

// RenderKind renders one untrusted node's element around pre-rendered children.
func RenderKind(kind string, props map[string]any, children []render.HTML) render.HTML {
	return renderKindHTML(kind, props, children, false)
}

// RenderTrustedKind is RenderKind for a first-party node.
func RenderTrustedKind(kind string, props map[string]any, children []render.HTML) render.HTML {
	return renderKindHTML(kind, props, children, true)
}

func renderKindHTML(kind string, props map[string]any, children []render.HTML, trusted bool) render.HTML {
	w := render.AcquireBuf(256)
	r := nodeRenderer{w: w, trusted: trusted}
	r.attrs.items = r.attrs.buf[:0]
	r.writeKind(kind, props, childSource{htmls: children})
	out := w.HTML()
	render.ReleaseBuf(w)
	return out
}

type nodeRenderer struct {
	w       *render.Buf
	attrs   attrList
	trusted bool
}

type childSource struct {
	nodes []node.Node
	htmls []render.HTML
}

func (c childSource) count() int {
	return len(c.nodes) + len(c.htmls)
}

func (r *nodeRenderer) writeAll(c childSource) {
	for _, n := range c.nodes {
		r.writeNode(n)
	}
	for _, h := range c.htmls {
		r.w.WriteHTML(h)
	}
}

func (r *nodeRenderer) writeWithText(props map[string]any, c childSource) {
	if text := propString(props, "text"); text != "" {
		r.w.WriteEscaped(text)
	}
	r.writeAll(c)
}

func (r *nodeRenderer) writeListItems(c childSource) {
	for _, n := range c.nodes {
		if n.Kind == "li" {
			r.writeNode(n)
			continue
		}
		r.w.WriteString("<li>")
		r.writeNode(n)
		r.w.WriteString("</li>")
	}
	for _, h := range c.htmls {
		s := string(h)
		if len(s) >= 4 && (s[:4] == "<li " || s[:4] == "<li>") {
			r.w.WriteHTML(h)
			continue
		}
		r.w.WriteString("<li>")
		r.w.WriteHTML(h)
		r.w.WriteString("</li>")
	}
}

type attrKV struct {
	key string
	val string
}

type attrList struct {
	buf   [16]attrKV
	items []attrKV
}

func (a *attrList) reset() {
	a.items = a.items[:0]
}

func (a *attrList) set(key, val string) {
	n := 0
	for _, kv := range a.items {
		if strings.EqualFold(kv.key, key) {
			continue
		}
		a.items[n] = kv
		n++
	}
	a.items = append(a.items[:n], attrKV{key: key, val: val})
}

func (a *attrList) setIDClass(props map[string]any) {
	if id := propString(props, "id"); id != "" {
		a.setExact("id", id)
	}
	if class := propString(props, "class"); class != "" {
		a.setExact("class", class)
	}
}

func (a *attrList) setExact(key, val string) {
	for i := range a.items {
		if a.items[i].key == key {
			a.items[i].val = val
			return
		}
	}
	a.items = append(a.items, attrKV{key: key, val: val})
}

func (a *attrList) setURL(key, val string, policy urlsafe.Policy) {
	n := 0
	for _, kv := range a.items {
		if strings.EqualFold(kv.key, key) {
			continue
		}
		a.items[n] = kv
		n++
	}
	a.items = a.items[:n]
	if urlsafe.OK(val, policy) {
		a.items = append(a.items, attrKV{key: key, val: val})
	}
}

func (a *attrList) hasExact(key string) bool {
	for _, kv := range a.items {
		if kv.key == key {
			return true
		}
	}
	return false
}

func (a *attrList) getExact(key string) string {
	for _, kv := range a.items {
		if kv.key == key {
			return kv.val
		}
	}
	return ""
}

func (a *attrList) hasFold(key string) bool {
	for _, kv := range a.items {
		if strings.EqualFold(kv.key, key) {
			return true
		}
	}
	return false
}

func (a *attrList) hasNonEmptyFold(key string) bool {
	for _, kv := range a.items {
		if strings.EqualFold(kv.key, key) && strings.TrimSpace(kv.val) != "" {
			return true
		}
	}
	return false
}

func (a *attrList) collectExtra(props map[string]any, trusted bool, skip ...string) {
	for k, v := range props {
		if v == nil || keyInFold(k, skip) || (!trusted && isActionAttr(k)) || !attrAllowed(k) {
			continue
		}
		if val, keep := attributeValue(k, v); keep {
			a.items = append(a.items, attrKV{key: k, val: val})
		}
	}
}

func (a *attrList) collectKnown(props map[string]any, trusted bool, keys ...string) {
	if len(props) == 0 {
		return
	}
	for _, k := range keys {
		if !trusted && isActionAttr(k) {
			continue
		}
		v, ok := props[k]
		if !ok || v == nil {
			continue
		}
		if val, keep := attributeValue(k, v); keep {
			a.items = append(a.items, attrKV{key: k, val: val})
		}
	}
}

func (a *attrList) writeTo(w *render.Buf) {
	switch len(a.items) {
	case 0:
		return
	case 1:
		w.WriteAttr(a.items[0].key, a.items[0].val)
		return
	}
	slices.SortFunc(a.items, func(x, y attrKV) int {
		return cmp.Compare(x.key, y.key)
	})
	for _, kv := range a.items {
		w.WriteAttr(kv.key, kv.val)
	}
}

func keyInFold(k string, list []string) bool {
	for _, s := range list {
		if strings.EqualFold(k, s) {
			return true
		}
	}
	return false
}

func isActionAttr(k string) bool {
	lower := strings.ToLower(k)
	return lower == "data-action" ||
		strings.HasPrefix(lower, "data-action-") ||
		strings.HasPrefix(lower, "data-param-") ||
		registry.IsMarkerAttr(lower)
}

func (r *nodeRenderer) writeOpenTag(tag string) {
	r.w.PutByte('<')
	r.w.WriteString(tag)
	r.attrs.writeTo(r.w)
	r.w.PutByte('>')
}

func (r *nodeRenderer) writeCloseTag(tag string) {
	r.w.WriteString("</")
	r.w.WriteString(tag)
	r.w.PutByte('>')
}

func (r *nodeRenderer) writeNode(n node.Node) {
	r.writeKind(n.Kind, n.Props, childSource{nodes: n.Children})
}

func (r *nodeRenderer) writeKind(kind string, props map[string]any, cs childSource) {
	switch kind {
	case "text":
		r.writeTextKind(props, cs)
	case "div", "article", "section", "main", "header", "footer", "nav", "aside":
		r.writeStructureKind(kind, props, cs)
	case "heading", "paragraph", "p", "span", "strong", "em", "code", "pre", "small", "blockquote":
		r.writeTypoKind(kind, props, cs)
	case "button", "link", "a", "input", "label", "form", "select", "option", "textarea", "fieldset":
		r.writeInteractiveKind(kind, props, cs)
	case "image", "img":
		r.writeImageKind(props)
	case "list", "ul", "ol", "li":
		r.writeListKind(kind, props, cs)
	case "table", "thead", "tbody", "tr", "th", "td":
		r.writeTableKind(kind, props, cs)
	default:
		r.w.WriteString("<!-- noderender: unknown kind ")
		r.w.WriteString(strconv.Quote(render.Escape(kind)))
		r.w.WriteString(" -->")
	}
}

func (r *nodeRenderer) writeTextKind(props map[string]any, cs childSource) {
	s := textContentProp(props)
	if s == "" && cs.count() > 0 {
		r.writeAll(cs)
		return
	}
	r.w.WriteEscaped(s)
}

func (r *nodeRenderer) writeStructureKind(kind string, props map[string]any, cs childSource) {
	switch kind {
	case "section":
		r.writeLandmarkKind("section", html.RoleRegion, sectionFallback(props), props, cs)
		return
	case "nav":
		r.writeLandmarkKind("nav", html.RoleNavigation, "Main", props, cs)
		return
	case "aside":
		r.writeLandmarkKind("aside", html.RoleComplementary, "Aside", props, cs)
		return
	}
	r.attrs.reset()
	switch kind {
	case "div":
		r.attrs.collectExtra(props, r.trusted, "id", "class", "role", "aria-label")
		r.attrs.setIDClass(props)
		if role := propString(props, "role"); role != "" {
			r.attrs.set("role", role)
		}
		if al := propString(props, "aria-label"); al != "" {
			r.attrs.set("aria-label", al)
		}
	case "article", "header", "footer":
		r.attrs.collectExtra(props, r.trusted, "id", "class")
		r.attrs.setIDClass(props)
	case "main":
		r.attrs.collectExtra(props, r.trusted, "id", "class")
		r.attrs.setIDClass(props)
		r.attrs.set("role", html.RoleMain)
		if !r.attrs.hasExact("id") {
			r.attrs.setExact("id", "main-content")
		}
		if !r.attrs.hasExact("tabindex") {
			r.attrs.setExact("tabindex", "-1")
		}
	}
	r.writeOpenTag(kind)
	r.writeAll(cs)
	r.writeCloseTag(kind)
}

func sectionFallback(props map[string]any) string {
	if id := propString(props, "id"); id != "" {
		return id
	}
	return "section"
}

func (r *nodeRenderer) writeLandmarkKind(tag, role, fallback string, props map[string]any, cs childSource) {
	label, labelledBy := landmarkLabel(props, fallback)
	r.attrs.reset()
	r.attrs.collectExtra(props, r.trusted, "id", "class", "label", "labelledby", "aria-label", "aria-labelledby")
	r.attrs.setIDClass(props)
	if label != "" {
		r.attrs.set("aria-label", label)
	}
	if labelledBy != "" {
		r.attrs.set("aria-labelledby", labelledBy)
	}
	if !r.attrs.hasNonEmptyFold("role") {
		r.attrs.set("role", role)
	}
	r.writeOpenTag(tag)
	r.writeAll(cs)
	r.writeCloseTag(tag)
}

var headingTags = [7]string{"", "h1", "h2", "h3", "h4", "h5", "h6"}

func (r *nodeRenderer) writeTypoKind(kind string, props map[string]any, cs childSource) {
	if kind == "heading" {
		r.writeHeadingKind(props, cs)
		return
	}
	tag := kind
	if tag == "paragraph" {
		tag = "p"
	}
	r.attrs.reset()
	r.attrs.collectExtra(props, r.trusted, "id", "class", "text")
	r.attrs.setIDClass(props)
	r.writeOpenTag(tag)
	r.writeWithText(props, cs)
	r.writeCloseTag(tag)
}

func (r *nodeRenderer) writeHeadingKind(props map[string]any, cs childSource) {
	level := min(max(propInt(props, "level", 1), 1), 6)
	tag := headingTags[level]
	r.attrs.reset()
	r.attrs.collectExtra(props, r.trusted, "id", "class", "level", "text")
	r.attrs.setIDClass(props)
	if r.attrs.hasFold("id") {
		r.writeOpenTag(tag)
		r.writeWithText(props, cs)
		r.writeCloseTag(tag)
		return
	}
	sub := render.AcquireBuf(64)
	prev := r.w
	r.w = sub
	r.writeWithText(props, cs)
	r.w = prev
	r.attrs.reset()
	r.attrs.collectExtra(props, r.trusted, "id", "class", "level", "text")
	r.attrs.setIDClass(props)
	if id := slugify(string(sub.Bytes())); id != "" {
		r.attrs.set("id", "heading-"+id)
	}
	r.writeOpenTag(tag)
	r.w.WriteBytes(sub.Bytes())
	r.writeCloseTag(tag)
	render.ReleaseBuf(sub)
}

func (r *nodeRenderer) writeInteractiveKind(kind string, props map[string]any, cs childSource) {
	switch kind {
	case "button":
		r.writeButtonKind(props)
	case "link", "a":
		r.writeLinkKind(props, cs)
	case "input":
		r.writeInputKind(props)
	case "label":
		r.writeLabelKind(props, cs)
	case "form":
		r.writeFormKind(props, cs)
	case "select":
		r.writeSelectKind(props, cs)
	case "option":
		r.writeOptionKind(props)
	case "textarea":
		r.writeTextAreaKind(props)
	case "fieldset":
		r.writeFieldSetKind(props, cs)
	}
}

func (r *nodeRenderer) writeButtonKind(props map[string]any) {
	label := propString(props, "label")
	if label == "" {
		label = propString(props, "text")
	}
	typ := propString(props, "type")
	if typ == "" {
		typ = "button"
	}
	r.attrs.reset()
	r.attrs.collectExtra(props, r.trusted, "id", "class", "label", "text", "type")
	r.attrs.setIDClass(props)
	r.attrs.set("type", typ)
	if label != "" {
		r.attrs.set("aria-label", label)
	} else if r.attrs.getExact("aria-label") == "" {
		r.attrs.setExact("aria-label", "button")
	}
	r.writeOpenTag("button")
	r.w.WriteEscaped(label)
	r.writeCloseTag("button")
}

func (r *nodeRenderer) writeLinkKind(props map[string]any, cs childSource) {
	href := propString(props, "href")
	if href == "" {
		r.writeFallbackSpan(props, cs)
		return
	}
	sub := render.AcquireBuf(64)
	prev := r.w
	r.w = sub
	r.writeWithText(props, cs)
	r.w = prev
	r.attrs.reset()
	if strings.TrimSpace(string(sub.Bytes())) == "" &&
		strings.TrimSpace(propString(props, "aria-label")) == "" &&
		strings.TrimSpace(propString(props, "aria-labelledby")) == "" {
		r.attrs.collectExtra(props, r.trusted, "id", "class", "text")
		r.attrs.setIDClass(props)
		r.writeOpenTag("span")
		r.w.WriteBytes(sub.Bytes())
		r.writeCloseTag("span")
		render.ReleaseBuf(sub)
		return
	}
	r.attrs.collectExtra(props, r.trusted, "id", "class", "href", "text")
	r.attrs.setIDClass(props)
	r.attrs.setURL("href", href, urlsafe.Anchor)
	r.writeOpenTag("a")
	r.w.WriteBytes(sub.Bytes())
	r.writeCloseTag("a")
	render.ReleaseBuf(sub)
}

func (r *nodeRenderer) writeFallbackSpan(props map[string]any, cs childSource) {
	r.attrs.reset()
	r.attrs.collectExtra(props, r.trusted, "id", "class", "text")
	r.attrs.setIDClass(props)
	r.writeOpenTag("span")
	r.writeWithText(props, cs)
	r.writeCloseTag("span")
}

func (r *nodeRenderer) writeInputKind(props map[string]any) {
	typ := propString(props, "type")
	if typ == "" {
		typ = "text"
	}
	name := propString(props, "name")
	if name == "" {
		name = propString(props, "id")
	}
	if name == "" {
		name = "field"
	}
	r.attrs.reset()
	r.attrs.collectExtra(props, r.trusted, "id", "class", "type", "name")
	r.attrs.setIDClass(props)
	r.attrs.set("type", typ)
	r.attrs.set("name", name)
	r.writeOpenTag("input")
}

func (r *nodeRenderer) writeLabelKind(props map[string]any, cs childSource) {
	text := propString(props, "text")
	forAttr := propString(props, "for")
	r.attrs.reset()
	r.attrs.collectExtra(props, r.trusted, "id", "class", "for", "text")
	r.attrs.setIDClass(props)
	if forAttr != "" {
		r.attrs.set("for", forAttr)
	}
	r.writeOpenTag("label")
	if text != "" {
		r.w.WriteEscaped(text)
	}
	r.writeAll(cs)
	r.writeCloseTag("label")
}

func (r *nodeRenderer) writeFormKind(props map[string]any, cs childSource) {
	method := propString(props, "method")
	if method == "" {
		method = "POST"
	}
	r.attrs.reset()
	r.attrs.collectExtra(props, r.trusted, "id", "class", "method", "action")
	if !r.attrs.hasExact("enctype") {
		r.attrs.setExact("enctype", "application/json")
	}
	r.attrs.setIDClass(props)
	r.attrs.set("method", method)
	if action := propString(props, "action"); action != "" {
		r.attrs.setURL("action", action, urlsafe.Anchor)
	}
	r.writeOpenTag("form")
	r.writeAll(cs)
	r.writeCloseTag("form")
}

func (r *nodeRenderer) writeSelectKind(props map[string]any, cs childSource) {
	r.attrs.reset()
	r.attrs.collectKnown(props, r.trusted, "id", "class", "name", "required", "multiple")
	r.writeOpenTag("select")
	r.writeAll(cs)
	r.writeCloseTag("select")
}

func (r *nodeRenderer) writeOptionKind(props map[string]any) {
	text := propString(props, "text")
	value := text
	if v, ok := props["value"]; ok && v != nil {
		value = propString(props, "value")
	}
	r.attrs.reset()
	r.attrs.setExact("value", value)
	if propBool(props, "selected") {
		r.attrs.setExact("selected", "selected")
	}
	r.writeOpenTag("option")
	r.w.WriteEscaped(text)
	r.writeCloseTag("option")
}

func (r *nodeRenderer) writeTextAreaKind(props map[string]any) {
	name := propString(props, "name")
	if name == "" {
		name = "field"
	}
	content := textContentProp(props)
	r.attrs.reset()
	r.attrs.collectExtra(props, r.trusted, "id", "class", "name", "value")
	r.attrs.setIDClass(props)
	r.attrs.set("name", name)
	r.writeOpenTag("textarea")
	if content != "" {
		r.w.WriteEscaped(html.TextAreaContent(content))
	}
	r.writeCloseTag("textarea")
}

func (r *nodeRenderer) writeFieldSetKind(props map[string]any, cs childSource) {
	legend := propString(props, "legend")
	r.attrs.reset()
	if legend == "" {
		r.attrs.collectKnown(props, r.trusted, "id", "class")
		r.writeOpenTag("fieldset")
		r.writeAll(cs)
		r.writeCloseTag("fieldset")
		return
	}
	r.attrs.collectExtra(props, r.trusted, "id", "class", "legend")
	r.attrs.setIDClass(props)
	r.writeOpenTag("fieldset")
	r.w.WriteString("<legend>")
	r.w.WriteEscaped(legend)
	r.w.WriteString("</legend>")
	r.writeAll(cs)
	r.writeCloseTag("fieldset")
}

func (r *nodeRenderer) writeImageKind(props map[string]any) {
	src := propString(props, "src")
	if src == "" {
		return
	}
	alt := propString(props, "alt")
	r.attrs.reset()
	r.attrs.collectExtra(props, r.trusted, "id", "class", "src", "alt")
	r.attrs.setIDClass(props)
	r.attrs.setURL("src", src, urlsafe.ImageSource)
	r.attrs.set("alt", alt)
	if alt == "" && !r.attrs.hasExact("role") {
		r.attrs.set("role", "presentation")
	}
	r.writeOpenTag("img")
}

func (r *nodeRenderer) writeListKind(kind string, props map[string]any, cs childSource) {
	r.attrs.reset()
	if kind == "li" {
		r.attrs.collectExtra(props, r.trusted, "id", "class")
		r.attrs.setIDClass(props)
		r.writeOpenTag("li")
		r.writeAll(cs)
		r.writeCloseTag("li")
		return
	}
	tag := "ul"
	if kind == "ol" || (kind == "list" && propBool(props, "ordered")) {
		tag = "ol"
	}
	if kind == "list" {
		r.attrs.collectExtra(props, r.trusted, "id", "class", "ordered")
	} else {
		r.attrs.collectExtra(props, r.trusted, "id", "class")
	}
	r.attrs.setIDClass(props)
	r.attrs.set("role", html.RoleList)
	r.writeOpenTag(tag)
	r.writeListItems(cs)
	r.writeCloseTag(tag)
}

func (r *nodeRenderer) writeTableKind(kind string, props map[string]any, cs childSource) {
	if kind == "th" {
		r.writeTHKind(props, cs)
		return
	}
	r.attrs.reset()
	switch kind {
	case "table":
		r.attrs.collectExtra(props, r.trusted, "id", "class", "role")
		r.attrs.setIDClass(props)
		r.attrs.set("role", html.RoleTable)
	case "thead", "tbody":
		r.attrs.collectExtra(props, r.trusted, "id", "class", "role")
		r.attrs.setIDClass(props)
		r.attrs.set("role", html.RoleRowGroup)
	case "tr":
		r.attrs.collectExtra(props, r.trusted, "id", "class", "role")
		r.attrs.setIDClass(props)
		r.attrs.set("role", html.RoleRow)
	case "td":
		r.attrs.collectExtra(props, r.trusted, "id", "class", "role", "text")
		r.attrs.setIDClass(props)
		r.attrs.set("role", "cell")
		r.writeOpenTag("td")
		r.writeWithText(props, cs)
		r.writeCloseTag("td")
		return
	}
	r.writeOpenTag(kind)
	r.writeAll(cs)
	r.writeCloseTag(kind)
}

func (r *nodeRenderer) writeTHKind(props map[string]any, cs childSource) {
	r.attrs.reset()
	r.attrs.collectExtra(props, r.trusted, "id", "class", "scope", "role", "text")
	r.attrs.setIDClass(props)
	scope := strings.ToLower(propString(props, "scope"))
	if scope == "" {
		scope = "col"
	}
	r.attrs.set("scope", scope)
	if scope == "row" || scope == "rowgroup" {
		r.attrs.set("role", "rowheader")
	} else {
		r.attrs.set("role", "columnheader")
	}
	r.writeOpenTag("th")
	r.writeWithText(props, cs)
	r.writeCloseTag("th")
}

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(stdhtml.UnescapeString(s)))
	var b strings.Builder
	b.Grow(min(len(s), 64))
	inSep := false
	for i := 0; i < len(s) && b.Len() < 64; i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			inSep = true
			continue
		}
		if inSep && b.Len() > 0 {
			if b.Len()+2 > 64 {
				break
			}
			b.WriteByte('-')
		}
		inSep = false
		b.WriteByte(c)
	}
	return b.String()
}

func textContentProp(props map[string]any) string {
	s := propString(props, "value")
	if s == "" {
		s = propString(props, "text")
	}
	if s == "" {
		s = propString(props, "content")
	}
	return s
}

var allowedAttrs = map[string]bool{
	"id": true, "class": true, "title": true, "dir": true, "lang": true,
	"role": true, "slot": true, "hidden": true, "tabindex": true,
	"alt": true, "target": true, "rel": true, "type": true, "loading": true,
	"decoding": true, "width": true, "height": true, "download": true,
	"name": true, "value": true, "placeholder": true, "for": true,
	"method": true, "enctype": true, "autocomplete": true, "inputmode": true,
	"required": true, "disabled": true, "readonly": true, "checked": true,
	"selected": true, "multiple": true, "min": true, "max": true, "step": true,
	"minlength": true, "maxlength": true, "pattern": true, "rows": true, "cols": true,
	"colspan": true, "rowspan": true, "scope": true, "headers": true,
	"open": true,
}

var privilegedDataAttrs = map[string]bool{
	"data-behavior": true, "data-widget": true,
	"data-component": true, "data-bind": true,
	"data-island": true,
}

var privilegedDataPrefixes = []string{
	"data-cui-",
	//gofastr:allow(layerprefix) the privileged-prefix refusal names the framework prefix to bar it from node attrs
	"data-fui-",
}

func attrAllowed(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, "aria-") {
		return true
	}
	if strings.HasPrefix(lower, "data-") {
		if privilegedDataAttrs[lower] {
			return false
		}
		for _, p := range privilegedDataPrefixes {
			if strings.HasPrefix(lower, p) {
				return false
			}
		}
		return true
	}
	return allowedAttrs[lower]
}

func propString(p map[string]any, key string) string {
	if p == nil {
		return ""
	}
	v, ok := p[key]
	if !ok || v == nil {
		return ""
	}
	switch s := v.(type) {
	case string:
		return s
	case fmt.Stringer:
		return s.String()
	default:
		return fmt.Sprint(v)
	}
}

func landmarkLabel(props map[string]any, fallback string) (label, labelledBy string) {
	label = propString(props, "label")
	if label == "" {
		label = propString(props, "aria-label")
	}
	labelledBy = propString(props, "labelledby")
	if labelledBy == "" {
		labelledBy = propString(props, "aria-labelledby")
	}
	if label == "" && labelledBy == "" {
		label = fallback
	}
	return label, labelledBy
}

func propInt(p map[string]any, key string, def int) int {
	if p == nil {
		return def
	}
	v, ok := p[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case float32:
		return int(n)
	default:
		return def
	}
}

func propBool(p map[string]any, key string) bool {
	if p == nil {
		return false
	}
	v, ok := p[key]
	if !ok || v == nil {
		return false
	}
	b, _ := v.(bool)
	return b
}

func attributeValue(key string, value any) (string, bool) {
	if enabled, ok := value.(bool); ok {
		switch strings.ToLower(key) {
		case "hidden", "required", "disabled", "readonly", "checked", "selected", "multiple", "open", "download":
			return "", enabled
		}
	}
	return fmt.Sprint(value), true
}
