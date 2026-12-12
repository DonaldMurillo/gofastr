package ui

import (
	"context"
	"net/url"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

type containerNode struct {
	cfg      ContainerConfig
	children []render.Node
}

func (n containerNode) RenderTo(w *render.Buf) {
	tag := "div"
	if n.cfg.As != "" {
		tag = render.SafeTagName(n.cfg.As)
	}
	w.PutByte('<')
	w.WriteString(tag)
	w.WriteString(` class="fui-container`)
	writeContainerWidthClass(w, n.cfg.Width)
	if n.cfg.Start {
		w.WriteString(" fui-container--start")
	}
	switch n.cfg.Pad {
	case ContainerPadNone:
	case ContainerPadPage, ContainerPadEnd:
		w.WriteString(" fui-container--pad-")
		w.WriteString(string(n.cfg.Pad))
	default:
		panic("ui: Container unknown Pad " + string(n.cfg.Pad) +
			`. Pick one of: "" (none), page, end`)
	}
	if n.cfg.Class != "" {
		w.PutByte(' ')
		w.WriteEscaped(n.cfg.Class)
	}
	w.PutByte('"')
	if n.cfg.ID != "" {
		w.WriteAttr("id", n.cfg.ID)
	}
	if extra := headless.Safe(n.cfg.ExtraAttrs, "class", "id"); len(extra) > 0 {
		w.WriteAttrs(extra)
	}
	w.WriteString(` data-cui-comp="ui-container">`)
	renderNodes(w, n.children)
	w.WriteString("</")
	w.WriteString(tag)
	w.PutByte('>')
}

func writeContainerWidthClass(w *render.Buf, width ContainerWidth) {
	switch width {
	case ContainerNarrow:
		w.WriteString(" fui-container--narrow")
	case ContainerDefault:
	case ContainerPage:
		w.WriteString(" fui-container--page")
	case ContainerWide:
		w.WriteString(" fui-container--wide")
	case ContainerFull:
		w.WriteString(" fui-container--full")
	default:
		panic("ui: Container unknown Width " + string(width) +
			`. Pick one of: narrow, "" (default), page, wide, full`)
	}
}

// ContainerNode returns a lazy [render.Node] for [Container], streaming
// children directly into the page buffer with zero subtree copying.
func ContainerNode(cfg ContainerConfig, children ...render.Node) render.Node {
	return containerNode{cfg: cfg, children: children}
}

type stackNode struct {
	cfg      StackConfig
	children []render.Node
}

func (n stackNode) RenderTo(w *render.Buf) {
	w.WriteString(`<div class="fui-layout fui-stack`)
	writeLayoutAxisClasses(w, n.cfg.Gap, n.cfg.Align, n.cfg.Justify)
	if n.cfg.TrimMargins {
		w.WriteString(" fui-stack--trim-margins")
	}
	if n.cfg.Screen {
		w.WriteString(" fui-stack--screen")
	}
	if n.cfg.StickyHeader {
		w.WriteString(" fui-stack--sticky-header")
	}
	if n.cfg.Class != "" {
		w.PutByte(' ')
		w.WriteEscaped(n.cfg.Class)
	}
	w.WriteString(`" data-cui-comp="ui-layout"`)
	if n.cfg.ID != "" {
		w.WriteAttr("id", n.cfg.ID)
	}
	if extra := headless.Safe(n.cfg.ExtraAttrs, "class", "id"); len(extra) > 0 {
		w.WriteAttrs(extra)
	}
	w.PutByte('>')
	renderNodes(w, n.children)
	w.WriteString("</div>")
}

// StackNode returns a lazy [render.Node] for [Stack].
func StackNode(cfg StackConfig, children ...render.Node) render.Node {
	return stackNode{cfg: cfg, children: children}
}

type clusterNode struct {
	cfg      ClusterConfig
	children []render.Node
}

func (n clusterNode) RenderTo(w *render.Buf) {
	w.WriteString(`<div class="fui-layout fui-cluster`)
	writeLayoutAxisClasses(w, n.cfg.Gap, n.cfg.Align, n.cfg.Justify)
	if n.cfg.NoWrap {
		w.WriteString(" fui-cluster--nowrap")
	}
	if n.cfg.Shrink {
		w.WriteString(" fui-cluster--shrink")
	}
	if n.cfg.Class != "" {
		w.PutByte(' ')
		w.WriteEscaped(n.cfg.Class)
	}
	w.WriteString(`" data-cui-comp="ui-layout"`)
	if n.cfg.ID != "" {
		w.WriteAttr("id", n.cfg.ID)
	}
	if extra := headless.Safe(n.cfg.ExtraAttrs, "class", "id"); len(extra) > 0 {
		w.WriteAttrs(extra)
	}
	w.PutByte('>')
	renderNodes(w, n.children)
	w.WriteString("</div>")
}

// ClusterNode returns a lazy [render.Node] for [Cluster].
func ClusterNode(cfg ClusterConfig, children ...render.Node) render.Node {
	return clusterNode{cfg: cfg, children: children}
}

type gridNode struct {
	cfg      GridConfig
	children []render.Node
}

func (n gridNode) RenderTo(w *render.Buf) {
	min := n.cfg.Min
	if min == "" {
		min = "16rem"
	}
	w.WriteString(`<div class="fui-layout fui-grid`)
	if n.cfg.Gap != "" {
		w.WriteString(" fui-layout--gap-")
		w.WriteString(string(n.cfg.Gap))
	}
	if n.cfg.Fill {
		w.WriteString(" fui-grid--fill")
	}
	if n.cfg.Class != "" {
		w.PutByte(' ')
		w.WriteEscaped(n.cfg.Class)
	}
	w.WriteString(`" data-cui-comp="ui-layout"`)
	w.WriteAttr("data-min", min)
	if n.cfg.ID != "" {
		w.WriteAttr("id", n.cfg.ID)
	}
	if extra := headless.Safe(n.cfg.ExtraAttrs, "class", "id", "data-min"); len(extra) > 0 {
		w.WriteAttrs(extra)
	}
	w.PutByte('>')
	renderNodes(w, n.children)
	w.WriteString("</div>")
}

// GridNode returns a lazy [render.Node] for [Grid].
func GridNode(cfg GridConfig, children ...render.Node) render.Node {
	return gridNode{cfg: cfg, children: children}
}

func writeLayoutAxisClasses(w *render.Buf, gap Gap, align Align, justify Justify) {
	if gap != "" {
		w.WriteString(" fui-layout--gap-")
		w.WriteString(string(gap))
	}
	if align != "" {
		w.WriteString(" fui-layout--align-")
		w.WriteString(string(align))
	}
	if justify != "" {
		w.WriteString(" fui-layout--justify-")
		w.WriteString(string(justify))
	}
}

func renderNodes(w *render.Buf, children []render.Node) {
	for _, child := range children {
		if child != nil {
			child.RenderTo(w)
		}
	}
}

type statusBadgeNode struct {
	cfg StatusBadgeConfig
	v   StatusVariant
}

func (n statusBadgeNode) RenderTo(w *render.Buf) {
	w.WriteString(`<span class="fui-badge fui-badge--`)
	w.WriteString(string(n.v))
	if n.cfg.Dot {
		w.WriteString(" fui-badge--dot")
	}
	if n.cfg.Class != "" {
		w.PutByte(' ')
		w.WriteEscaped(n.cfg.Class)
	}
	w.WriteString(`" data-cui-comp="ui-badge"`)
	if n.cfg.ID != "" {
		w.WriteAttr("id", n.cfg.ID)
	}
	if extra := headless.Safe(n.cfg.ExtraAttrs, "class", "id"); len(extra) > 0 {
		w.WriteAttrs(extra)
	}
	w.PutByte('>')
	w.WriteEscaped(n.cfg.Label)
	w.WriteString("</span>")
}

// StatusBadgeNode returns a lazy [render.Node] for [StatusBadge].
func StatusBadgeNode(cfg StatusBadgeConfig) render.Node {
	if cfg.Label == "" {
		panic("ui: StatusBadge requires Label")
	}
	v := cfg.Variant
	if v == "" {
		v = StatusNeutral
	}
	checkStatusVariant("StatusBadge", v)
	return statusBadgeNode{cfg: cfg, v: v}
}

type toggleActionNode struct {
	cfg ToggleActionConfig
	tv  ButtonVariant
}

func (n toggleActionNode) RenderTo(w *render.Buf) {
	state, pressed := "idle", "false"
	if n.cfg.Committed {
		state, pressed = "committed", "true"
	}
	failed := n.cfg.FailedText
	if failed == "" {
		ctx := n.cfg.Ctx
		if ctx == nil {
			ctx = context.Background()
		}
		failed = stringsForReadOnly(ctx).ActionFailed
	}
	w.WriteString(`<button aria-label="`)
	w.WriteEscaped(n.cfg.IdleLabel)
	w.WriteString(`" aria-pressed="`)
	w.WriteString(pressed)
	w.WriteString(`" class="`)
	w.WriteString(buttonClassTokens(n.tv, n.cfg.Size))
	w.WriteString(` fui-toggle-action`)
	if n.cfg.Class != "" {
		w.PutByte(' ')
		w.WriteEscaped(n.cfg.Class)
	}
	w.WriteString(`" data-cui-comp="ui-toggle-action" data-hui-action="" data-hui-action-endpoint="`)
	w.WriteEscaped(n.cfg.Endpoint)
	w.WriteString(`" data-hui-action-failed="`)
	w.WriteEscaped(failed)
	writeToggleActionOptionalAttrs(w, n.cfg)
	w.WriteString(`" data-state="`)
	w.WriteString(state)
	w.PutByte('"')
	if n.cfg.Disabled {
		w.WriteString(` disabled=""`)
	}
	if n.cfg.ID != "" {
		w.WriteAttr("id", n.cfg.ID)
	}
	w.WriteString(` type="button"`)
	if extra := headless.Safe(n.cfg.ExtraAttrs, "type", "data-state", "aria-pressed", "aria-busy", "aria-live", "disabled"); len(extra) > 0 {
		w.WriteAttrs(extra)
	}
	w.PutByte('>')
	writeToggleActionSpans(w, n.cfg.Committed, n.cfg.IdleLabel, n.cfg.CommittedLabel)
	w.WriteString("</button>")
}

func writeToggleActionOptionalAttrs(w *render.Buf, cfg ToggleActionConfig) {
	if cfg.Group != "" {
		w.WriteString(`" data-hui-action-group="`)
		w.WriteEscaped(cfg.Group)
	}
	if cfg.Method != "" && cfg.Method != "POST" {
		w.WriteString(`" data-hui-action-method="`)
		w.WriteEscaped(cfg.Method)
	}
	if cfg.AllowUntoggle || cfg.UntoggleEndpoint != "" {
		w.WriteString(`" data-hui-action-untoggle="`)
		w.WriteEscaped(cfg.UntoggleEndpoint)
	}
}

func writeToggleActionSpans(w *render.Buf, committed bool, idleLabel, doneLabel string) {
	if committed {
		w.WriteString(`<span data-cui-internal="" data-hui-action-idle="" hidden="">`)
		w.WriteEscaped(idleLabel)
		w.WriteString(`</span><span data-cui-internal="" data-hui-action-done="">`)
		w.WriteEscaped(doneLabel)
		w.WriteString(`</span>`)
		return
	}
	w.WriteString(`<span data-cui-internal="" data-hui-action-idle="">`)
	w.WriteEscaped(idleLabel)
	w.WriteString(`</span><span data-cui-internal="" data-hui-action-done="" hidden="">`)
	w.WriteEscaped(doneLabel)
	w.WriteString(`</span>`)
}

// ToggleActionNode returns a lazy [render.Node] for [ToggleAction].
func ToggleActionNode(cfg ToggleActionConfig) render.Node {
	if cfg.Endpoint == "" {
		panic("ui: ToggleAction requires Endpoint")
	}
	if cfg.IdleLabel == "" {
		panic("ui: ToggleAction requires IdleLabel")
	}
	if cfg.CommittedLabel == "" {
		panic("ui: ToggleAction requires CommittedLabel")
	}
	tv := buttonVariant("ToggleAction", cfg.Variant)
	checkButtonSize("ToggleAction", cfg.Size)
	return toggleActionNode{cfg: cfg, tv: tv}
}

type buttonNode struct {
	cfg ButtonConfig
	v   ButtonVariant
	typ string
}

func (n buttonNode) RenderTo(w *render.Buf) {
	if n.cfg.Icon != "" || n.cfg.IconOnly || n.cfg.Shortcut != "" {
		w.WriteHTML(Button(n.cfg))
		return
	}
	w.WriteString(`<button class="`)
	w.WriteString(buttonClassTokens(n.v, n.cfg.Size))
	if n.cfg.QuietUntilDirty {
		w.WriteString(" fui-button--until-dirty")
	}
	if n.cfg.Class != "" {
		w.PutByte(' ')
		w.WriteEscaped(n.cfg.Class)
	}
	w.WriteString(`" data-cui-comp="ui-button"`)
	if n.cfg.AriaLabel != "" {
		w.WriteAttr("aria-label", n.cfg.AriaLabel)
	}
	if n.cfg.Disabled {
		w.WriteString(` disabled=""`)
	}
	if n.cfg.ID != "" {
		w.WriteAttr("id", n.cfg.ID)
	}
	w.WriteString(` type="`)
	w.WriteEscaped(n.typ)
	w.PutByte('"')
	action, extra := splitButtonAttrs(n.cfg.ExtraAttrs)
	if !n.cfg.Action.IsZero() {
		if len(action) == 0 {
			n.cfg.Action.WriteAttrs(w)
		} else {
			w.WriteAttrs(mergeButtonAction(n.cfg.Action, action))
		}
	} else if len(action) > 0 {
		w.WriteAttrs(action)
	}
	if len(extra) > 0 {
		w.WriteAttrs(extra)
	}
	w.PutByte('>')
	w.WriteEscaped(n.cfg.Label)
	w.WriteString("</button>")
}

// ButtonNode returns a lazy [render.Node] for [Button]. When cfg.Action is set,
// its RPC and confirm attributes stream directly into the page buffer without
// allocating an intermediate attribute map.
func ButtonNode(cfg ButtonConfig) render.Node {
	if cfg.Label == "" {
		panic("ui: Button requires Label")
	}
	v := buttonVariant("Button", cfg.Variant)
	checkButtonSize("Button", cfg.Size)
	typ := cfg.Type
	if typ == "" {
		typ = "button"
	}
	return buttonNode{cfg: cfg, v: v, typ: typ}
}

func mergeButtonAction(act interactive.Action, existing html.Attrs) html.Attrs {
	if act.IsZero() {
		return existing
	}
	merged := act.Attrs()
	if merged == nil {
		return existing
	}
	for k, v := range existing {
		merged[k] = v
	}
	return merged
}

// NodeRow is one ordered row of cells for [DataTableNode], avoiding per-row
// map[string]render.HTML allocations while staying declarative.
type NodeRow struct {
	ID    string
	Cells []render.Node
}

// DataTableRowWriter streams cells for one row directly into the page buffer
// on extreme-speed paths (DataTableNodeConfig.RenderRow).
type DataTableRowWriter struct {
	w        *render.Buf
	colOpen  []string
	colClose []string
}

// Start opens a <tr> element.
func (rw *DataTableRowWriter) Start(id string) {
	rw.w.WriteString("<tr")
	if id != "" {
		rw.w.WriteAttr("id", id)
	}
	rw.w.WriteString(` role="row">`)
}

// Cell streams cell colIdx inside its precomputed <td>/<th> wrapper.
func (rw *DataTableRowWriter) Cell(colIdx int, fn func(w *render.Buf)) {
	rw.w.WriteString(rw.colOpen[colIdx])
	fn(rw.w)
	rw.w.WriteString(rw.colClose[colIdx])
}

// End closes the <tr> element.
func (rw *DataTableRowWriter) End() {
	rw.w.WriteString("</tr>")
}

// DataTableNodeConfig configures [DataTableNode]. Provide either declarative
// Rows ([]NodeRow) or RowCount + RenderRow for extreme-speed streaming.
type DataTableNodeConfig struct {
	Ctx           context.Context
	Caption       string
	CaptionHidden bool
	Summary       string
	Columns       []Column
	Rows          []NodeRow
	RowCount      int
	RenderRow     func(i int, rw *DataTableRowWriter)
	Path          string
	Query         url.Values
	SortBy        string
	SortDir       SortDir
	Pagination    *PaginationConfig
	Responsive    ResponsiveMode
	Flush         bool
	ID            string
	Class         string
	ExtraAttrs    html.Attrs
}

type dataTableNode struct {
	cfg DataTableNodeConfig
}

func (n dataTableNode) RenderTo(w *render.Buf) {
	cfg := n.cfg
	rowCount := len(cfg.Rows)
	if cfg.RenderRow != nil {
		rowCount = cfg.RowCount
	}
	if rowCount == 0 {
		w.WriteHTML(DataTable(cfg.toTableConfig()))
		return
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	baseCfg := cfg.toTableConfig()
	hCols := dataTableColumns(baseCfg)
	colOpen, colClose := buildDataTableCellTemplates(hCols)

	writeDataTableOpen(w, ctx, cfg, hCols)
	capID := writeDataTableCaptionAndHead(w, ctx, cfg, hCols)
	_ = capID

	rw := DataTableRowWriter{w: w, colOpen: colOpen, colClose: colClose}
	if cfg.RenderRow != nil {
		for i := range rowCount {
			cfg.RenderRow(i, &rw)
		}
	} else {
		for _, r := range cfg.Rows {
			writeDataTableNodeRow(&rw, r)
		}
	}

	w.WriteString(`</tbody></table></div>`)
	if footer := dataTableFooter(ctx, baseCfg); footer != "" {
		w.WriteHTML(footer)
	}
	w.WriteString(`<span class="fui-visually-hidden" data-cui-internal="" data-hui-table-status="" role="status"></span></div>`)
}

func (cfg DataTableNodeConfig) toTableConfig() DataTableConfig {
	return DataTableConfig{
		Ctx:           cfg.Ctx,
		Caption:       cfg.Caption,
		CaptionHidden: cfg.CaptionHidden,
		Summary:       cfg.Summary,
		Columns:       cfg.Columns,
		Path:          cfg.Path,
		Query:         cfg.Query,
		SortBy:        cfg.SortBy,
		SortDir:       cfg.SortDir,
		Pagination:    cfg.Pagination,
		Responsive:    cfg.Responsive,
		Flush:         cfg.Flush,
		ID:            cfg.ID,
		Class:         cfg.Class,
		ExtraAttrs:    headless.Safe(cfg.ExtraAttrs, "class", "id"),
	}
}

func buildDataTableCellTemplates(hCols []headless.Column) ([]string, []string) {
	colOpen := make([]string, len(hCols))
	colClose := make([]string, len(hCols))
	for j, col := range hCols {
		colOpen[j], colClose[j] = buildSingleCellTemplate(col)
	}
	return colOpen, colClose
}

func buildSingleCellTemplate(col headless.Column) (string, string) {
	var cb strings.Builder
	tag, role := "td", "cell"
	if col.RowHeader {
		tag, role = "th", "rowheader"
	}
	cb.WriteByte('<')
	cb.WriteString(tag)
	if cls := dataTableClasses.Variant(headless.PartCell, col.Variant); cls != "" {
		cb.WriteString(` class="`)
		cb.WriteString(render.Escape(cls))
		cb.WriteByte('"')
	}
	if col.Header != "" {
		cb.WriteString(` data-label="`)
		cb.WriteString(render.Escape(col.Header))
		cb.WriteByte('"')
	}
	cb.WriteString(` role="`)
	cb.WriteString(role)
	cb.WriteByte('"')
	if col.RowHeader {
		cb.WriteString(` scope="row"`)
	}
	cb.WriteByte('>')
	return cb.String(), "</" + tag + ">"
}

func writeDataTableOpen(w *render.Buf, ctx context.Context, cfg DataTableNodeConfig, hCols []headless.Column) {
	w.WriteString(`<div class="fui-data-table`)
	switch cfg.Responsive {
	case ResponsiveCards:
		w.WriteString(" fui-data-table--responsive-cards")
	case ResponsiveRows:
		w.WriteString(" fui-data-table--responsive-rows")
	}
	if cfg.Flush {
		w.WriteString(" fui-data-table--flush")
	}
	if cfg.Class != "" {
		w.PutByte(' ')
		w.WriteEscaped(cfg.Class)
	}
	w.WriteString(`" data-cui-comp="ui-data-table" data-hui-table=""`)
	ann := cfg.Summary
	if cfg.SortBy != "" {
		ann = headless.TableAnnouncement(headless.TableProps{
			Columns: hCols,
			SortBy:  cfg.SortBy,
			SortDir: headless.SortDir(cfg.SortDir),
			Summary: cfg.Summary,
			Strings: StringsFor(ctx),
		})
	}
	if ann != "" {
		w.WriteAttr("data-hui-table-announcement", ann)
	}
	if cfg.ID != "" {
		w.WriteAttr("id", cfg.ID)
	}
	if extra := headless.Safe(cfg.ExtraAttrs, "class", "id"); len(extra) > 0 {
		w.WriteAttrs(extra)
	}
	w.PutByte('>')
}

func writeDataTableCaptionAndHead(w *render.Buf, ctx context.Context, cfg DataTableNodeConfig, hCols []headless.Column) string {
	capID := ""
	if cfg.Caption != "" {
		capID = cfg.ID
		if capID == "" {
			capID = "table-" + strings.ToLower(strings.ReplaceAll(cfg.Caption, " ", "-"))
		}
		capID += "-caption"
	}
	w.WriteString(`<div`)
	if capID != "" {
		w.WriteAttr("aria-labelledby", capID)
	}
	w.WriteString(` class="fui-data-table__scroll" data-cui-internal="" data-hui-table-scroll="" role="region" tabindex="0"><table class="fui-data-table__table" role="table">`)
	if cfg.Caption != "" {
		w.WriteString(`<caption class="fui-data-table__caption`)
		if cfg.CaptionHidden {
			w.WriteString(" fui-visually-hidden")
		}
		w.PutByte('"')
		w.WriteAttr("id", capID)
		w.PutByte('>')
		w.WriteEscaped(cfg.Caption)
		w.WriteString("</caption>")
	}
	var hdrProps headless.TableProps
	hdrReady := false
	w.WriteString(`<thead role="rowgroup"><tr role="row">`)
	for _, col := range hCols {
		if col.Sortable || col.SelectAll != "" || len(col.HeaderAttrs) > 0 {
			if !hdrReady {
				hdrProps = headless.TableProps{
					Path:    cfg.Path,
					Query:   cfg.Query,
					SortBy:  cfg.SortBy,
					SortDir: headless.SortDir(cfg.SortDir),
					Strings: StringsFor(ctx),
				}
				hdrReady = true
			}
			w.WriteHTML(headless.TableHeaderCell(hdrProps, dataTableClasses, col))
			continue
		}
		writeDataTableHeaderCell(w, col)
	}
	w.WriteString(`</tr></thead><tbody role="rowgroup">`)
	return capID
}

func writeDataTableHeaderCell(w *render.Buf, col headless.Column) {
	w.WriteString(`<th`)
	if col.Header == "" {
		w.WriteString(` aria-hidden="true"`)
	}
	if cls := dataTableClasses.Variant(headless.PartHeader, col.Variant); cls != "" {
		w.WriteAttr("class", cls)
	}
	w.WriteString(` role="columnheader" scope="col">`)
	w.WriteEscaped(col.Header)
	w.WriteString("</th>")
}

func writeDataTableNodeRow(rw *DataTableRowWriter, r NodeRow) {
	rw.Start(r.ID)
	for j := range rw.colOpen {
		rw.w.WriteString(rw.colOpen[j])
		if j < len(r.Cells) && r.Cells[j] != nil {
			r.Cells[j].RenderTo(rw.w)
		}
		rw.w.WriteString(rw.colClose[j])
	}
	rw.End()
}

// DataTableNode returns a lazy [render.Node] for [DataTable].
func DataTableNode(cfg DataTableNodeConfig) render.Node {
	if len(cfg.Columns) == 0 {
		panic("ui: DataTable requires at least one Column")
	}
	return dataTableNode{cfg: cfg}
}
