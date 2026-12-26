package interactive

import (
	"context"
	_ "embed"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/searchfield"
	"github.com/DonaldMurillo/gofastr/internal/searchmode"
	"golang.org/x/net/idna"
)

//go:embed section_menu.js
var sectionMenuJS string

var sectionMenuBehOnce sync.Once

func ensureSectionMenuBehavior() {
	sectionMenuBehOnce.Do(func() {
		registry.RegisterBuiltins(func() {
			_ = registry.RegisterBehavior("sectionmenu", sectionMenuJS,
				registry.Markers(`[data-cui-comp="cui-section-menu"]`),
				registry.Requires("activelink"))
		})
	})
}

// SectionItem is one navigable link in a SectionMenu group.
type SectionItem struct {
	Subgroup string
	Label    string
	Href     string
	Active   bool // marks the current page (aria-current="page" + .is-active)
}

// SectionGroup is a labelled, collapsible cluster of items.
type SectionGroup struct {
	Label   string
	Href    string
	Eyebrow string // optional ordinal/kicker shown before the label (e.g. "01")
	Items   []SectionItem
	// Collapsed starts the group closed in the sheet unless it holds the active item.
	Collapsed bool
}

// SectionMenuConfig configures a SectionMenu and its sheet.
type SectionMenuConfig struct {
	// Lead is an optional ungrouped item above the groups.
	Lead   *SectionItem
	Groups []SectionGroup
	// AriaLabel names the nav landmark (e.g. "Documentation sections").
	AriaLabel string
	// TriggerLabel names the pill and titles the sheet; empty is the localized "Menu".
	TriggerLabel string
	// DrawerName is the widget the pill opens and SectionMenuDrawer mounts; unique per menu.
	DrawerName string
	// Filter adds a box that filters the menu's links in the browser.
	Filter bool
	// FilterPlaceholder is the filter box's placeholder and name; empty is the localized "Filter".
	FilterPlaceholder string
	// FilterEmpty is shown when nothing matches; empty is the localized "No matches".
	FilterEmpty string
	// InlineTrigger keeps the pill in flow instead of floating it.
	InlineTrigger bool
	// FillColumn fills a column its host already pins, scrolling its overflow there.
	FillColumn bool
	// SwapAt is the width below which the rail gives way to the pill and sheet.
	SwapAt SwapWidth
	// CurrentPath marks the matching link active and opens its ancestor groups
	// during SSR. When empty and no item sets Active, SectionMenu falls back to
	// render.RequestURI(Ctx), the request's path and query.
	CurrentPath string
	// NoPersist disables sessionStorage persistence of the desktop rail's
	// subgroup disclosure state and scroll offset across reloads.
	NoPersist bool
	Class     string
	ID        string
	// Ctx is the request context the default words are written in; nil is English.
	Ctx context.Context
}

// SectionMenu renders the desktop rail plus the mobile trigger pill.
func SectionMenu(cfg SectionMenuConfig) render.HTML {
	if searchmode.ContentOnly(cfg.Ctx) {
		return ""
	}
	ensureSectionMenuBehavior()
	cfg, resolvedPath, match := resolveSectionMenuActiveWithMatch(cfg)
	aria := cfg.AriaLabel
	if aria == "" {
		aria = sectionsLabel.Text(cfg.Ctx)
	}
	cls := "cui-section-menu"
	if cfg.FillColumn {
		cls += " cui-section-menu--fill"
	}
	cls += swapClass("SectionMenu", "cui-section-menu", cfg.SwapAt)
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	totalItems := 0
	for _, g := range cfg.Groups {
		totalItems += len(g.Items)
	}
	var b strings.Builder
	b.Grow(512 + len(cfg.Groups)*256 + totalItems*128)
	b.WriteString(`<nav aria-label="`)
	b.WriteString(render.Escape(aria))
	b.WriteString(`" class="`)
	b.WriteString(render.Escape(cls))
	b.WriteByte('"')
	if cfg.ID != "" {
		b.WriteString(` id="`)
		b.WriteString(render.Escape(cfg.ID))
		b.WriteByte('"')
	}
	b.WriteString(` data-cui-comp="cui-section-menu">`)
	if cfg.DrawerName != "" {
		b.WriteString(string(sectionMenuTrigger(cfg)))
	}
	b.WriteString(`<div class="cui-section-menu__rail">`)
	if cfg.Filter {
		b.WriteString(string(sectionMenuFilter(cfg)))
	}
	writeSectionMenuBody(&b, cfg, true, resolvedPath, match)
	b.WriteString(`</div></nav>`)
	return sectionMenuStyle.WrapHTML(render.Raw(b.String()))
}

func sectionMenuTrigger(cfg SectionMenuConfig) render.HTML {
	pill := SheetPillConfig{Name: triggerLabel(cfg), Opens: cfg.DrawerName, Inline: cfg.InlineTrigger, SwapAt: cfg.SwapAt}
	if it, g, ok := activeItem(cfg); ok {
		pill.Label, pill.Detail = it.Label, g
	}
	return SheetPill(pill)
}

func triggerLabel(cfg SectionMenuConfig) string {
	if cfg.TriggerLabel == "" {
		return menuLabel.Text(cfg.Ctx)
	}
	return cfg.TriggerLabel
}

func activeItem(cfg SectionMenuConfig) (SectionItem, string, bool) {
	if cfg.Lead != nil && cfg.Lead.marked() {
		return *cfg.Lead, "", true
	}
	for _, g := range cfg.Groups {
		for _, it := range g.Items {
			if it.marked() {
				return it, g.Label, true
			}
		}
	}
	return SectionItem{}, "", false
}

// marked reports whether it renders as the current page: Active, unless its href names no page
// the matcher would mark (sectionMenuLinksAPage): one the link renders without (urlsafe refuses
// /a\b), a fragment once its ends are trimmed (" #sec") or blank ("   "). Marked there, the link
// stood beside the one the matcher, which skips it, would have chosen, and hydration lit that one
// too: two current pages.
func (it SectionItem) marked() bool {
	return it.Active && (it.Href == "" || sectionMenuLinksAPage(it.Href))
}

