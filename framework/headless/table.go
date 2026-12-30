package headless

import (
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// Table parts. PartRoot is the wrapper, PartScroll the focusable scroll region, PartTable the table.
const (
	PartTable       Part = "table"
	PartScroll      Part = "scroll"
	PartHead        Part = "head"
	PartRow         Part = "row"
	PartSort        Part = "sort"
	PartCell        Part = "cell"
	PartEmpty       Part = "empty"
	PartTableSelect Part = "table-select" // the label around a select-all checkbox
)

// Column describes one table column.
type Column struct {
	Key         string     // required: the sort value and the key Row.Cells match by
	Header      string     // may be empty: an actions or icon column
	RowHeader   bool       // renders each body cell as a row header
	Sortable    bool       // the header becomes a sort anchor
	HeaderAttrs html.Attrs // through Safe, on this column's <th>
	CellAttrs   html.Attrs // through Safe, on every <td> under it
	SelectAll   string     // the header becomes a checkbox governing the row checkboxes of this name
	Variant     string     // class-map vocabulary for the <th> and every <td>
}

// Row is one table row, in ui.DataTable's shape.
type Row struct {
	ID    string                 // the <tr> id, for a keyed swap
	Cells map[string]render.HTML // by column Key; a key naming no column panics
}

// SortDir is the direction of a sort.
type SortDir string

const (
	SortAsc  SortDir = "asc"
	SortDesc SortDir = "desc"
)

// TableProps configures a table.
type TableProps struct {
	Columns []Column // required
	Rows    []Row
	Caption string // the table's only name, escaped text

	SortBy  string  // the active sort column's Key; empty sorts nothing
	SortDir SortDir // empty means ascending

	Path      string     // same-origin path the sort hrefs point at; empty is the current document
	Query     url.Values // the query the screen carries, kept across a sort
	SortParam string     // "sort" by default
	DirParam  string     // "dir" by default

	Island Island // set when the table is embedded in a region: sort anchors carry the RPC contract

	// RowClick lets primary clicks on non-interactive parts of a body row
	// activate its row-header link (falling back to the first cell link).
	RowClick bool

	Empty   render.HTML // the one body cell spanning every column when there are no rows
	Summary string      // the caller's sentence about the result window, appended to the announcement
	Footer  render.HTML // rendered after the scroll region, never inside the table

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts    // nothing is fillable
	Strings *Strings // nil means the English defaults
}

// Table renders a wrapper (PartRoot) holding a focusable scroll region around the
// table, the footer, and a status the behaviour announces through.
func Table(p TableProps, s Classes) render.HTML {
	ensureBehavior()
	if p.RowClick {
		ensureRowClickBehavior()
	}
	b, w := p.Parts.Box(s), p.Strings.readOnly()
	validateTableProps(p)
	hasContent := tableHasContent(p)
	sortParam, dirParam, capID := orDefault(p.SortParam, "sort"), orDefault(p.DirParam, "dir"), tableCaptionID(p)
	var capEl render.HTML
	if p.Caption != "" {
		capEl = b.El("caption", PartCaption, internalIf(hasContent, kv("id", capID)), render.Text(p.Caption))
	}
	scrollRegion := b.El("div", PartScroll, tableScrollAttrs(hasContent, capID),
		b.El("table", PartTable, kv("role", "table"), capEl, tableHead(b, p, w, sortParam, dirParam, hasContent), tableBody(b, p, hasContent)))
	return b.El("div", PartRoot, tableRootAttrs(p, w),
		scrollRegion, p.Footer,
		b.El("span", PartStatus, Internal(Mark(kv("role", "status"), "data-hui-table-status"))))
}

// ValidateStructure checks p's columns, island configuration, and same-origin
// Path contract without inspecting Row cell maps.
func (p TableProps) ValidateStructure() {
	if len(p.Columns) == 0 {
		panic("headless: Table requires Columns — a table with no columns has no cells to render and, empty, a slot spanning nothing")
	}
	if !p.Island.zero() {
		p.Island.check()
	}
	validateTablePath(p.Path)
	validateTableColumns(p.Columns)
}

func validateTableProps(p TableProps) {
	p.ValidateStructure()
	cols := make(map[string]bool, len(p.Columns))
	for _, col := range p.Columns {
		cols[col.Key] = true
	}
	validateTableRowCells(p.Rows, cols)
}

func validateTablePath(path string) {
	checkPathNoQuery("Table", path, "the carry belongs in Query, where it survives the sort; a Path query is silently replaced, and a value lost with no error is the defect this component exists to make structural")
}

func validateTableColumns(columns []Column) map[string]bool {
	cols := make(map[string]bool, len(columns))
	for i, col := range columns {
		if col.Key == "" {
			panic("headless: Table column " + strconv.Itoa(i) + " has no Key — Row.Cells are matched by column Key, so a column without one can neither be sorted nor receive a cell")
		}
		if cols[col.Key] {
			panic("headless: Table has two columns with the Key " + strconv.Quote(col.Key) + " — Row.Cells are matched by Key, so a repeated one is two columns claiming one cell")
		}
		cols[col.Key] = true
	}
	return cols
}

func validateTableRowCells(rows []Row, cols map[string]bool) {
	for _, r := range rows {
		for k := range r.Cells {
			if !cols[k] {
				panicUnknownRowCell(r.Cells, cols)
			}
		}
	}
}

func panicUnknownRowCell(cells map[string]render.HTML, cols map[string]bool) {
	for _, sk := range slices.Sorted(maps.Keys(cells)) {
		if !cols[sk] {
			panic("headless: Table Row cells name " + strconv.Quote(sk) +
				", which is no column's Key — a cell key that matches no column is a typo, not an omission; give the column that Key or drop the cell")
		}
	}
}

func tableCaptionID(p TableProps) string {
	if p.Caption == "" {
		return ""
	}
	return orDefault(p.ID, slugID("table", p.Caption)) + "-caption"
}

func tableScrollAttrs(hasContent bool, capID string) html.Attrs {
	return internalIf(!hasContent, Mark(kv("tabindex", "0", "role", "region", "aria-labelledby", capID), "data-hui-table-scroll"))
}

func tableRootAttrs(p TableProps, w *Strings) html.Attrs {
	own := Flag(Mark(rootAttrs(p.ExtraAttrs, p.ID), "data-hui-table"), "data-hui-table-row-click", p.RowClick)
	if !p.Island.zero() {
		own["data-hui-table-signal"] = p.Island.Signal
	}
	attrsSet(own, "data-hui-table-announcement", tableAnnouncement(p, w))
	return own
}

// CaptionID returns the caption element ID [Table] uses for p.Caption.
func (p TableProps) CaptionID() string { return tableCaptionID(p) }

// TableAnnouncement returns the localized sort announcement combined with
// p.Summary, matching the data-hui-table-announcement attribute emitted by [Table].
func TableAnnouncement(p TableProps) string { return tableAnnouncement(p, p.Strings.readOnly()) }

func tableHasContent(p TableProps) bool {
	if len(p.Rows) == 0 {
		return p.Empty != "" && !ownedSlot(p.Empty)
	}
	for _, r := range p.Rows {
		for _, v := range r.Cells {
			if v != "" {
				return true
			}
		}
	}
	return false
}

// tableAnnouncement is the sort sentence plus the caller's Summary; no sort and no Summary is none.
func tableAnnouncement(p TableProps, w *Strings) string {
	if p.SortBy == "" {
		return p.Summary
	}
	name := p.SortBy
	for _, col := range p.Columns {
		if col.Key == p.SortBy {
			name = orDefault(col.Header, name)
			break
		}
	}
	dir := w.SortAscending
	if p.SortDir == SortDesc {
		dir = w.SortDescending
	}
	sentence := w.fill(w.TableSortedBy, "column", name, "direction", dir)
	if p.Summary != "" {
		sentence += " " + p.Summary
	}
	return sentence
}

func tableHead(b Box, p TableProps, w *Strings, sortParam, dirParam string, hasContent bool) render.HTML {
	cells := make([]render.HTML, len(p.Columns))
	for i, col := range p.Columns {
		cells[i] = tableHeaderCell(b, p, w, col, sortParam, dirParam)
	}
	return b.El("thead", PartHead, internalIf(hasContent, kv("role", "rowgroup")),
		b.El("tr", PartRow, kv("role", "row"), cells...))
}

// HeaderCell renders a single table header cell with the same sort-link,
// aria-sort, SelectAll, and HeaderAttrs contract as [Table].
func (p TableProps) HeaderCell(s Classes, col Column) render.HTML {
	validateTablePath(p.Path)
	if !p.Island.zero() {
		p.Island.check()
	}
	return tableHeaderCell(p.Parts.Box(s), p, p.Strings.readOnly(), col, orDefault(p.SortParam, "sort"), orDefault(p.DirParam, "dir"))
}

func tableHeaderBase(b Box, col Column, ariaSort string, ariaHidden bool) html.Attrs {
	th := putKV(Safe(col.HeaderAttrs, "scope", "role", "aria-sort", "aria-hidden", "class"),
		"scope", "col", "role", "columnheader", "aria-sort", ariaSort, "class", b.Classes.Variant(PartHeader, col.Variant))
	if ariaHidden {
		th["aria-hidden"] = "true"
	}
	return th
}

func tableHeaderCell(b Box, p TableProps, w *Strings, col Column, sortParam, dirParam string) render.HTML {
	if col.SelectAll != "" {
		if col.Sortable {
			panic("headless: Table Column " + strconv.Quote(col.Key) + " is SelectAll and Sortable; a header holds one control")
		}
		box := kv("type", "checkbox", "aria-label", orDefault(col.Header, w.TableSelectAll), "data-hui-table-select-all", col.SelectAll)
		return b.El("th", PartHeader, tableHeaderBase(b, col, "", false),
			b.El("label", PartTableSelect, nil, b.El("input", PartControl, box)))
	}
	if !col.Sortable {
		return b.El("th", PartHeader, tableHeaderBase(b, col, "", col.Header == ""), render.Text(col.Header))
	}
	return tableSortableHeader(b, p, w, col, sortParam, dirParam)
}

func tableSortableHeader(b Box, p TableProps, w *Strings, col Column, sortParam, dirParam string) render.HTML {
	next, ariaSort := SortAsc, ""
	if p.SortBy != "" && col.Key == p.SortBy {
		if p.SortDir == SortDesc {
			ariaSort, next = "descending", SortAsc
		} else {
			ariaSort, next = "ascending", SortDesc
		}
	}
	href := tableSortHref(p, col.Key, next, sortParam, dirParam)
	a := kv("href", href)
	if col.Header == "" {
		a["aria-label"] = w.fill(w.TableSortBy, "column", col.Key)
	}
	if !p.Island.zero() {
		a["data-hui-table-sort"] = col.Key
		a = Merge(a, p.Island.attrs(href, "GET"))
	}
	return b.El("th", PartHeader, tableHeaderBase(b, col, ariaSort, false), b.El("a", PartSort, a, render.Text(col.Header)))
}

// tableSortHref builds a sort href through net/url: the carried query with sort and dir set.
func tableSortHref(p TableProps, key string, dir SortDir, sortParam, dirParam string) string {
	q := scrubbedQuery(p.Query)
	q.Set(sortParam, key)
	q.Set(dirParam, string(dir))
	return queryHref("Table", p.Path, q)
}

// scrubbedQuery copies q without C0 control bytes and DEL, dropping a key or value that scrubs to empty.
func scrubbedQuery(q url.Values) url.Values {
	out := url.Values{}
	for k, vs := range q {
		if k = scrubControlBytes(k); k == "" {
			continue
		}
		for _, v := range vs {
			if v == "" {
				out.Add(k, v)
			} else if v = scrubControlBytes(v); v != "" {
				out.Add(k, v)
			}
		}
	}
	return out
}

// scrubControlBytes removes every C0 control byte and DEL from s.
func scrubControlBytes(s string) string {
	if !hasControlBytes(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r >= 0x20 && r != 0x7f {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func tableBody(b Box, p TableProps, hasContent bool) render.HTML {
	if len(p.Rows) == 0 {
		if p.Empty == "" {
			return b.El("tbody", PartBody, kv("role", "rowgroup"))
		}
		return b.El("tbody", PartBody, kv("role", "rowgroup"),
			b.El("tr", PartRow, kv("role", "row"),
				b.El("td", PartEmpty, kv("role", "cell", "colspan", strconv.Itoa(len(p.Columns))), p.Empty)))
	}
	if canFastTableBody(b) {
		return tableBodyFast(b, p, hasContent)
	}
	rows := make([]render.HTML, len(p.Rows))
	for i, r := range p.Rows {
		cells := make([]render.HTML, len(p.Columns))
		rowContent := false
		for j, col := range p.Columns {
			content := r.Cells[col.Key]
			rowContent = rowContent || content != ""
			cells[j] = tableBodyCell(b, col, content, hasContent)
		}
		rows[i] = b.El("tr", PartRow, internalIf(hasContent && !rowContent, kv("role", "row", "id", r.ID)), cells...)
	}
	return b.El("tbody", PartBody, kv("role", "rowgroup"), rows...)
}

func canFastTableBody(b Box) bool {
	return len(b.Over[PartBody]) == 0 && len(b.Over[PartRow]) == 0 && len(b.Over[PartCell]) == 0 && len(b.Binds) == 0
}

type tableColTemplate struct {
	key, open, openEmpty, close string
}

func buildTableColTemplates(b Box, cols []Column, hasContent bool) []tableColTemplate {
	tpls := make([]tableColTemplate, len(cols))
	for j, col := range cols {
		closeTag := "</td>"
		if col.RowHeader {
			closeTag = "</th>"
		}
		filled := string(tableBodyCell(b, col, "x", hasContent))
		open := filled[:len(filled)-len(closeTag)-1]
		openEmpty := open
		if hasContent {
			empty := string(tableBodyCell(b, col, "", true))
			openEmpty = empty[:len(empty)-len(closeTag)]
		}
		tpls[j] = tableColTemplate{key: col.Key, open: open, openEmpty: openEmpty, close: closeTag}
	}
	return tpls
}

func tableBodyFast(b Box, p TableProps, hasContent bool) render.HTML {
	tpls := buildTableColTemplates(b, p.Columns, hasContent)
	bodyEmpty := string(b.El("tbody", PartBody, html.Attrs{"role": "rowgroup"}))
	bodyOpen, rowCls := bodyEmpty[:len(bodyEmpty)-len("</tbody>")], b.Classes.Class(PartRow)

	est := len(bodyOpen) + len("</tbody>") + len(p.Rows)*32
	for _, r := range p.Rows {
		for _, t := range tpls {
			est += len(t.open) + len(t.close) + len(r.Cells[t.key])
		}
	}
	var sb strings.Builder
	sb.Grow(est)
	sb.WriteString(bodyOpen)
	for _, r := range p.Rows {
		writeTableRowOpen(&sb, rowCls, r.ID, hasContent && tableRowEmpty(r, tpls))
		for _, t := range tpls {
			cell := string(r.Cells[t.key])
			if cell == "" {
				sb.WriteString(t.openEmpty)
			} else {
				sb.WriteString(t.open)
				sb.WriteString(cell)
			}
			sb.WriteString(t.close)
		}
		sb.WriteString("</tr>")
	}
	sb.WriteString("</tbody>")
	return render.HTML(sb.String())
}

func tableRowEmpty(r Row, tpls []tableColTemplate) bool {
	for _, t := range tpls {
		if r.Cells[t.key] != "" {
			return false
		}
	}
	return true
}

func writeTableRowOpen(sb *strings.Builder, rowCls, id string, internal bool) {
	sb.WriteString("<tr")
	if rowCls != "" {
		writeElAttr(sb, "class", rowCls)
	}
	if internal {
		sb.WriteString(` data-cui-internal=""`)
	}
	if id != "" {
		writeElAttr(sb, "id", id)
	}
	sb.WriteString(` role="row">`)
}

func tableBodyCell(b Box, col Column, content render.HTML, hasContent bool) render.HTML {
	tag, td := "td", kv("role", "cell", "data-label", col.Header, "class", b.Classes.Variant(PartCell, col.Variant))
	if col.RowHeader {
		tag, td["role"], td["scope"] = "th", "rowheader", "row"
	}
	return b.El(tag, PartCell, Merge(Safe(col.CellAttrs, "role", "data-label", "class", "scope"), internalIf(hasContent && content == "", td)), content)
}

func registerSpec_table_1() {
	registerBuiltin(Spec{
		Name: "Table", Anatomy: []Part{PartRoot, PartScroll, PartTable, PartCaption, PartHead, PartRow, PartHeader, PartSort, PartBody, PartCell, PartEmpty, PartStatus, PartTableSelect, PartControl},
		Hooks: []string{"data-hui-table", "data-hui-table-signal", "data-hui-table-sort", "data-hui-table-scroll", "data-hui-table-status", "data-hui-table-announcement", "data-hui-table-select-all", "data-hui-table-row-click"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Table(TableProps{
				Caption: "Applications", Path: "/apps", SortBy: "name", SortDir: SortAsc, Parts: parts,
				Columns: []Column{{Key: "pick", SelectAll: "ids"}, {Key: "name", Header: "Name", Sortable: true}, {Key: "env", Header: "Environment", Sortable: true}},
				Rows:    []Row{{ID: "app-1", Cells: map[string]render.HTML{"name": render.Text("blog"), "env": render.Text("production")}}},
			}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("sorted, carrying a query, one header-less sortable column",
					"aria-sort on the active column alone, the href's sort and dir replaced rather than appended so the query the screen carries survives a sort, and the header-less column's anchor named from Strings — an anchor with no text is a control with no name",
					Table(TableProps{
						Caption: "Applications", Path: "/apps", Query: url.Values{"q": {"blog"}, "page": {"3"}, "sort": {"old"}, "dir": {"desc"}}, SortBy: "name", SortDir: SortAsc,
						Columns: []Column{{Key: "name", Header: "Name", Sortable: true}, {Key: "env", Sortable: true}, {Key: "region", Header: "Region"}},
						Rows: []Row{
							{ID: "app-1", Cells: map[string]render.HTML{"name": render.Text("blog"), "env": render.Text("production"), "region": render.Text("eu-1")}},
							{ID: "app-2", Cells: map[string]render.HTML{"name": render.Text("shop"), "env": render.Text("staging"), "region": render.Text("us-1")}},
						},
					}, s)),
				specCase("with a select-all column",
					"the header checkbox governs the row checkboxes its column names, inside this table only; it carries no name, so the form never submits it, and it is named from Strings when its column has no header",
					Table(TableProps{
						Caption: "Applications", Path: "/apps", Columns: []Column{{Key: "pick", SelectAll: "ids"}, {Key: "name", Header: "Name"}},
						Rows: []Row{{ID: "app-1", Cells: map[string]render.HTML{"pick": Choice(ChoiceProps{Type: "checkbox", Name: "ids", Value: "app-1", Label: "Select blog"}, k.For("Choice")), "name": render.Text("blog")}}},
					}, s)),
				specCase("the same table as an island",
					"an embedded table's sort anchors carry the RPC contract beside their hrefs — the page without script, the region update with it, the query shared so the two answer one question — and the endpoint that carries its own query joins rather than stacks a second one; the announcement carries the sort sentence with the caller's Summary appended, for the module to copy into the status after the swap",
					Table(TableProps{
						Path: "/apps", Query: url.Values{"q": {"blog"}}, SortBy: "env", SortDir: SortDesc, Island: Island{Endpoint: "/island/apps?keep=1", Signal: "apps"}, Summary: "Showing 1 of 8",
						Columns: []Column{{Key: "name", Header: "Name", Sortable: true}, {Key: "env", Header: "Environment", Sortable: true}},
						Rows:    []Row{{ID: "app-1", Cells: map[string]render.HTML{"name": render.Text("blog"), "env": render.Text("production")}}},
					}, s)),
				specCase("empty with a slot",
					"an empty result still has named columns and usable sort controls — the head stays — and the one cell that spans them says what the caller means by nothing here, in the caller's words",
					Table(TableProps{
						Caption: "Applications", Path: "/apps", Columns: []Column{{Key: "name", Header: "Name", Sortable: true}, {Key: "env", Header: "Environment"}},
						Empty: render.HTML(`<p>No applications match.</p>`),
					}, s)),
				specCase("with a footer",
					"the footer renders as the scroll region's sibling, not inside the table, so a pager's nav landmark never nests in one — and the region is on the page with and without it, focusable either way",
					Table(TableProps{
						Caption: "Deployments", Columns: []Column{{Key: "app", Header: "Application"}, {Key: "when", Header: "Deployed"}},
						Rows:   []Row{{Cells: map[string]render.HTML{"app": render.Text("blog"), "when": render.Text("2 minutes ago")}}},
						Footer: render.HTML(`<nav aria-label="Deployment pages">Page 1 of 2</nav>`),
					}, s)),
				specCase("clickable rows",
					"RowClick delegates non-interactive body row clicks to the row's primary link while leaving keyboard and assistive technology semantics on the real anchor",
					Table(TableProps{
						Caption: "Projects", RowClick: true,
						Columns: []Column{{Key: "name", Header: "Name", RowHeader: true}, {Key: "status", Header: "Status"}},
						Rows:    []Row{{ID: "proj-1", Cells: map[string]render.HTML{"name": Button(ButtonProps{Label: "Harbor", Href: "/projects/1"}, k.For("Button")), "status": render.Text("Active")}}},
					}, s)),
				specCase("bare, nothing to click",
					"a read-only table is still a table: the caption is its name, the roles and scope are all that assistive technology is given, the header-less actions column is hidden rather than announced empty, and the scroll region is focusable even though this table has nothing to click — overflow is the viewport's decision, not the caller's",
					Table(TableProps{
						Caption: "Recent deployments", Columns: []Column{{Key: "app", Header: "Application"}, {Key: "status", Header: "Status"}, {Key: "actions"}},
						Rows: []Row{{Cells: map[string]render.HTML{"app": render.Text("blog"), "status": render.Text("healthy"), "actions": render.Text("View")}}},
					}, s)),
			}
		},
	})
}
