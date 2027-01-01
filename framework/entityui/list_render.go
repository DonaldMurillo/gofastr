package entityui

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strings"

	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/dsl"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	fwpagination "github.com/DonaldMurillo/gofastr/framework/pagination"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/listfilter"
)

func (b *ListBuilder) render(ctx context.Context) (render.HTML, error) {
	m, err := b.ui.meta(b.entity)
	if err != nil {
		return "", err
	}
	ctx = m.withTranslator(ctx)
	if !canRead(ctx, m.ch) {
		return accessDenied(ctx, b.title(ctx, m), m.plural(ctx), b.headingLevel()), nil
	}
	if err := b.claimKey(ctx, m.name); err != nil {
		return "", err
	}
	if m.ext.List != nil {
		return b.renderReplacementList(ctx, m)
	}
	s, read, err := b.state(ctx, m)
	if err != nil {
		return "", err
	}
	total, countErr := m.countRows(ctx, read)
	known := countErr == nil
	if countErr != nil {
		slog.WarnContext(ctx, "entityui: count", "entity", m.name, "error", countErr)
	}
	page := clampPage(s.page, total, s.limit, known)
	listOpts := read
	listOpts.Sorts, listOpts.Limit, listOpts.Offset = s.sorts, s.limit, fwpagination.OffsetForPage(page, s.limit)
	rows, err := m.listRows(ctx, listOpts)
	if err != nil {
		return listLoadFailed(ctx, m), nil
	}
	b.prepareRows(ctx, s, rows, listOpts)
	if b.embedded {
		return b.embeddedBody(ctx, s, rows, total, known, page), nil
	}
	return b.renderFullBody(ctx, s, rows, total, known, page), nil
}

func (b *ListBuilder) claimKey(ctx context.Context, name string) error {
	if b.key != "" && !entity.ValidKey(b.key) {
		return fmt.Errorf("entityui: entity %q: list key %q is not a key (lowercase ASCII slug)", name, b.key)
	}
	if !claimListKey(ctx, b.key) {
		return fmt.Errorf("entityui: entity %q: list key %q is already taken by another list on this page; two lists each need their own key", name, b.key)
	}
	return nil
}

func (b *ListBuilder) renderReplacementList(ctx context.Context, m *meta) (render.HTML, error) {
	cctx := asCaller(ctx)
	comp, err := m.ext.List(ListContext{Ctx: cctx, UI: b.ui, Entity: m.name})
	if err != nil {
		return "", err
	}
	if comp == nil {
		return "", fmt.Errorf("entityui: entity %q: replaced list returned no component", m.name)
	}
	return component.SafeRenderCtx(cctx, comp)
}

func listLoadFailed(ctx context.Context, m *meta) render.HTML {
	return ui.Callout(ui.CalloutConfig{
		Title: i18nui.EntityLoadFailed.Text(ctx, map[string]any{"entity": m.plural(ctx)}), Variant: ui.StatusDanger,
	}, render.Text(i18nui.EntitySlotFailedBody.Text(ctx)))
}

func (b *ListBuilder) prepareRows(ctx context.Context, s *listState, rows []map[string]any, listOpts crud.ListOptions) {
	m := s.m
	b.ui.pageTitles(ctx, s, rows)
	if len(rows) > 0 && !b.embedded && !b.noLinks && !s.deletedView {
		b.ui.checkRecordScreen(ctx, m.name, s.base, m.idPath(m.rowID(rows[0])))
	}
	if !b.inlineEdit || s.deletedView || b.top || !m.hasAPI {
		return
	}
	raw, err := m.listRowsUnhooked(ctx, listOpts)
	if err != nil {
		return
	}
	s.rawRows = make(map[string]map[string]any, len(raw))
	for _, r := range raw {
		s.rawRows[m.rowID(r)] = r
	}
}

func (b *ListBuilder) renderFullBody(ctx context.Context, s *listState, rows []map[string]any, total int, known bool, page int) render.HTML {
	lb := b.bulkFor(ctx, s)
	tabs := b.viewTabs(ctx, s, total, known)
	body := []render.HTML{b.header(ctx, s, total, known, b.counts && tabs != "")}
	if tabs != "" {
		body = append(body, tabs)
	}
	if s.savedGone {
		body = append(body, savedGoneWarning(ctx))
	}
	if s.filterBad {
		body = append(body, listfilter.Warning(ctx))
	}
	facets := b.facetControls(ctx, s)
	if tb := b.toolbar(ctx, s, facets); tb != "" {
		body = append(body, tb)
	}
	if chips := filterChips(ctx, s, facets); chips != "" {
		body = append(body, chips)
	}
	return render.Join(append(body, b.renderListData(ctx, s, lb, rows, total, known, page)...)...)
}