func sectionMenuFilter(cfg SectionMenuConfig) render.HTML {
	ph := cfg.FilterPlaceholder
	if ph == "" {
		ph = filterLabel.Text(cfg.Ctx)
	}
	field := searchfield.Field{
		Class:       "cui-section-menu__filter-input",
		Label:       ph,
		Placeholder: ph,
		SafeAttrs: html.Attrs{
			"autocomplete": "off",
			"spellcheck":   "false",
			"enterkeyhint": "search",
		},
	}
	return html.Div(html.DivConfig{Class: "cui-section-menu__filter"},
		render.Raw(`<svg class="cui-section-menu__filter-icon" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true"><circle cx="11" cy="11" r="7"/><line x1="20" y1="20" x2="16.5" y2="16.5"/></svg>`),
		field.Render(),
	)
}

// SectionMenuDrawer returns the mobile sheet widget for a SectionMenu, a preset.BottomSheet
// (backdrop + click-outside / Escape / drag-down close + scroll lock + focus trap) carrying the
// same menu body.
func SectionMenuDrawer(cfg SectionMenuConfig) *widget.Builder {
	return sectionMenuDrawer(cfg, nil)
}

// SectionMenuDrawerFunc is SectionMenuDrawer for a menu whose items change after startup: build
// runs on every render of the sheet, with the request's context, so the sheet lists what the rail
// beside it lists on the same request.
func SectionMenuDrawerFunc(build func(ctx context.Context) SectionMenuConfig) *widget.Builder {
	if build == nil {
		panic("interactive: SectionMenuDrawerFunc: build is nil")
	}
	return sectionMenuDrawer(build(context.Background()), build)
}

func sectionMenuDrawer(cfg SectionMenuConfig, build func(context.Context) SectionMenuConfig) *widget.Builder {
	ensureSectionMenuBehavior()
	if cfg.DrawerName == "" {
		panic("interactive: SectionMenuDrawer requires cfg.DrawerName")
	}
	return preset.BottomSheet(cfg.DrawerName).
		Hidden().
		LabelledBy(sheetTitleID(cfg)).
		Slot("body", sectionMenuDrawerSlot{cfg: cfg, resolve: build})
}

func sheetTitleID(cfg SectionMenuConfig) string { return cfg.DrawerName + "-title" }

type sectionMenuDrawerSlot struct {
	cfg     SectionMenuConfig
	resolve func(context.Context) SectionMenuConfig
}

func (s sectionMenuDrawerSlot) Render() render.HTML { return s.RenderCtx(s.cfg.Ctx) }

// RenderCtx renders the sheet in the locale of the request showing it: the slot is mounted once, so
// the context it was built with is no reader's.
func (s sectionMenuDrawerSlot) RenderCtx(ctx context.Context) render.HTML {
	if s.resolve != nil {
		rctx := ctx
		if rctx == nil {
			rctx = context.Background()
		}
		name := s.cfg.DrawerName
		s.cfg = s.resolve(rctx)
		s.cfg.DrawerName = name
	}
	if ctx != nil {
		s.cfg.Ctx = ctx
	}
	cfg, resolvedPath, match := resolveSectionMenuActiveWithMatch(s.cfg)
	top := []render.HTML{sheetHead(cfg.Ctx, triggerLabel(cfg), sheetTitleID(cfg),
		map[string]string{"data-cui-action": "close"})}
	cls := "cui-section-menu cui-section-menu--drawer cui-slot-scroll"
	if cfg.Filter {
		top = append(top, sectionMenuFilter(cfg))
		cls += " cui-section-menu--filter cui-slot-fill"
	}
	aria := cfg.AriaLabel
	if aria == "" {
		aria = sectionsLabel.Text(cfg.Ctx)
	}
	return sectionMenuStyle.WrapHTML(render.Tag("nav",
		map[string]string{"class": cls, "aria-label": aria},
		sectionMenuDrawerStyle.WrapHTML(html.Div(html.DivConfig{Class: "cui-section-menu__sheet-top"}, top...)),
		sectionMenuBody(cfg, false, resolvedPath, match),
	))
}

var _ component.Component = sectionMenuDrawerSlot{}

func sectionMenuBarePath(p string) string {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	p = sectionMenuPathEscape(p)
	if len(p) > 1 {
		p = strings.TrimSuffix(p, "/")
	}
	return p
}

func sectionMenuPathEscape(p string) string { return sectionMenuEscape(p, "\"<>`{}|^") }

func sectionMenuQueryEscape(q string) string { return sectionMenuEscape(q, "\"#<>'") }

func sectionMenuNeedsEscape(s, set string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c >= 0x7f || strings.IndexByte(set, c) >= 0 {
			return true
		}
	}
	return false
}

func sectionMenuEscape(s, set string) string {
	if !sectionMenuNeedsEscape(s, set) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c > ' ' && c < 0x7f && strings.IndexByte(set, c) < 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte("0123456789ABCDEF"[c>>4])
		b.WriteByte("0123456789ABCDEF"[c&15])
	}
	return b.String()
}

func sectionMenuLinksAPage(href string) bool {
	t := sectionMenuTrim(href)
	return t != "" && t[0] != '#' && urlsafe.OK(href, urlsafe.Anchor)
}

func sectionMenuTrim(href string) string {
	return strings.TrimFunc(href, func(r rune) bool { return r <= ' ' })
}

func sectionMenuResolve(origin, base, href string) (u string, external bool) {
	href, _, _ = strings.Cut(sectionMenuTrim(href), "#")
	path, query, hasQuery := strings.Cut(href, "?")
	path = strings.ReplaceAll(path, "\\", "/")
	if local, ok := sectionMenuLocal(origin, path); ok {
		path = local
	} else if strings.HasPrefix(path, "//") || sectionMenuHasScheme(path) {
		return href, true
	}
	basePath, _, _ := strings.Cut(base, "#")
	basePath, baseQuery, baseHasQuery := strings.Cut(basePath, "?")
	switch {
	case path == "" && !hasQuery:
		path, query, hasQuery = basePath, baseQuery, baseHasQuery
	case path == "":
		path = basePath
	case path[0] != '/':
		path = basePath[:strings.LastIndexByte(basePath, '/')+1] + path
	}
	path = sectionMenuRemoveDots(path)
	if hasQuery {
		return path + "?" + query, false
	}
	return path, false
}

