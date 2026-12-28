package ui

import (
	"context"
	"net/url"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

type attrKV struct{ k, v string }

func writeSortedAttrs(w *render.Buf, kvs []attrKV) {
	sort.Slice(kvs, func(i, j int) bool { return kvs[i].k < kvs[j].k })
	for _, kv := range kvs {
		w.WriteAttr(kv.k, kv.v)
	}
}

func appendSafeMap(dst []attrKV, safe html.Attrs) []attrKV {
	for k, v := range safe {
		dst = append(dst, attrKV{k: k, v: v})
	}
	return dst
}

func appendAttrKV(dst []attrKV, k, v string) []attrKV {
	if v == "" {
		return dst
	}
	return append(dst, attrKV{k: k, v: v})
}

func hasAttrKey(kvs []attrKV, key string) bool {
	for _, kv := range kvs {
		if kv.k == key {
			return true
		}
	}
	return false
}

func buildLayoutClass(classes headless.Classes, gap Gap, align Align, justify Justify, extra ...string) string {
	var b strings.Builder
	b.WriteString(classes.Class(headless.PartRoot))
	if gap != "" {
		if c := classes.Variant(headless.PartRoot, "gap-"+string(gap)); c != "" {
			b.WriteByte(' ')
			b.WriteString(c)
		}
	}
	if align != "" {
		if c := classes.Variant(headless.PartRoot, "align-"+string(align)); c != "" {
			b.WriteByte(' ')
			b.WriteString(c)
		}
	}
	if justify != "" {
		if c := classes.Variant(headless.PartRoot, "justify-"+string(justify)); c != "" {
			b.WriteByte(' ')
			b.WriteString(c)
		}
	}
	for _, tok := range extra {
		if tok = strings.TrimSpace(tok); tok != "" {
			b.WriteByte(' ')
			b.WriteString(tok)
		}
	}
	return b.String()
}

func writeSimpleRootOpen(w *render.Buf, tag, class, id, comp string, safe html.Attrs) {
	w.PutByte('<')
	w.WriteString(tag)
	if len(safe) == 0 {
		w.WriteAttr("class", class)
		if id != "" {
			w.WriteAttr("id", id)
		}
	} else {
		var stack [16]attrKV
		kvs := appendSafeMap(stack[:0], safe)
		kvs = append(kvs, attrKV{k: "class", v: class})
		kvs = appendAttrKV(kvs, "id", id)
		writeSortedAttrs(w, kvs)
	}
	w.WriteString(` data-cui-comp="`)
	w.WriteString(comp)
	w.WriteString(`">`)
}

type containerNode struct {
	cfg      ContainerConfig
	children []render.Node
}

func (n containerNode) RenderTo(w *render.Buf) {
	containerStyle.Register()
	tag := "div"
	if n.cfg.As != "" {
		tag = render.SafeTagName(n.cfg.As)
	}
	class := containerClassString(n.cfg)
	writeSimpleRootOpen(w, tag, class, n.cfg.ID, "ui-container", headless.Safe(n.cfg.ExtraAttrs, "class", "id"))
	if headless.IsVoidTag(tag) {
		return
	}
	renderNodes(w, n.children)
	w.WriteString("</")
	w.WriteString(tag)
	w.PutByte('>')
}

func containerClassString(cfg ContainerConfig) string {
	var b strings.Builder
	b.WriteString("fui-container")
	switch cfg.Width {
	case ContainerNarrow:
		b.WriteString(" fui-container--narrow")
	case ContainerDefault:
	case ContainerPage:
		b.WriteString(" fui-container--page")
	case ContainerWide:
		b.WriteString(" fui-container--wide")
	case ContainerFull:
		b.WriteString(" fui-container--full")
	default:
		panic("ui: Container unknown Width " + string(cfg.Width) +
			`. Pick one of: narrow, "" (default), page, wide, full`)
	}
	if mod := containerModifierClass(cfg); mod != "" {
		b.WriteByte(' ')
		b.WriteString(mod)
	}
	return b.String()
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
	layoutStyle.Register()
	extra := n.cfg.Class
	if n.cfg.TrimMargins {
		extra = cls(extra, "fui-stack--trim-margins")
	}
	if n.cfg.Screen {
		extra = cls(extra, "fui-stack--screen")
	}
	if n.cfg.StickyHeader {
		extra = cls(extra, "fui-stack--sticky-header")
	}
	class := buildLayoutClass(stackClasses.get(), n.cfg.Gap, n.cfg.Align, n.cfg.Justify, extra)
	writeSimpleRootOpen(w, "div", class, n.cfg.ID, "ui-layout", headless.Safe(n.cfg.ExtraAttrs, "class", "id"))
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
	layoutStyle.Register()
	cc := clusterClasses.get()
	var nowrap string
	if n.cfg.NoWrap {
		nowrap = cc.Variant(headless.PartRoot, "wrap-none")
	}
	class := buildLayoutClass(cc, n.cfg.Gap, n.cfg.Align, n.cfg.Justify, nowrap, clusterClass(n.cfg))
	writeSimpleRootOpen(w, "div", class, n.cfg.ID, "ui-layout", headless.Safe(n.cfg.ExtraAttrs, "class", "id"))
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
	layoutStyle.Register()
	min := n.cfg.Min
	if min == "" {
		min = "16rem"
	}
	extraClass := n.cfg.Class
	if n.cfg.Fill {
		extraClass = strings.TrimSpace("fui-grid--fill " + extraClass)
	}
	class := buildLayoutClass(gridClasses.get(), n.cfg.Gap, "", "", extraClass)
	safe := headless.Safe(n.cfg.ExtraAttrs, "class", "id", "data-min")
	w.WriteString("<div")
	if len(safe) == 0 {
		w.WriteAttr("class", class)
		w.WriteAttr("data-min", min)
		if n.cfg.ID != "" {
			w.WriteAttr("id", n.cfg.ID)
		}
	} else {
		var stack [16]attrKV
		kvs := appendSafeMap(stack[:0], safe)
		kvs = append(kvs, attrKV{k: "class", v: class}, attrKV{k: "data-min", v: min})
		kvs = appendAttrKV(kvs, "id", n.cfg.ID)
		writeSortedAttrs(w, kvs)
	}
	w.WriteString(` data-cui-comp="ui-layout">`)
	renderNodes(w, n.children)
	w.WriteString("</div>")
}

// GridNode returns a lazy [render.Node] for [Grid].
func GridNode(cfg GridConfig, children ...render.Node) render.Node {
	return gridNode{cfg: cfg, children: children}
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
	statusBadgeStyle.Register()
	cls := "fui-badge--" + string(n.v)
	if n.cfg.Dot {
		cls += " fui-badge--dot"
	}
	cls = joinNonEmpty(cls, n.cfg.Class)
	fullClass := joinNonEmpty("fui-badge", strings.TrimSpace(cls))
	writeSimpleRootOpen(w, "span", fullClass, n.cfg.ID, "ui-badge", headless.Safe(n.cfg.ExtraAttrs, "class", "id"))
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
	cfg    ToggleActionConfig
	tv     ButtonVariant
	method string
}

func (n toggleActionNode) RenderTo(w *render.Buf) {
	toggleActionStyle.Register()
	headless.EnsureBehaviorRegistered()
	if n.cfg.IdleIcon != "" || n.cfg.CommittedIcon != "" {
		w.WriteHTML(ToggleAction(n.cfg))
		return
	}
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
	class := "fui-button " + strings.TrimSpace(buttonClassTokens(n.tv, n.cfg.Size)+" fui-toggle-action "+n.cfg.Class)

	var stack [20]attrKV
	safe := headless.Safe(n.cfg.ExtraAttrs, "type", "disabled", "data-state", "aria-busy", "aria-pressed", "aria-live")
	kvs := appendSafeMap(stack[:0], safe)
	if !hasAttrKey(kvs, "aria-label") {
		kvs = append(kvs, attrKV{k: "aria-label", v: n.cfg.IdleLabel})
	}
	kvs = append(kvs,
		attrKV{k: "aria-pressed", v: pressed},
		attrKV{k: "class", v: class},
		attrKV{k: "data-hui-action", v: ""},
		attrKV{k: "data-hui-action-endpoint", v: n.cfg.Endpoint},
		attrKV{k: "data-hui-action-failed", v: failed},
		attrKV{k: "data-state", v: state},
		attrKV{k: "type", v: "button"},
	)
	kvs = appendToggleActionOptionalAttrs(kvs, n.cfg, n.method)
	if n.cfg.Disabled {
		kvs = append(kvs, attrKV{k: "disabled", v: ""})
	}
	kvs = appendAttrKV(kvs, "id", n.cfg.ID)

	w.WriteString("<button")
	writeSortedAttrs(w, kvs)
	w.WriteString(` data-cui-comp="ui-toggle-action">`)
	writeToggleActionSpans(w, n.cfg.Committed, n.cfg.IdleLabel, n.cfg.CommittedLabel)
	w.WriteString(`<span class="fui-visually-hidden" data-cui-internal="" data-hui-action-status="" role="status"></span></button>`)
}

func appendToggleActionOptionalAttrs(kvs []attrKV, cfg ToggleActionConfig, method string) []attrKV {
	if cfg.Group != "" {
		kvs = append(kvs, attrKV{k: "data-hui-action-group", v: cfg.Group})
	}
	if method != "" {
		kvs = append(kvs, attrKV{k: "data-hui-action-method", v: method})
	}
	if cfg.AllowUntoggle || cfg.UntoggleEndpoint != "" {
		kvs = append(kvs, attrKV{k: "data-hui-action-untoggle", v: cfg.UntoggleEndpoint})
	}
	return kvs
}

func writeToggleActionSpans(w *render.Buf, committed bool, idleLabel, doneLabel string) {
	if committed {
		w.WriteString(`<span class="fui-toggle-action__label" data-cui-internal="" data-hui-action-idle="" hidden="">`)
		w.WriteEscaped(idleLabel)
		w.WriteString(`</span><span class="fui-toggle-action__label" data-cui-internal="" data-hui-action-done="">`)
		w.WriteEscaped(doneLabel)
		w.WriteString(`</span>`)
		return
	}
	w.WriteString(`<span class="fui-toggle-action__label" data-cui-internal="" data-hui-action-idle="">`)
	w.WriteEscaped(idleLabel)
	w.WriteString(`</span><span class="fui-toggle-action__label" data-cui-internal="" data-hui-action-done="" hidden="">`)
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
	method := headless.ToggleActionProps{
		Endpoint:         cfg.Endpoint,
		Method:           cfg.Method,
		IdleLabel:        cfg.IdleLabel,
		CommittedLabel:   cfg.CommittedLabel,
		UntoggleEndpoint: cfg.UntoggleEndpoint,
	}.Validate()
	return toggleActionNode{cfg: cfg, tv: tv, method: method}
}

type buttonNode struct {
	cfg ButtonConfig
	v   ButtonVariant
	typ string
}

func (n buttonNode) RenderTo(w *render.Buf) {
	buttonStyle.Register()
	if n.cfg.Icon != "" || n.cfg.IconOnly || n.cfg.Shortcut != "" {
		w.WriteHTML(Button(n.cfg))
		return
	}
	var stack [24]attrKV
	kvs := appendButtonNodeExtrasAndActions(stack[:0], n.cfg)
	kvs = append(kvs, attrKV{k: "class", v: buttonNodeClass(n.v, n.cfg)})
	kvs = appendAttrKV(kvs, "aria-label", n.cfg.AriaLabel)
	if n.cfg.Disabled {
		kvs = append(kvs, attrKV{k: "disabled", v: ""})
	}
	kvs = appendAttrKV(kvs, "id", n.cfg.ID)
	kvs = append(kvs, attrKV{k: "type", v: n.typ})

	w.WriteString("<button")
	writeSortedAttrs(w, kvs)
	w.WriteString(` data-cui-comp="ui-button">`)
	w.WriteEscaped(n.cfg.Label)
	w.WriteString("</button>")
}

func buttonNodeClass(v ButtonVariant, cfg ButtonConfig) string {
	var b strings.Builder
	b.WriteString(buttonClassTokens(v, cfg.Size))
	extra := cfg.Class
	if cfg.QuietUntilDirty {
		extra = strings.TrimSpace("fui-button--until-dirty " + extra)
	}
	if extra = strings.TrimSpace(extra); extra != "" {
		b.WriteByte(' ')
		b.WriteString(extra)
	}
	return b.String()
}

func appendButtonNodeExtrasAndActions(kvs []attrKV, cfg ButtonConfig) []attrKV {
	action, extra := splitButtonAttrs(cfg.ExtraAttrs)
	if len(action) == 0 {
		kvs = appendSafeMap(kvs, headless.Safe(extra, "type", "disabled", "href", "popovertarget"))
		return appendValidatedActionNode(kvs, cfg.Action)
	}
	merged := mergeButtonAction(cfg.Action, action)
	validated := headless.ButtonProps{Action: merged}.ValidateAction()
	kvs = appendSafeMap(kvs, headless.Safe(extra, "type", "disabled", "href", "popovertarget"))
	for k, v := range validated {
		kvs = append(kvs, attrKV{k: k, v: v})
	}
	return kvs
}

func appendValidatedActionNode(dst []attrKV, act interactive.Action) []attrKV {
	if act.IsZero() {
		return dst
	}
	start := len(dst)
	hasConfirm := false
	act.VisitAttrs(func(k, v string) {
		if k == "data-cui-confirm" {
			hasConfirm = true
		}
		dst = append(dst, attrKV{k: k, v: v})
	})
	hasClose, hasRPC := false, false
	hasSuccessAction, hasSuccessToast := false, false
	for _, kv := range dst[start:] {
		headless.ValidateButtonActionAttr(kv.k, kv.v, hasConfirm)
		switch kv.k {
		case "data-cui-action":
			hasClose = true
		case "data-cui-rpc":
			hasRPC = true
		case "data-cui-rpc-success-action":
			hasSuccessAction = true
		case "data-cui-rpc-success-toast":
			hasSuccessToast = true
		}
	}
	if hasClose && hasRPC {
		panic("headless: Action carries data-cui-action=\"close\" beside data-cui-rpc — the runtime fires the request and never reaches the close; a close after a request is data-cui-rpc-close")
	}
	if hasSuccessAction && !hasSuccessToast {
		panic("headless: Action carries data-cui-rpc-success-action with no data-cui-rpc-success-toast — the action rides the success toast")
	}
	return dst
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
	colEmpty []string
	colClose []string
	cards    bool

	rowID                  string
	rowStart, nextCol      int
	rowContent, hasContent bool
	leadingEmpty           []Row
}

// Start opens a <tr> element.
func (rw *DataTableRowWriter) Start(id string) {
	rw.rowStart, rw.rowID = rw.w.Len(), id
	rw.nextCol, rw.rowContent = 0, false
	rw.openRow(false)
}

func (rw *DataTableRowWriter) openRow(internal bool) {
	rw.w.WriteString("<tr")
	if internal {
		rw.w.WriteString(` data-cui-internal=""`)
	}
	if id := rw.rowID; id != "" {
		rw.w.WriteAttr("id", id)
	}
	rw.w.WriteString(` role="row">`)
}

// Cell streams cell colIdx inside its precomputed <td>/<th> wrapper.
func (rw *DataTableRowWriter) Cell(colIdx int, fn func(w *render.Buf)) {
	rw.fillUntil(colIdx)
	start := rw.w.Len()
	rw.w.WriteString(rw.colOpen[colIdx])
	content := rw.w.Len()
	if rw.cards {
		rw.w.WriteString(`<span class="fui-data-table__value">`)
	}
	fn(rw.w)
	if rw.cards {
		rw.w.WriteString(`</span>`)
	}
	if rw.w.Len() == content {
		rw.w.Truncate(start)
		return
	}
	rw.rowContent, rw.hasContent = true, true
	rw.nextCol = colIdx + 1
	rw.w.WriteString(rw.colClose[colIdx])
}

func (rw *DataTableRowWriter) fillUntil(end int) {
	for rw.nextCol < end {
		rw.w.WriteString(rw.colEmpty[rw.nextCol])
		rw.w.WriteString(rw.colClose[rw.nextCol])
		rw.nextCol++
	}
}

// End closes the <tr> element.
func (rw *DataTableRowWriter) End() {
	if !rw.rowContent {
		if !rw.hasContent {
			rw.leadingEmpty = append(rw.leadingEmpty, Row{ID: rw.rowID})
		}
		rw.w.Truncate(rw.rowStart)
		rw.openRow(true)
		rw.nextCol = 0
	}
	rw.fillUntil(len(rw.colOpen))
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
	dataTableStyle.Register()
	headless.EnsureBehaviorRegistered()
	cfg := n.cfg
	rowCount := len(cfg.Rows)
	if cfg.RenderRow != nil {
		rowCount = cfg.RowCount
	}
	if rowCount == 0 {
		w.WriteHTML(DataTableRows(cfg.toTableConfig(), cfg.Columns, nil))
		return
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	baseCfg := cfg.toTableConfig()
	hCols := dataTableColumns(cfg.Columns, cfg.Responsive, false)
	headless.TableProps{Columns: hCols, Path: cfg.Path}.ValidateStructure()
	colOpen, colEmpty, colClose := buildDataTableCellTemplates(hCols)

	start := w.Len()
	writeDataTableOpen(w, ctx, cfg, hCols)
	writeDataTableCaptionAndHead(w, ctx, cfg, hCols)

	rw := DataTableRowWriter{w: w, colOpen: colOpen, colEmpty: colEmpty, colClose: colClose, cards: cfg.Responsive == ResponsiveCards}
	if cfg.RenderRow != nil {
		for i := range rowCount {
			cfg.RenderRow(i, &rw)
		}
	} else {
		for _, r := range cfg.Rows {
			writeDataTableNodeRow(&rw, r)
		}
	}

	// Only an entirely empty table gives ownership to the scroll region.
	// Replay its row IDs through Table without evaluating any cell twice.
	if !rw.hasContent {
		w.Truncate(start)
		w.WriteHTML(DataTableRows(baseCfg, cfg.Columns, rw.leadingEmpty))
		return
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

func buildDataTableCellTemplates(hCols []headless.Column) ([]string, []string, []string) {
	colOpen := make([]string, len(hCols))
	colEmpty := make([]string, len(hCols))
	colClose := make([]string, len(hCols))
	for j, col := range hCols {
		colOpen[j], colEmpty[j], colClose[j] = buildSingleCellTemplate(col)
	}
	return colOpen, colEmpty, colClose
}

func buildSingleCellTemplate(col headless.Column) (string, string, string) {
	open := renderCellTemplate(col, false)
	empty := renderCellTemplate(col, true)
	tag := "td"
	if col.RowHeader {
		tag = "th"
	}
	return open, empty, "</" + tag + ">"
}

func renderCellTemplate(col headless.Column, internal bool) string {
	var cb strings.Builder
	tag, role := "td", "cell"
	if col.RowHeader {
		tag, role = "th", "rowheader"
	}
	cb.WriteByte('<')
	cb.WriteString(tag)
	if cls := dataTableClasses.get().Variant(headless.PartCell, col.Variant); cls != "" {
		cb.WriteString(` class="`)
		cb.WriteString(render.Escape(cls))
		cb.WriteByte('"')
	}
	if internal {
		cb.WriteString(` data-cui-internal=""`)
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
	return cb.String()
}

func dataTableRootClass(cfg DataTableNodeConfig) string {
	rootClass := cfg.Class
	switch cfg.Responsive {
	case ResponsiveCards:
		rootClass = "fui-data-table--responsive-cards " + rootClass
	case ResponsiveRows:
		rootClass = "fui-data-table--responsive-rows " + rootClass
	}
	if cfg.Flush {
		rootClass = "fui-data-table--flush " + rootClass
	}
	rootClass = strings.TrimSpace(rootClass)
	if rootClass == "" {
		return "fui-data-table"
	}
	return "fui-data-table " + rootClass
}

func writeDataTableOpen(w *render.Buf, ctx context.Context, cfg DataTableNodeConfig, hCols []headless.Column) {
	class := dataTableRootClass(cfg)
	ann := cfg.Summary
	if cfg.SortBy != "" {
		ann = headless.TableAnnouncement(headless.TableProps{
			Columns: hCols,
			SortBy:  cfg.SortBy,
			SortDir: headless.SortDir(cfg.SortDir),
			Summary: cfg.Summary,
			Strings: stringsForReadOnly(ctx),
		})
	}
	safe := headless.Safe(cfg.ExtraAttrs, "class", "id")
	w.WriteString("<div")
	if len(safe) == 0 {
		w.WriteAttr("class", class)
		w.WriteString(` data-hui-table=""`)
		if ann != "" {
			w.WriteAttr("data-hui-table-announcement", ann)
		}
		if cfg.ID != "" {
			w.WriteAttr("id", cfg.ID)
		}
	} else {
		var stack [16]attrKV
		kvs := appendSafeMap(stack[:0], safe)
		kvs = append(kvs, attrKV{k: "class", v: class}, attrKV{k: "data-hui-table", v: ""})
		kvs = appendAttrKV(kvs, "data-hui-table-announcement", ann)
		kvs = appendAttrKV(kvs, "id", cfg.ID)
		writeSortedAttrs(w, kvs)
	}
	w.WriteString(` data-cui-comp="ui-data-table">`)
}

func writeDataTableCaptionAndHead(w *render.Buf, ctx context.Context, cfg DataTableNodeConfig, hCols []headless.Column) {
	capID := headless.TableProps{ID: cfg.ID, Caption: cfg.Caption}.CaptionID()
	w.WriteString(`<div`)
	if capID != "" {
		w.WriteAttr("aria-labelledby", capID)
	}
	w.WriteString(` class="fui-data-table__scroll" data-hui-table-scroll="" role="region" tabindex="0"><table class="fui-data-table__table" role="table">`)
	if cfg.Caption != "" {
		w.WriteString(`<caption class="fui-data-table__caption`)
		if cfg.CaptionHidden {
			w.WriteString(" fui-visually-hidden")
		}
		w.WriteString(`" data-cui-internal=""`)
		w.WriteAttr("id", capID)
		w.PutByte('>')
		w.WriteEscaped(cfg.Caption)
		w.WriteString("</caption>")
	}
	var hdrProps headless.TableProps
	hdrReady := false
	w.WriteString(`<thead data-cui-internal="" role="rowgroup"><tr role="row">`)
	for _, col := range hCols {
		if col.Sortable || col.SelectAll != "" || len(col.HeaderAttrs) > 0 {
			if !hdrReady {
				hdrProps = headless.TableProps{
					Path:    cfg.Path,
					Query:   cfg.Query,
					SortBy:  cfg.SortBy,
					SortDir: headless.SortDir(cfg.SortDir),
					Strings: stringsForReadOnly(ctx),
				}
				hdrReady = true
			}
			w.WriteHTML(hdrProps.HeaderCell(dataTableClasses.get(), col))
			continue
		}
		writeDataTableHeaderCell(w, col)
	}
	w.WriteString(`</tr></thead><tbody role="rowgroup">`)
}

func writeDataTableHeaderCell(w *render.Buf, col headless.Column) {
	w.WriteString(`<th`)
	if col.Header == "" {
		w.WriteString(` aria-hidden="true"`)
	}
	if cls := dataTableClasses.get().Variant(headless.PartHeader, col.Variant); cls != "" {
		w.WriteAttr("class", cls)
	}
	w.WriteString(` role="columnheader" scope="col">`)
	w.WriteEscaped(col.Header)
	w.WriteString("</th>")
}

func writeDataTableNodeRow(rw *DataTableRowWriter, r NodeRow) {
	if len(r.Cells) > len(rw.colOpen) {
		panic("ui: DataTableNode row has more cells than declared columns")
	}
	rw.Start(r.ID)
	for j, cell := range r.Cells {
		if cell != nil {
			rw.Cell(j, cell.RenderTo)
		}
	}
	rw.End()
}

// DataTableNode returns a lazy [render.Node] for [DataTable].
func DataTableNode(cfg DataTableNodeConfig) render.Node {
	if len(cfg.Columns) == 0 {
		panic("ui: DataTable requires at least one Column")
	}
	for _, c := range cfg.Columns {
		if c.Key == "" {
			panic("ui: DataTable Column requires Key")
		}
	}
	if cfg.CaptionHidden && cfg.Caption == "" {
		panic("ui: DataTableConfig.CaptionHidden without Caption — there is no caption to hide; the caption is what names the table and its scroll region for assistive technology, so set Caption or drop CaptionHidden")
	}
	if cfg.Responsive == ResponsiveRows && !hasPhoneTitle(cfg.Columns) {
		panic("ui: DataTable ResponsiveRows needs one Column with Phone: PhoneTitle; the phone row has no line that names the record")
	}
	headless.TableProps{Columns: dataTableColumns(cfg.Columns, cfg.Responsive, false), Path: cfg.Path}.ValidateStructure()
	for _, r := range cfg.Rows {
		if len(r.Cells) > len(cfg.Columns) {
			panic("ui: DataTableNode row has more cells than declared columns")
		}
	}
	return dataTableNode{cfg: cfg}
}