func (b *ListBuilder) renderListData(ctx context.Context, s *listState, lb *listBulk, rows []map[string]any, total int, known bool, page int) []render.HTML {
	var bar render.HTML
	if lb != nil {
		bar = b.bulkBar(ctx, s, lb, rows, total, known)
	}
	switch {
	case s.as == "cards":
		if bar != "" {
			return []render.HTML{bar, b.cards(ctx, s, rows, total, known, page)}
		}
		return []render.HTML{b.cards(ctx, s, rows, total, known, page)}
	case bar != "":
		var copyURL string
		if bulkOn(s.m) && len(b.where) == 0 && s.savedID == "" && !s.deletedView {
			copyURL = s.m.api + "/_export.csv"
		}
		sel := lb.sel
		sel.Bar, sel.Body, sel.Copy = bar, b.table(ctx, s, lb, rows, total, known, page), copyURL
		return []render.HTML{ui.Selection(sel)}
	default:
		return []render.HTML{b.table(ctx, s, lb, rows, total, known, page)}
	}
}

func (b *ListBuilder) narrow(ctx context.Context, s *listState) error {
	m := s.m
	if s.refusedRel == nil {
		s.refusedRel = b.ui.refusedRelations(ctx, m)
	}
	viewKey, err := viewKeyOf(ctx, m, b, s.q)
	if err != nil {
		return err
	}
	s.view = viewKey
	s.implicitView, _ = viewKeyOf(ctx, m, b, url.Values{})
	if s.viewPred, err = viewPredicate(ctx, m, viewKey); err != nil {
		return err
	}
	if s.viewSorts, err = viewSorts(m, viewKey); err != nil {
		return err
	}
	if len(m.e.Config.SearchFields) > 0 {
		s.search = strings.TrimSpace(s.q.Get(s.p.q))
	}
	b.parseListFilter(ctx, s)
	return nil
}

func (b *ListBuilder) parseListFilter(ctx context.Context, s *listState) {
	m := s.m
	text := strings.TrimSpace(s.q.Get(s.p.filter))
	if !s.q.Has(s.p.filter) && s.savedFilter != "" {
		text = s.savedFilter
	}
	if s.q.Has(s.p.rowF) {
		text = composeFilter(rowTermsFor(m, s.refusedRel, s.q[s.p.rowF], s.q[s.p.rowO], s.q[s.p.rowV]), strings.TrimSpace(s.q.Get(s.p.filter)))
	}
	if text == "" {
		return
	}
	s.filterText = text
	p, err := dsl.ParsePredicate(text, b.ui.queryableFields(ctx, m, s.refusedRel))
	if err != nil {
		slog.InfoContext(ctx, "entityui: filter not applied", "entity", m.name, "error", err)
		s.filterBad = true
		return
	}
	s.filterPred = p
}

func (b *ListBuilder) header(ctx context.Context, s *listState, total int, known, tabsCounted bool) render.HTML {
	m, desc := s.m, s.m.description(ctx)
	subtitle := desc
	if known && (desc == "" || !tabsCounted) {
		if total == 1 {
			subtitle = i18nui.EntityCountOne.Text(ctx, map[string]any{"entity": m.noun(ctx, false)})
		} else {
			subtitle = i18nui.EntityCount.Text(ctx, map[string]any{"count": total, "entity": m.noun(ctx, true)})
		}
	}
	actions := slices.Clone(b.actions)
	if b.bulk && bulkOn(m) && len(b.where) == 0 && s.savedID == "" && !s.deletedView && !s.filterBad {
		actions = append(actions, exportLink(ctx, s))
	}
	if !s.deletedView && b.mayCreate() && s.createPath != "" && canCreate(ctx, m) {
		actions = append(actions, ui.LinkButton(ui.LinkButtonConfig{
			Label: i18nui.EntityNew.Text(ctx, map[string]any{"entity": m.singular(ctx)}),
			Href:  s.createHref(), Variant: ui.ButtonPrimary, Icon: "plus",
		}))
	}
	return ui.PageHeader(ui.PageHeaderConfig{
		Title: b.title(ctx, m), Subtitle: subtitle, Actions: actionCluster(actions), HeadingLevel: b.headingLevel(),
	})
}