func sectionMenuLocal(origin, p string) (path string, ok bool) {
	originScheme, _, _ := strings.Cut(origin, "://")
	scheme := originScheme
	rest, relative := strings.CutPrefix(p, "//")
	if !relative {
		s, after, hasColon := strings.Cut(p, ":")
		if !hasColon || !sectionMenuHasScheme(p) {
			return "", false
		}
		if !strings.HasPrefix(after, "//") {
			if origin != "" && strings.EqualFold(s, originScheme) {
				return after, true
			}
			return "", false
		}
		scheme, rest = s, after[2:]
	}
	if strings.EqualFold(scheme, "http") || strings.EqualFold(scheme, "https") {
		rest = strings.TrimLeft(rest, "/")
	}
	host, path, _ := strings.Cut(rest, "/")
	if i := strings.LastIndexByte(host, '@'); i >= 0 {
		host = host[i+1:]
	}
	if origin == "" || sectionMenuOrigin(scheme, host) != origin {
		return "", false
	}
	return "/" + path, true
}

func sectionMenuOrigin(scheme, host string) string {
	scheme, host = strings.ToLower(scheme), strings.ToLower(host)
	def := map[string]string{"http": "80", "https": "443"}[scheme]
	if def == "" {
		return ""
	}
	host, ok := sectionMenuHostPort(host, def)
	if !ok || host == "" {
		return ""
	}
	return scheme + "://" + host
}

func sectionMenuHostName(name string) (string, bool) {
	if name == "" {
		return "", false
	}
	if strings.HasPrefix(name, "[") && strings.HasSuffix(name, "]") {
		addr, err := netip.ParseAddr(name[1 : len(name)-1])
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return "", false
		}
		return "[" + addr.String() + "]", true
	}
	decoded, ok := sectionMenuDecodeHost(name)
	if !ok {
		return "", false
	}
	return sectionMenuNormalizeIPv4(decoded)
}

var (
	sectionMenuIDNAOnce sync.Once
	sectionMenuIDNAVal  *idna.Profile
)

func sectionMenuIDNAProfile() *idna.Profile {
	sectionMenuIDNAOnce.Do(func() {
		sectionMenuIDNAVal = idna.New(idna.MapForLookup())
	})
	return sectionMenuIDNAVal
}

func sectionMenuDecodeHost(name string) (string, bool) {
	decoded, err := url.PathUnescape(name)
	if err != nil || decoded == "" {
		return "", false
	}
	ascii, err := sectionMenuIDNAProfile().ToASCII(decoded)
	if err != nil || ascii == "" {
		return "", false
	}
	ascii = strings.ToLower(ascii)
	for i := 0; i < len(ascii); i++ {
		c := ascii[i]
		if c <= ' ' || c == 0x7f || strings.IndexByte(":[]/?#@\\%<>^|", c) >= 0 {
			return "", false
		}
	}
	return ascii, true
}

func sectionMenuNormalizeIPv4(host string) (string, bool) {
	parts := strings.Split(host, ".")
	if len(parts) > 1 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	if _, _, isNum := sectionMenuIPv4Number(parts[len(parts)-1]); !isNum {
		return host, true
	}
	if len(parts) > 4 {
		return "", false
	}
	var vals [4]uint64
	for i, part := range parts {
		v, valid, isNum := sectionMenuIPv4Number(part)
		if !isNum || !valid {
			return "", false
		}
		vals[i] = v
	}
	last := len(parts) - 1
	for i := 0; i < last; i++ {
		if vals[i] > 255 {
			return "", false
		}
	}
	shift := uint((4 - len(parts)) * 8)
	if vals[last] >= uint64(1)<<(shift+8) {
		return "", false
	}
	ip := vals[last]
	for i := 0; i < last; i++ {
		ip += vals[i] << uint((3-i)*8)
	}
	b := [4]byte{byte(ip >> 24), byte(ip >> 16), byte(ip >> 8), byte(ip)}
	return netip.AddrFrom4(b).String(), true
}

func sectionMenuIPv4Number(part string) (v uint64, valid, isNum bool) {
	if part == "" {
		return 0, false, false
	}
	base, digits := 10, part
	if strings.HasPrefix(part, "0x") {
		base, digits = 16, part[2:]
		if digits == "" {
			return 0, true, true
		}
	} else if len(part) > 1 && part[0] == '0' {
		base, digits = 8, part[1:]
	}
	for i := 0; i < len(digits); i++ {
		if !sectionMenuDigitInBase(digits[i], base) {
			return 0, false, base == 8 && sectionMenuAllDigits(digits)
		}
	}
	n, err := strconv.ParseUint(digits, base, 64)
	return n, err == nil, true
}

func sectionMenuAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func sectionMenuDigitInBase(c byte, base int) bool {
	if c >= '0' && c <= '7' {
		return true
	}
	if base >= 10 && (c == '8' || c == '9') {
		return true
	}
	return base == 16 && c >= 'a' && c <= 'f'
}

func sectionMenuHostPort(host, def string) (string, bool) {
	name, port, hasPort := host, "", false
	if i := strings.LastIndexByte(host, ':'); i >= 0 && !strings.Contains(host[i:], "]") {
		name, port, hasPort = host[:i], host[i+1:], true
	}
	name, ok := sectionMenuHostName(name)
	if !ok {
		return "", false
	}
	if !hasPort || port == "" {
		return name, true
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return "", false
	}
	if p := strconv.FormatUint(n, 10); p != def {
		return name + ":" + p, true
	}
	return name, true
}

func sectionMenuRequestOrigin(ctx context.Context) string {
	scheme, host, _ := strings.Cut(render.RequestOrigin(ctx), "://")
	return sectionMenuOrigin(scheme, host)
}

