package html

import (
	"cmp"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

type attrKV struct {
	key string
	val string
}

// AttrList is a stack-backed attribute list for streaming element writers such
// as core-ui/noderender so they share core-ui/html's defaults without
// allocating an intermediate map per element.
type AttrList struct {
	buf   [8]attrKV
	items []attrKV
}

// Reset clears the list while retaining its stack-backed storage.
func (a *AttrList) Reset() {
	a.items = a.buf[:0]
}

// Append adds a key/value attribute pair without checking for prior keys.
func (a *AttrList) Append(key, val string) {
	a.items = append(a.items, attrKV{key: key, val: val})
}

// Set replaces any case-folded spelling of key and stores key=val.
func (a *AttrList) Set(key, val string) {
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

// SetExact replaces an exact-case key match or appends key=val.
func (a *AttrList) SetExact(key, val string) {
	for i := range a.items {
		if a.items[i].key == key {
			a.items[i].val = val
			return
		}
	}
	a.items = append(a.items, attrKV{key: key, val: val})
}

// SetURL drops any case-folded spelling of key and sets key=val only when
// urlsafe.OK admits val under policy.
func (a *AttrList) SetURL(key, val string, policy urlsafe.Policy) {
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

// HasExact reports whether key is present with exact casing.
func (a *AttrList) HasExact(key string) bool {
	for _, kv := range a.items {
		if kv.key == key {
			return true
		}
	}
	return false
}

// GetExact returns the value for an exact-case key, or "".
func (a *AttrList) GetExact(key string) string {
	for _, kv := range a.items {
		if kv.key == key {
			return kv.val
		}
	}
	return ""
}

// HasFold reports whether any case-folded spelling of key is present.
func (a *AttrList) HasFold(key string) bool {
	for _, kv := range a.items {
		if strings.EqualFold(kv.key, key) {
			return true
		}
	}
	return false
}

// HasNonEmptyFold reports whether a case-folded spelling of key holds non-space text.
func (a *AttrList) HasNonEmptyFold(key string) bool {
	for _, kv := range a.items {
		if strings.EqualFold(kv.key, key) && strings.TrimSpace(kv.val) != "" {
			return true
		}
	}
	return false
}

// WriteTo writes the attributes in sorted key order to w.
func (a *AttrList) WriteTo(w *render.Buf) {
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

type attrSink interface {
	Set(key, val string)
	SetExact(key, val string)
	SetURL(key, val string, policy urlsafe.Policy)
	HasExact(key string) bool
	HasNonEmptyFold(key string) bool
}

type mapAttrSink struct {
	m Attrs
}

func (s mapAttrSink) Set(key, val string)                      { setAttr(s.m, key, val) }
func (s mapAttrSink) SetExact(key, val string)                 { s.m[key] = val }
func (s mapAttrSink) SetURL(key, val string, p urlsafe.Policy) { setURLAttr(s.m, key, val, p) }
func (s mapAttrSink) HasExact(key string) bool                 { _, ok := s.m[key]; return ok }
func (s mapAttrSink) HasNonEmptyFold(key string) bool          { return hasNonEmptyAttr(s.m, key) }

func applyMain[S attrSink](s S) {
	s.Set("role", RoleMain)
	if !s.HasExact("id") {
		s.SetExact("id", "main-content")
	}
	if !s.HasExact("tabindex") {
		s.SetExact("tabindex", "-1")
	}
}

func applyLandmark[S attrSink](s S, role, label, labelledBy string) {
	if label != "" {
		s.Set("aria-label", label)
	}
	if labelledBy != "" {
		s.Set("aria-labelledby", labelledBy)
	}
	if !s.HasNonEmptyFold("role") {
		s.Set("role", role)
	}
}

func applyButton[S attrSink](s S, btnType, label, ariaLabel string) {
	if btnType == "" {
		btnType = "button"
	}
	s.Set("type", btnType)
	if ariaLabel != "" {
		s.Set("aria-label", ariaLabel)
	} else if label != "" {
		s.Set("aria-label", label)
	}
}

func applyImage[S attrSink](s S, src, alt string) {
	s.SetURL("src", src, urlsafe.ImageSource)
	s.Set("alt", alt)
	if alt == "" && !s.HasExact("role") {
		s.Set("role", "presentation")
	}
}

func applyTH[S attrSink](s S, rawScope string) {
	scope := asciicase.Lower(rawScope)
	if scope == "" {
		scope = "col"
	}
	s.Set("scope", scope)
	if scope == "row" || scope == "rowgroup" {
		s.Set("role", "rowheader")
	} else {
		s.Set("role", "columnheader")
	}
}

func applyTD[S attrSink](s S)           { s.Set("role", "cell") }
func applyList[S attrSink](s S)         { s.Set("role", RoleList) }
func applyTable[S attrSink](s S)        { s.Set("role", RoleTable) }
func applyTableSection[S attrSink](s S) { s.Set("role", RoleRowGroup) }
func applyTableRow[S attrSink](s S)     { s.Set("role", RoleRow) }
func applyLink[S attrSink](s S, href string) {
	s.SetURL("href", href, urlsafe.Anchor)
}
func applyForm[S attrSink](s S, method, action string) {
	s.Set("method", method)
	if action != "" {
		s.SetURL("action", action, urlsafe.Anchor)
	}
}

// ApplyMainAttrs applies [Main]'s default role, id, and tabindex attributes.
func ApplyMainAttrs(a *AttrList) { applyMain(a) }

// ApplyLandmarkAttrs applies [Section]/[Nav]/[Aside]'s ARIA label and role defaults.
func ApplyLandmarkAttrs(a *AttrList, role, label, labelledBy string) {
	applyLandmark(a, role, label, labelledBy)
}

// ApplyButtonAttrs applies [Button]'s type and aria-label defaults.
func ApplyButtonAttrs(a *AttrList, btnType, label, ariaLabel string) {
	applyButton(a, btnType, label, ariaLabel)
}

// ApplyImageAttrs applies [Image]'s URL-checked src, alt, and decorative role defaults.
func ApplyImageAttrs(a *AttrList, src, alt string) { applyImage(a, src, alt) }

// ApplyTHAttrs applies [TH]'s scope and rowheader/columnheader role defaults.
func ApplyTHAttrs(a *AttrList, rawScope string) { applyTH(a, rawScope) }

// ApplyTDAttrs applies [TD]'s cell role default.
func ApplyTDAttrs(a *AttrList) { applyTD(a) }

// ApplyListAttrs applies [OrderedList]/[UnorderedList]'s list role default.
func ApplyListAttrs(a *AttrList) { applyList(a) }

// ApplyTableAttrs applies [Table]'s table role default.
func ApplyTableAttrs(a *AttrList) { applyTable(a) }

// ApplyTableSectionAttrs applies [Thead]/[Tbody]/[Tfoot]'s rowgroup role default.
func ApplyTableSectionAttrs(a *AttrList) { applyTableSection(a) }

// ApplyTableRowAttrs applies [TableRow]'s row role default.
func ApplyTableRowAttrs(a *AttrList) { applyTableRow(a) }

// ApplyLinkAttrs applies [Link]'s URL-checked href attribute.
func ApplyLinkAttrs(a *AttrList, href string) { applyLink(a, href) }

// ApplyFormAttrs applies [Form]'s method and URL-checked action attributes.
func ApplyFormAttrs(a *AttrList, method, action string) { applyForm(a, method, action) }