func (b *ListBuilder) embeddedBody(ctx context.Context, s *listState, rows []map[string]any, total int, known bool, page int) render.HTML {
	m := s.m
	var count render.HTML
	if known {
		count = ui.Muted(render.Text(i18n.Number(ctx, total)))
	}
	actions := slices.Clone(b.actions)
	if !s.deletedView && b.mayCreate() && s.createPath != "" && canCreate(ctx, m) {
		actions = append(actions, ui.LinkButton(ui.LinkButtonConfig{
			Label: i18nui.EntityAdd.Text(ctx, map[string]any{"entity": m.noun(ctx, false)}),
			Href:  s.createHref(), Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall, Icon: "plus",
		}))
	}
	head := ui.PageHeader(ui.PageHeaderConfig{
		Title: b.title(ctx, m), Badge: count, Actions: actionCluster(actions), HeadingLevel: b.headingLevel(), Compact: true,
	})
	switch {
	case known && total == 0:
		return render.Join(head, ui.EmptyState(b.emptyState(ctx, s)))
	case s.as == "cards":
		return render.Join(head, b.cards(ctx, s, rows, total, known, page))
	}
	return render.Join(head, b.table(ctx, s, nil, rows, total, known, page))
}

func actionCluster(actions []render.HTML) render.HTML {
	switch len(actions) {
	case 0:
		return ""
	case 1:
		return actions[0]
	}
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter}, actions...)
}

func (b *ListBuilder) facetControls(ctx context.Context, s *listState) []ui.Facet {
	facets := make([]ui.Facet, 0, len(s.m.d.Facets))
	for _, name := range s.facets() {
		if f, ok := b.buildFacet(ctx, s, name); ok {
			facets = append(facets, f)
		}
	}
	return facets
}

func (b *ListBuilder) buildFacet(ctx context.Context, s *listState, name string) (ui.Facet, bool) {
	f, ok := s.m.field(name)
	if !ok {
		return ui.Facet{}, false
	}
	p := s.facetParam(name)
	facet := ui.Facet{Name: p, Label: s.m.label(ctx, name), Value: strings.TrimSpace(s.q.Get(p)), AllLabel: i18nui.FilterAllPlain.Text(ctx)}
	switch f.Type {
	case schema.Bool:
		facet.Options = []ui.FacetOption{{Label: i18nui.EntityYes.Text(ctx), Value: "true"}, {Label: i18nui.EntityNo.Text(ctx), Value: "false"}}
		facet.Kind = ui.FacetPills
	case schema.Relation:
		facet.Options, facet.Kind = b.ui.relationFacetOptions(ctx, s.m, name), ui.FacetSelect
	default:
		facet.Options, facet.Kind = enumFacetOptions(ctx, s.m, name, f)
	}
	return facet, len(facet.Options) > 0
}

func enumFacetOptions(ctx context.Context, m *meta, name string, f schema.Field) ([]ui.FacetOption, ui.FacetKind) {
	short := len(f.Values) > 0 && len(f.Values) <= 4
	opts := make([]ui.FacetOption, len(f.Values))
	for i, v := range f.Values {
		label := m.valueLabel(ctx, name, v)
		if len(label) > 14 {
			short = false
		}
		opts[i] = ui.FacetOption{Label: label, Value: v}
	}
	if short {
		return opts, ui.FacetPills
	}
	return opts, ui.FacetSelect
}

func (b *ListBuilder) toolbar(ctx context.Context, s *listState, facets []ui.Facet) render.HTML {
	m := s.m
	search := b.toolbarSearch(ctx, s)
	var extra []render.HTML
	applied := 0
	if qf := b.queryField(ctx, s); qf != "" {
		extra = append(extra, qf)
		if s.filterText != "" {
			applied = 1
		}
	}
	var tools []render.HTML
	if menu := b.columnsMenu(ctx, s); menu != "" {
		tools = append(tools, menu)
	}
	if sw := b.layoutSwitchControl(ctx, s); sw != "" {
		tools = append(tools, sw)
	}
	if len(facets) == 0 && search == nil && len(extra) == 0 {
		return actionCluster(tools)
	}
	return ui.FilterToolbar(ui.FilterToolbarConfig{
		ID: "eui-" + listIDSafe(s.key, m.name) + "-toolbar", Action: s.path, Dropdown: true,
		Facets: facets, Search: search, Extra: extra, Applied: applied, Tools: tools,
		Hidden: toolbarHiddenFields(s, len(extra) > 0), HideReset: toolbarHideReset(s), Ctx: ctx,
	})
}

func (b *ListBuilder) toolbarSearch(ctx context.Context, s *listState) *ui.FilterSearch {
	if len(s.m.e.Config.SearchFields) == 0 {
		return nil
	}
	ph := i18nui.EntitySearch.Text(ctx, map[string]any{"entity": s.m.plural(ctx)})
	fs := &ui.FilterSearch{Name: s.p.q, Value: s.search, Placeholder: ph, Label: ph}
	if !b.embedded && !b.top && s.key == "" {
		fs.Shortcut = "/"
	}
	return fs
}