func sectionMenuHasScheme(p string) bool {
	i := strings.IndexByte(p, ':')
	if i < 1 {
		return false
	}
	if c := p[0] | 0x20; c < 'a' || c > 'z' {
		return false
	}
	for j := 1; j < i; j++ {
		if !sectionMenuSchemeByte(p[j]) {
			return false
		}
	}
	return true
}

func sectionMenuSchemeByte(c byte) bool {
	l := c | 0x20
	return l >= 'a' && l <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'
}

func sectionMenuRemoveDots(p string) string {
	if strings.HasPrefix(p, "/") &&
		!strings.Contains(p, "/.") &&
		!strings.Contains(p, "%2e") &&
		!strings.Contains(p, "%2E") {
		return p
	}
	segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
	out := make([]string, 0, len(segs))
	for i, s := range segs {
		last := i == len(segs)-1
		switch strings.ToLower(strings.ReplaceAll(strings.ToLower(s), "%2e", ".")) {
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
			if last {
				out = append(out, "")
			}
		case ".":
			if last {
				out = append(out, "")
			}
		default:
			out = append(out, s)
		}
	}
	return "/" + strings.Join(out, "/")
}

func sectionMenuURLKey(origin, base, href string) string {
	u, external := sectionMenuResolve(origin, base, href)
	if external {
		return u
	}
	path, query, _ := strings.Cut(u, "?")
	if query = sectionMenuQueryEscape(query); query != "" {
		return sectionMenuBarePath(path) + "?" + query
	}
	return sectionMenuBarePath(path)
}

func sectionMenuMatcher(cfg SectionMenuConfig, currentPath string) func(href string) (match, exact bool) {
	if i := strings.IndexByte(currentPath, '#'); i >= 0 {
		currentPath = currentPath[:i]
	}
	origin := sectionMenuRequestOrigin(cfg.Ctx)
	cur := sectionMenuURLKey(origin, currentPath, currentPath)
	bare, _, _ := strings.Cut(cur, "?")
	strip := false
	sectionMenuEachHref(cfg, func(href string) {
		if p, _, ok := strings.Cut(sectionMenuURLKey(origin, currentPath, href), "?"); ok && p == bare && sectionMenuLinksAPage(href) {
			strip = true
		}
	})
	return func(href string) (bool, bool) {
		if currentPath == "" || !sectionMenuLinksAPage(href) {
			return false, false
		}
		k := sectionMenuURLKey(origin, currentPath, href)
		if k == cur {
			return true, true
		}
		return !strings.Contains(k, "?") && !strip && k == bare, false
	}
}

// sectionMenuEachHref visits every link the menu renders, in document order.
func sectionMenuEachHref(cfg SectionMenuConfig, visit func(string)) {
	if cfg.Lead != nil {
		visit(cfg.Lead.Href)
	}
	for _, g := range cfg.Groups {
		visit(g.Href)
		for _, it := range g.Items {
			visit(it.Href)
		}
	}
}

func resolveSectionMenuActive(cfg SectionMenuConfig) (SectionMenuConfig, string) {
	resolved, path, _ := resolveSectionMenuActiveWithMatch(cfg)
	return resolved, path
}

func resolveSectionMenuActiveWithMatch(cfg SectionMenuConfig) (SectionMenuConfig, string, func(string) (bool, bool)) {
	path := cfg.CurrentPath
	if path == "" {
		path = render.RequestURI(cfg.Ctx)
	}
	if _, _, hasActive := activeItem(cfg); hasActive || path == "" {
		return cfg, path, nil
	}
	match := sectionMenuMatcher(cfg, path)
	// The exact URL first: on /orders?status=open the "Open" link is current, not an earlier
	// link to the same screen.
	for _, wantExact := range []bool{true, false} {
		hit := func(href string) bool { ok, exact := match(href); return ok && exact == wantExact }
		if marked, ok := markSectionMenuActive(cfg, hit); ok {
			return marked, path, match
		}
	}
	return cfg, path, match
}

// markSectionMenuActive marks the first link hit accepts, lead first, on copies of the slices it
// changes, so the caller's config is never mutated.
func markSectionMenuActive(cfg SectionMenuConfig, hit func(href string) bool) (SectionMenuConfig, bool) {
	if cfg.Lead != nil && hit(cfg.Lead.Href) {
		lead := *cfg.Lead
		lead.Active = true
		cfg.Lead = &lead
		return cfg, true
	}
	for gi, g := range cfg.Groups {
		for ii, it := range g.Items {
			if !hit(it.Href) {
				continue
			}
			groups := append([]SectionGroup(nil), cfg.Groups...)
			items := append([]SectionItem(nil), g.Items...)
			items[ii].Active = true
			groups[gi].Items = items
			cfg.Groups = groups
			return cfg, true
		}
	}
	return cfg, false
}

func sectionMenuScope(cfg SectionMenuConfig) string {
	switch {
	case cfg.ID != "":
		return cfg.ID
	case cfg.DrawerName != "":
		return cfg.DrawerName
	case cfg.AriaLabel != "":
		return cfg.AriaLabel
	default:
		return "nav"
	}
}

func sectionMenuBody(cfg SectionMenuConfig, rail bool, resolvedPath string, match func(string) (bool, bool)) render.HTML {
	totalItems := 0
	for _, g := range cfg.Groups {
		totalItems += len(g.Items)
	}
	var b strings.Builder
	b.Grow(256 + len(cfg.Groups)*256 + totalItems*128)
	writeSectionMenuBody(&b, cfg, rail, resolvedPath, match)
	return render.Raw(b.String())
}

func writeSectionMenuBody(b *strings.Builder, cfg SectionMenuConfig, rail bool, resolvedPath string, match func(string) (bool, bool)) {
	scope := ""
	if rail && !cfg.NoPersist {
		scope = sectionMenuScope(cfg)
	}
	b.WriteString(`<div class="cui-section-menu__body"`)
	if scope != "" {
		b.WriteString(` data-cui-scroll-persist="sm:`)
		b.WriteString(render.Escape(scope))
		b.WriteByte('"')
	}
	b.WriteByte('>')
	if cfg.Lead != nil {
		writeSectionMenuLink(b, *cfg.Lead, "cui-section-menu__lead")
	}
	// One current link per menu: a lead or item mark wins over every group heading, and among
	// the headings the first that matches wins, the rule the activelink module keeps after
	// hydration.
	_, _, claimed := activeItem(cfg)
	getMatch := func() func(string) (bool, bool) {
		if match == nil {
			match = sectionMenuMatcher(cfg, resolvedPath)
		}
		return match
	}
	for _, g := range cfg.Groups {
		writeSectionMenuGroup(b, cfg.Ctx, g, rail, scope, getMatch, &claimed)
	}
	if cfg.Filter {
		empty := cfg.FilterEmpty
		if empty == "" {
			empty = noMatches.Text(cfg.Ctx)
		}
		b.WriteString(`<p class="cui-section-menu__empty" hidden="" role="status">`)
		b.WriteString(render.Escape(empty))
		b.WriteString(`</p>`)
	}
	b.WriteString(`</div>`)
}

func groupHasActiveItem(g SectionGroup) bool {
	for _, it := range g.Items {
		if it.marked() {
			return true
		}
	}
	return false
}

func writeSectionMenuItems(b *strings.Builder, g SectionGroup, scope string) {
	b.WriteString(`<ul class="cui-section-menu__list" role="list">`)
	for start := 0; start < len(g.Items); {
		name := g.Items[start].Subgroup
		end := start + 1
		active := g.Items[start].marked()
		for end < len(g.Items) && g.Items[end].Subgroup == name {
			if g.Items[end].marked() {
				active = true
			}
			end++
		}
		if name == "" {
			writeSectionMenuListItems(b, g.Items[start:end])
		} else {
			writeSectionMenuSubgroup(b, g.Label, name, scope, active, g.Items[start:end])
		}
		start = end
	}
	b.WriteString("</ul>")
}

func writeSectionMenuListItems(b *strings.Builder, items []SectionItem) {
	for _, item := range items {
		b.WriteString(`<li class="cui-section-menu__item">`)
		writeSectionMenuLink(b, item, "cui-section-menu__link")
		b.WriteString("</li>")
	}
}

func writeSectionMenuSubgroup(b *strings.Builder, groupLabel, name, scope string, active bool, items []SectionItem) {
	b.WriteString(`<li><details class="cui-section-menu__subgroup" data-hui-disclosure=""`)
	if scope != "" {
		b.WriteString(` data-hui-disclosure-persist="sm:`)
		b.WriteString(render.Escape(scope))
		b.WriteByte(':')
		b.WriteString(render.Escape(groupLabel))
		b.WriteByte(':')
		b.WriteString(render.Escape(name))
		b.WriteByte('"')
	}
	if active {
		b.WriteString(` open=""`)
	}
	b.WriteString(`><summary>`)
	b.WriteString(render.Escape(name))
	b.WriteString(`</summary><ul class="cui-section-menu__list" role="list">`)
	writeSectionMenuListItems(b, items)
	b.WriteString(`</ul></details></li>`)
}

const sectionMenuChevronSVG = `<svg class="cui-section-menu__chevron" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="6 9 12 15 18 9"/></svg>`

func writeSectionMenuGroupLabel(b *strings.Builder, ctx context.Context, g SectionGroup, getMatch func() func(string) (bool, bool), claimed *bool) {
	if g.Eyebrow != "" {
		b.WriteString(`<span class="cui-section-menu__eyebrow">`)
		b.WriteString(render.Escape(g.Eyebrow))
		b.WriteString(`</span>`)
	}
	if g.Href != "" {
		groupActive := false
		if !*claimed {
			current, _ := getMatch()(g.Href)
			groupActive = current
			*claimed = groupActive
		}
		writeSectionMenuLink(b, SectionItem{Label: g.Label, Href: g.Href, Active: groupActive}, "cui-section-menu__group-label")
	} else {
		b.WriteString(`<span class="cui-section-menu__group-label">`)
		b.WriteString(render.Escape(g.Label))
		b.WriteString(`</span>`)
	}
	b.WriteString(`<span class="cui-section-menu__count">`)
	b.WriteString(render.Escape(i18n.Number(ctx, len(g.Items))))
	b.WriteString(`</span>`)
}

func writeSectionMenuGroup(b *strings.Builder, ctx context.Context, g SectionGroup, rail bool, scope string, getMatch func() func(string) (bool, bool), claimed *bool) {
	if rail {
		b.WriteString(`<div aria-label="`)
		b.WriteString(render.Escape(g.Label))
		b.WriteString(`" class="cui-section-menu__group" role="group"><div class="cui-section-menu__group-summary">`)
		writeSectionMenuGroupLabel(b, ctx, g, getMatch, claimed)
		b.WriteString(`</div>`)
		writeSectionMenuItems(b, g, scope)
		b.WriteString(`</div>`)
		return
	}
	open := !g.Collapsed || groupHasActiveItem(g)
	if g.Href != "" {
		b.WriteString(`<div aria-label="`)
		b.WriteString(render.Escape(g.Label))
		b.WriteString(`" class="cui-section-menu__group" role="group"><div class="cui-section-menu__group-summary">`)
		writeSectionMenuGroupLabel(b, ctx, g, getMatch, claimed)
		b.WriteString(`</div><details data-hui-disclosure=""`)
		if open {
			b.WriteString(` open=""`)
		}
		b.WriteString(`><summary aria-label="`)
		b.WriteString(render.Escape(g.Label))
		b.WriteString(`" class="cui-section-menu__group-summary">`)
		b.WriteString(sectionMenuChevronSVG)
		b.WriteString(`</summary>`)
		writeSectionMenuItems(b, g, scope)
		b.WriteString(`</details></div>`)
		return
	}
	b.WriteString(`<details class="cui-section-menu__group" data-hui-disclosure=""`)
	if open {
		b.WriteString(` open=""`)
	}
	b.WriteString(`><summary class="cui-section-menu__group-summary">`)
	writeSectionMenuGroupLabel(b, ctx, g, getMatch, claimed)
	b.WriteString(sectionMenuChevronSVG)
	b.WriteString(`</summary>`)
	writeSectionMenuItems(b, g, scope)
	b.WriteString(`</details>`)
}