func toolbarHiddenFields(s *listState, hasExtra bool) []ui.HiddenField {
	var hidden []ui.HiddenField
	for _, k := range slices.Sorted(maps.Keys(s.q)) {
		if k == s.p.q || k == s.p.page || s.ownsFacetParam(k) || (hasExtra && (k == s.p.filter || k == s.p.rowF || k == s.p.rowO || k == s.p.rowV)) {
			continue
		}
		for _, v := range s.q[k] {
			hidden = append(hidden, ui.HiddenField{Name: k, Value: v})
		}
	}
	return hidden
}

func toolbarHideReset(s *listState) bool {
	for k := range s.q {
		if !s.ownsParam(k) {
			return true
		}
	}
	return false
}

func (b *ListBuilder) layoutSwitchControl(ctx context.Context, s *listState) render.HTML {
	if !b.layoutSwitch {
		return ""
	}
	href := func(as string) string {
		q := s.carryWithSort(s.p.as)
		q.Set(s.p.as, as)
		return listHref(s.path, q)
	}
	cards := s.as == "cards"
	return ui.SegmentedLinks(ui.SegmentedLinksConfig{
		Label: i18nui.EntityLayout.Text(ctx),
		Items: []ui.SegmentLink{
			{Text: i18nui.EntityLayoutTable.Text(ctx), Icon: "list", Href: href("table"), Current: !cards},
			{Text: i18nui.EntityLayoutCards.Text(ctx), Icon: "grid", Href: href("cards"), Current: cards},
		},
		Ctx: ctx,
	})
}

func (s *listState) ownsFacetParam(name string) bool {
	return slices.ContainsFunc(s.facets(), func(f string) bool { return name == s.facetParam(f) })
}

func (b *ListBuilder) title(ctx context.Context, m *meta) string {
	return cmp.Or(b.heading, m.plural(ctx))
}

func (b *ListBuilder) headingLevel() int {
	switch {
	case b.level == 0:
		return 1
	case b.level >= 1 && b.level <= 5:
		return b.level
	}
	panic(fmt.Sprintf("entityui: %s: Heading level %d is out of range — 1 to 5 (0 means 1); the empty state takes the level below", b.entity, b.level))
}

func (s *listState) recordHref(id string) string { return under(s.base, s.m.idPath(id)) }

func (b *ListBuilder) state(ctx context.Context, m *meta) (*listState, crud.ListOptions, error) {
	s := b.initState(ctx, m)
	if err := s.resolveColumns(b); err != nil {
		return nil, crud.ListOptions{}, err
	}
	if err := b.openSaved(ctx, s); err != nil {
		return nil, crud.ListOptions{}, err
	}
	if err := b.narrow(ctx, s); err != nil {
		return nil, crud.ListOptions{}, err
	}
	b.resolveDeletedView(ctx, s)
	if err := b.resolveLayout(s); err != nil {
		return nil, crud.ListOptions{}, err
	}
	s.resolveSort(b)
	s.resolvePage(b)
	where, err := s.predicate(b)
	if err != nil {
		return nil, crud.ListOptions{}, err
	}
	return s, crud.ListOptions{
		Where: where, Filters: s.facetFilters(), Search: s.search, Fields: s.readFields(), Deleted: s.deletedView,
	}, nil
}

func (b *ListBuilder) initState(ctx context.Context, m *meta) *listState {
	s := &listState{m: m, key: b.key, p: listParamsFor(b.key), pins: b.where, q: appui.QueryFromContext(ctx), path: b.base}
	if r := appui.RequestFromContext(ctx); r != nil && r.URL != nil {
		s.path = r.URL.Path
		s.filterBad = listfilter.DroppedNarrowing(r.URL.RawQuery, s.narrowsParam)
	}
	s.base = cmp.Or(b.base, s.path)
	s.createPath = b.ui.createScreenPath(m.e, s.base)
	return s
}

func (b *ListBuilder) resolveDeletedView(ctx context.Context, s *listState) {
	s.offeredTab = b.deleted && s.m.e.Config.Scope.SoftDelete && canReadTrashed(ctx)
	s.deletedView = s.offeredTab && s.view == deletedViewKey
	if !s.offeredTab && s.view == deletedViewKey {
		s.view = ""
	}
}

func (b *ListBuilder) resolveLayout(s *listState) error {
	s.as = b.as
	if s.as == "" {
		for _, v := range s.m.d.Views {
			if v.Key == s.view {
				s.as = v.As
			}
		}
	}
	if b.layoutSwitch {
		if v := s.q.Get(s.p.as); v == "table" || v == "cards" {
			s.as = v
		}
	}
	switch s.as {
	case "", "table", "cards":
		return nil
	default:
		return fmt.Errorf("entityui: entity %q: As(%q) must be \"table\" or \"cards\"", s.m.name, b.as)
	}
}