func sectionMenuLink(it SectionItem, cls string) render.HTML {
	var b strings.Builder
	b.Grow(64 + len(cls) + len(it.Href) + len(it.Label))
	writeSectionMenuLink(&b, it, cls)
	return render.Raw(b.String())
}

func writeSectionMenuLink(b *strings.Builder, it SectionItem, cls string) {
	if it.Href == "" {
		panic("html: Link requires Href")
	}
	if it.Label == "" {
		panic("html: Link requires Text")
	}
	marked := it.marked()
	b.WriteString("<a")
	if marked {
		b.WriteString(` aria-current="page"`)
	}
	if cls != "" || marked {
		b.WriteString(` class="`)
		b.WriteString(render.Escape(cls))
		if marked {
			b.WriteString(" is-active")
		}
		b.WriteByte('"')
	}
	b.WriteString(` data-cui-activelink=""`)
	if urlsafe.OK(it.Href, urlsafe.Anchor) {
		b.WriteString(` href="`)
		b.WriteString(render.Escape(it.Href))
		b.WriteByte('"')
	}
	b.WriteByte('>')
	b.WriteString(render.Escape(it.Label))
	b.WriteString("</a>")
}

func mapWith(m map[string]string, k, v string) map[string]string {
	if v != "" {
		if m == nil {
			m = map[string]string{}
		}
		m[k] = v
	}
	return m
}

var (
	sectionMenuStyle       = lazyStyle{name: "cui-section-menu", fn: sectionMenuCSS}
	sectionMenuDrawerStyle = lazyStyle{name: "cui-section-menu-drawer", fn: sectionMenuDrawerCSS}
)

func sectionMenuCSS(theme style.Theme) string {
	return `[data-cui-comp="cui-section-menu"] {
  --cui-section-menu-inset: var(--ui-section-menu-inset, calc(var(--spacing-sm, 4px) * 3));
  --cui-section-menu-bg: var(--ui-section-menu-bg, var(--color-background, #fff));
  --cui-section-menu-dot-ring: color-mix(in oklab, var(--color-accent, #2563EB) 20%, transparent);
  display: block;
  font-size: var(--text-sm, 0.875rem);
}
[data-cui-comp="cui-section-menu"] [hidden]:not([hidden="until-found" i]) { display: none !important; }

/* ── Body / groups / links (shared by the rail and the sheet) ─────── */
[data-cui-comp="cui-section-menu"] .cui-section-menu__body { display: block; }
/* Links (and the lead, which reads as one) start 14px in from their
   group's header: the gap holds the current page's dot. */
[data-cui-comp="cui-section-menu"] :is(.cui-section-menu__lead, .cui-section-menu__link) {
  position: relative;
  display: block;
  padding-block: calc(var(--spacing-sm, 4px) * 1.25);
  padding-inline: calc(var(--cui-section-menu-inset) + 14px) var(--cui-section-menu-inset);
  color: var(--color-text-muted, #52525B);
  line-height: var(--leading-snug, 1.4);
  text-decoration: none;
  border-radius: var(--radii-sm, 6px);
}
[data-cui-comp="cui-section-menu"] .cui-section-menu__lead { margin-bottom: var(--spacing-sm, 4px); }
[data-cui-comp="cui-section-menu"] :is(.cui-section-menu__lead, .cui-section-menu__link):hover { color: var(--color-text, currentColor); }
[data-cui-comp="cui-section-menu"] :is(.cui-section-menu__lead, .cui-section-menu__link):is(.is-active, [aria-current="page"]) {
  color: var(--color-text, #09090B);
  font-weight: var(--font-weight-semibold, 600);
}
/* The current page's dot sits in the gap before its label, on the
   inline-start side, so a right-to-left rail draws it on the right. */
[data-cui-comp="cui-section-menu"] :is(.cui-section-menu__lead, .cui-section-menu__link)[aria-current="page"]::before {
  content: "";
  position: absolute;
  inset-inline-start: calc(var(--cui-section-menu-inset) + 1px);
  inset-block-start: 50%;
  inline-size: var(--ui-section-menu-dot, 6px);
  block-size: var(--ui-section-menu-dot, 6px);
  margin-block-start: calc(var(--ui-section-menu-dot, 6px) / -2);
  border-radius: var(--radii-full, 9999px);
  background: var(--color-accent, #2563EB);
  box-shadow: 0 0 0 calc(var(--stroke-thin, 1px) * 3) var(--cui-section-menu-dot-ring);
}
[data-cui-comp="cui-section-menu"] .cui-section-menu__group { border: 0; margin: 0; }
[data-cui-comp="cui-section-menu"] .cui-section-menu__group + .cui-section-menu__group { margin-block-start: var(--spacing-sm, 4px); }
/* The group header pins to the top of whatever scrolls the menu (the
   rail's body, the sheet) while its own links pass under it, and lets
   go when the group ends: a sticky header is held inside its group. */
[data-cui-comp="cui-section-menu"] .cui-section-menu__group-summary {
  position: sticky;
  inset-block-start: var(--cui-section-menu-head-top, 0px);
  z-index: 1;
  display: flex;
  align-items: baseline;
  gap: calc(var(--spacing-sm, 4px) * 1.5);
  cursor: pointer;
  list-style: none;
  padding: calc(var(--spacing-sm, 4px) * 3) var(--cui-section-menu-inset) calc(var(--spacing-sm, 4px) * 1.5);
  font-size: var(--text-xs, 0.75rem);
  font-weight: var(--font-weight-semibold, 600);
  letter-spacing: var(--tracking-wider, 0.08em);
  text-transform: uppercase;
  color: var(--color-text-muted, #52525B);
  background: color-mix(in oklab, var(--cui-section-menu-bg) 90%, transparent);
  -webkit-backdrop-filter: blur(6px);
  backdrop-filter: blur(6px);
  user-select: none;
}
[data-cui-comp="cui-section-menu"] .cui-section-menu__group-summary::-webkit-details-marker { display: none; }
[data-cui-comp="cui-section-menu"] summary.cui-section-menu__group-summary:hover { color: var(--color-text, currentColor); }
[data-cui-comp="cui-section-menu"] div.cui-section-menu__group-summary { cursor: default; }
[data-cui-comp="cui-section-menu"] a.cui-section-menu__group-label {
  display: flex;
  align-items: center;
  min-block-size: var(--spacing-touch-target, 44px);
  color: inherit;
  text-decoration: none;
  text-underline-offset: 0.25em;
}
[data-cui-comp="cui-section-menu"] a.cui-section-menu__group-label:is(:hover, :focus-visible) { text-decoration: underline; }
[data-cui-comp="cui-section-menu"] a.cui-section-menu__group-label:is(:hover, [aria-current="page"]) { color: var(--color-accent, #2563EB); }
[data-cui-comp="cui-section-menu"] .cui-section-menu__rail a.cui-section-menu__group-label {
  min-block-size: calc(var(--text-sm, 0.875rem) * var(--leading-snug, 1.4) + var(--spacing-sm, 4px) * 2.5);
}
[data-cui-comp="cui-section-menu"] .cui-section-menu__group-summary:has(a) { align-items: center; padding-block: 0; }
/* The group holding the current page names itself in the accent. */
[data-cui-comp="cui-section-menu"] .cui-section-menu__group:has(.cui-section-menu__link[aria-current="page"]) > .cui-section-menu__group-summary { color: var(--color-accent, #2563EB); }
[data-cui-comp="cui-section-menu"] .cui-section-menu__eyebrow { color: var(--fui-section-menu-eyebrow-color, var(--color-text-subtle, #71717A)); font-family: var(--font-mono, ui-monospace, monospace); letter-spacing: 0; }
[data-cui-comp="cui-section-menu"] .cui-section-menu__group-label { flex: 1; min-width: 0; }
[data-cui-comp="cui-section-menu"] .cui-section-menu__count {
  font-family: var(--font-mono, ui-monospace, monospace);
  font-weight: var(--font-weight-normal, 400);
  letter-spacing: 0;
  color: var(--color-text-subtle, #71717A);
  font-variant-numeric: tabular-nums;
}
[data-cui-comp="cui-section-menu"] .cui-section-menu__chevron {
  align-self: center;
  transition: transform var(--duration-fast, 150ms) var(--easing-ease-in-out, ease);
  opacity: var(--ui-section-menu-chevron-opacity, 0.7);
}
[data-cui-comp="cui-section-menu"] details[open] > .cui-section-menu__group-summary .cui-section-menu__chevron {
  transform: rotate(180deg);
}
@media (prefers-reduced-motion: reduce) {
  [data-cui-comp="cui-section-menu"] .cui-section-menu__chevron { transition: none; }
}
[data-cui-comp="cui-section-menu"] .cui-section-menu__list {
  list-style: none;
  margin: 0;
  padding: 0 0 var(--spacing-sm, 4px);
}
[data-cui-comp="cui-section-menu"] .cui-section-menu__subgroup > summary {
  cursor: pointer;
  padding: var(--spacing-sm) var(--cui-section-menu-inset);
  font-weight: var(--font-weight-medium, 500);
  line-height: var(--leading-snug, 1.4);
}
[data-cui-comp="cui-section-menu"] .cui-section-menu__subgroup > summary::marker { color: var(--color-text-subtle); }
[data-cui-comp="cui-section-menu"] .cui-section-menu__subgroup > ul { padding-inline-start: var(--spacing-md); }
@media (pointer: coarse) {
  [data-cui-comp="cui-section-menu"] .cui-section-menu__subgroup > summary,
  [data-cui-comp="cui-section-menu"] .cui-section-menu__subgroup .cui-section-menu__link {
    min-block-size: var(--spacing-touch-target, 44px);
    padding-block: var(--spacing-md);
  }
}

/* ── Filter ───────────────────────────────────────────────────────── */
/* The input is the box, with the icon laid over its start, so the
   focused element draws its own ring. */
[data-cui-comp="cui-section-menu"] .cui-section-menu__filter {
  position: relative;
  display: flex;
  margin-inline: calc(var(--cui-section-menu-inset) - 4px);
  color: var(--color-text-subtle, #71717A);
}
[data-cui-comp="cui-section-menu"] .cui-section-menu__filter-icon {
  position: absolute;
  inset-inline-start: calc(var(--spacing-sm, 4px) * 2.5);
  inset-block-start: 50%;
  translate: 0 -50%;
  pointer-events: none;
}
[data-cui-comp="cui-section-menu"] .cui-section-menu__filter-input {
  flex: 1;
  min-width: 0;
  box-sizing: border-box;
  block-size: calc(var(--spacing-sm, 4px) * 9);
  padding-inline: calc(var(--spacing-sm, 4px) * 8) var(--spacing-md, 8px);
  border: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);
  border-radius: var(--radii-md, 8px);
  background: var(--color-background, #fff);
  color: var(--color-text, currentColor);
  outline: none;
}
` + style.TextControlCSS(`[data-cui-comp="cui-section-menu"] .cui-section-menu__filter-input`, theme) + `
[data-cui-comp="cui-section-menu"] .cui-section-menu__filter-input:focus-visible {
  border-color: var(--color-accent, #2563EB);
  box-shadow: 0 0 0 calc(var(--stroke-thin, 1px) * 3) var(--cui-section-menu-dot-ring);
}
[data-cui-comp="cui-section-menu"] .cui-section-menu__filter-input::placeholder { color: var(--color-text-subtle, #71717A); opacity: 1; }
[data-cui-comp="cui-section-menu"] .cui-section-menu__mark {
  background: color-mix(in oklab, var(--color-accent, #2563EB) 16%, transparent);
  color: inherit;
  border-radius: calc(var(--radii-sm, 6px) / 3);
}
[data-cui-comp="cui-section-menu"] .cui-section-menu__empty {
  margin: 0;
  padding: var(--spacing-md, 8px) var(--cui-section-menu-inset);
  color: var(--color-text-muted, #52525B);
}

/* ── Desktop rail (at or above the swap width; SwapAt picks it, 900px
      by default; the pill hides itself there): a sticky column with every
      group expanded. The filter stays put above a body that scrolls,
      so the group headers pin to the body's top. The sheet is never
      opened there. Generated per swap width by sectionMenuSwap.css. ── */` + sectionMenuSwapCSS()
}

func sectionMenuDrawerCSS(_ style.Theme) string {
	return `[data-cui-comp="cui-section-menu"].cui-section-menu--drawer .cui-section-menu__group + .cui-section-menu__group { margin-block-start: 0; }
[data-cui-comp="cui-section-menu"].cui-section-menu--drawer .cui-section-menu__group-summary {
  min-block-size: var(--spacing-touch-target, 44px);
  align-items: center;
  padding-block: 0;
  padding-inline-end: 0;
}
[data-cui-comp="cui-section-menu"].cui-section-menu--drawer .cui-section-menu__chevron { flex: 0 0 var(--spacing-touch-target, 44px); }
[data-cui-comp="cui-section-menu"] .cui-section-menu__group:has(> details:not([hidden])) > .cui-section-menu__group-summary {
  margin-inline-end: var(--spacing-touch-target, 44px);
  padding-inline-end: calc(var(--spacing-sm, 4px) * 1.5);
}
[data-cui-comp="cui-section-menu"] .cui-section-menu__group > details { margin-block-start: calc(-1 * var(--spacing-touch-target, 44px)); }
[data-cui-comp="cui-section-menu"] .cui-section-menu__group > details > summary {
  margin-inline-start: auto;
  padding: 0;
  inline-size: var(--spacing-touch-target, 44px);
  block-size: var(--spacing-touch-target, 44px);
  justify-content: center;
}
/* ── Sheet: a top bar (title, close, filter) pinned over the groups,
      whose headers pin under it. The nav is the sheet's scroller
      (.cui-slot-scroll), so the bar sits at its top edge and never
      moves. The bar's height is fixed so the headers know where to
      stop: the title row, plus the filter box and its gap when there
      is one. ─────────────────────────────────────────────────────── */
[data-cui-comp="cui-section-menu"].cui-section-menu--drawer {
  --cui-section-menu-head-top: calc(var(--ui-sheet-close-size, 36px) + var(--spacing-md, 8px));
  --cui-section-menu-bg: var(--ui-section-menu-bg, var(--color-surface, #fff));
}
[data-cui-comp="cui-section-menu"].cui-section-menu--drawer.cui-section-menu--filter { --cui-section-menu-head-top: calc(var(--ui-sheet-close-size, 36px) + var(--spacing-sm, 4px) * 9 + var(--spacing-md, 8px) * 2); }
[data-cui-comp="cui-section-menu"] .cui-section-menu__sheet-top {
  position: sticky;
  inset-block-start: 0;
  z-index: 2;
  display: flex;
  flex-direction: column;
  gap: var(--spacing-md, 8px);
  box-sizing: border-box;
  block-size: var(--cui-section-menu-head-top);
  padding-block-end: var(--spacing-md, 8px);
  background: var(--cui-section-menu-bg);
  --ui-sheet-head-inset: var(--cui-section-menu-inset);
}`
}

func sectionMenuSwapCSS() string {
	var b strings.Builder
	b.WriteString(`
[data-cui-comp="cui-section-menu"] .cui-section-menu__rail {
  display: flex;
  flex-direction: column;
  gap: var(--spacing-md, 8px);
  position: sticky;
  inset-block-start: calc(var(--ui-sticky-top, 0px) + var(--fui-section-menu-top, 1rem));
  align-self: start;
  max-height: calc(100vh - var(--ui-sticky-top, 0px) - var(--fui-section-menu-top, 1rem) - var(--spacing-md, 8px));
  max-height: calc(100dvh - var(--ui-sticky-top, 0px) - var(--fui-section-menu-top, 1rem) - var(--spacing-md, 8px));
}
[data-cui-comp="cui-section-menu"] .cui-section-menu__rail .cui-section-menu__filter { flex: 0 0 auto; }
[data-cui-comp="cui-section-menu"] .cui-section-menu__rail > .cui-section-menu__body {
  flex: 1 1 auto;
  min-block-size: 0;
  overflow-y: auto;
  overscroll-behavior: contain;
  scrollbar-width: thin;
}
[data-cui-comp="cui-section-menu"].cui-section-menu--fill .cui-section-menu__rail {
  position: static;
  padding-block: var(--spacing-lg, 16px) 0;
  flex: 1 1 auto;
  min-block-size: 0;
  max-height: none;
}
[data-cui-comp="cui-section-menu"].cui-section-menu--fill .cui-section-menu__rail > .cui-section-menu__body { padding-block-end: var(--spacing-xl, 24px); }`)
	for _, w := range swapWidths {
		root := swapScope(`[data-cui-comp="cui-section-menu"]`, "cui-section-menu", w.w)
		b.WriteString(sectionMenuSwap{root, w.maxw, w.minw}.css())
	}
	return b.String()
}

type sectionMenuSwap struct{ root, maxw, minw string }

func (w sectionMenuSwap) css() string {
	return strings.NewReplacer("ROOT", w.root, "MAXW", w.maxw, "MINW", w.minw).Replace(`
@media (max-width: MAXW) {
  ROOT .cui-section-menu__rail { display: none; }
}
@media (min-width: MINW) {
  :where(ROOT).cui-section-menu--fill { display: flex; flex-direction: column; block-size: 100%; box-sizing: border-box; --cui-section-menu-inset: var(--ui-section-menu-inset, var(--spacing-lg, 16px)); --cui-section-menu-bg: var(--ui-section-menu-bg, var(--color-surface, #fff)); }
}`)
}
