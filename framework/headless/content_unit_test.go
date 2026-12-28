package headless

import (
	"context"
	"encoding/json"
	stdhtml "html"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/accessibility"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

var anchorHrefAttr = regexp.MustCompile(`<a [^>]*?href="([^"]*)"`)

func renderSortable(p SortableListProps) string { return string(SortableList(p, nil)) }
func renderCarousel(p CarouselProps) string     { return string(Carousel(p, nil)) }
func renderGallery(p GalleryProps) string       { return string(Gallery(p, nil)) }
func renderTree(p JSONTreeProps) string         { return string(JSONTree(p, nil)) }

func sortHrefs(t *testing.T, got render.HTML) []*url.URL {
	t.Helper()
	var out []*url.URL
	for _, m := range anchorHrefAttr.FindAllStringSubmatch(string(got), -1) {
		u, err := url.Parse(stdhtml.UnescapeString(m[1]))
		if err != nil {
			t.Fatalf("sort href %q: %v", m[1], err)
		}
		out = append(out, u)
	}
	return out
}

func hereHrefs(t *testing.T, got render.HTML) []string {
	t.Helper()
	var out []string
	for _, m := range anchorHrefAttr.FindAllStringSubmatch(string(got), -1) {
		out = append(out, stdhtml.UnescapeString(m[1]))
	}
	return out
}

func enterWizard(current int) render.HTML {
	return StepWizard(StepWizardProps{
		Action: "/setup", Current: current,
		Steps: []WizardStep{
			{Heading: "Source"},
			{Heading: "Build", Fields: []render.HTML{render.HTML(`<input id="wf" name="image" aria-label="Image">`)}},
			{Heading: "Deploy"},
		},
	}, nil)
}

func galleryDeeplink(t *testing.T, it GalleryItem) string {
	t.Helper()
	h := renderGallery(GalleryProps{Label: "Photos", Lightbox: GalleryLightbox{Name: "viewer"}, Items: []GalleryItem{it}})
	m := regexp.MustCompile(`data-cui-deeplink="([^"]*)"`).FindStringSubmatch(h)
	if m == nil {
		t.Fatalf("no deeplink: %s", h)
	}
	return stdhtml.UnescapeString(m[1])
}

func runtimeDeeplinkParse(raw string) map[string]string {
	got := map[string]string{}
	for _, pair := range strings.Split(raw, "&") {
		if eq := strings.IndexByte(pair, '='); eq >= 0 {
			k, _ := url.PathUnescape(pair[:eq])
			v, _ := url.PathUnescape(pair[eq+1:])
			got[k] = v
		}
	}
	return got
}

// --- Table ---

func TestTableCarriesTheContractOnItsSortAnchors(t *testing.T) {
	col := []Column{{Key: "name", Header: "Name", Sortable: true}}
	plain := Table(TableProps{Path: "/apps", Columns: col, SortBy: "name", SortDir: SortAsc}, nil)
	hasAll(t, plain, `href="/apps?dir=desc&amp;sort=name"`)
	hasNone(t, plain, "data-cui-rpc")
	island := Table(TableProps{Path: "/apps", Columns: col, SortBy: "name", SortDir: SortAsc, Island: fixtureIsland}, nil)
	hasAll(t, island, `href="/apps?dir=desc&amp;sort=name"`, `data-cui-rpc="/island/apps?dir=desc&amp;sort=name"`,
		`data-cui-rpc-method="GET"`, `data-cui-rpc-signal="apps"`, `data-cui-push-state="/apps?dir=desc&amp;sort=name"`)
	hasAll(t, Table(TableProps{Path: "/apps", Island: Island{Endpoint: "/island/apps?keep=1", Signal: "apps"}, Columns: col}, nil),
		`data-cui-rpc="/island/apps?dir=asc&amp;keep=1&amp;sort=name"`)
	smuggled := Table(TableProps{Path: "/apps", Island: fixtureIsland, Columns: col, ExtraAttrs: map[string]string{"data-cui-rpc": "/evil"}}, nil)
	hasNone(t, smuggled, "/evil")
	hasAll(t, smuggled, `data-cui-rpc="/island/apps?dir=asc&amp;sort=name"`)
}

func TestTableBehaviourHooks(t *testing.T) {
	cols := []Column{{Key: "name", Header: "Name", Sortable: true}, {Key: "env", Header: "Environment", Sortable: true}}
	island := Table(TableProps{Columns: cols, SortBy: "name", Island: Island{Endpoint: "/island/apps", Signal: "apps"}}, nil)
	hasAll(t, island, `data-hui-table=""`, `data-hui-table-signal="apps"`, `data-hui-table-sort="name"`,
		`data-hui-table-sort="env"`, `data-hui-table-scroll=""`, `<span data-cui-internal="" data-hui-table-status="" role="status"></span>`)
	plain := Table(TableProps{Columns: cols, SortBy: "name"}, nil)
	hasAll(t, plain, `data-hui-table=""`, `data-hui-table-scroll=""`, `<span data-cui-internal="" data-hui-table-status="" role="status"></span>`)
	hasNone(t, plain, "data-hui-table-signal", "data-hui-table-sort")
}

func TestTableAnnouncementIsComposedOnTheServer(t *testing.T) {
	cols := []Column{{Key: "name", Header: "Name", Sortable: true}, {Key: "env", Sortable: true}}
	hasAll(t, Table(TableProps{Columns: cols, SortBy: "name"}, nil), `data-hui-table-announcement="Sorted by Name, ascending"`)
	hasAll(t, Table(TableProps{Columns: cols, SortBy: "env", SortDir: SortDesc}, nil), `data-hui-table-announcement="Sorted by env, descending"`)
	hasAll(t, Table(TableProps{Columns: cols, SortBy: "name", Summary: "Showing 8 of 10"}, nil), `data-hui-table-announcement="Sorted by Name, ascending Showing 8 of 10"`)
	hasAll(t, Table(TableProps{Columns: cols, Summary: "Showing 8 of 10"}, nil), `data-hui-table-announcement="Showing 8 of 10"`)
	hasNone(t, Table(TableProps{Columns: cols}, nil), "data-hui-table-announcement")
}

func TestTableAnnouncementIsTranslated(t *testing.T) {
	w := DefaultStrings()
	w.TableSortedBy, w.SortAscending = "Trié par {{column}}, {{direction}}", "ascendant"
	got := Table(TableProps{Columns: []Column{{Key: "name", Header: "Nom", Sortable: true}}, SortBy: "name", Strings: w}, nil)
	hasAll(t, got, `data-hui-table-announcement="Trié par Nom, ascendant"`)
	hasNone(t, got, "Sorted by")
}

func TestTableSortMarksOnlyTheActiveColumn(t *testing.T) {
	cols := []Column{{Key: "name", Header: "Name", Sortable: true}, {Key: "env", Header: "Environment", Sortable: true}, {Key: "region", Header: "Region"}}
	asc := Table(TableProps{Path: "/apps", Columns: cols, SortBy: "name", SortDir: SortAsc}, nil)
	hasAll(t, asc, `<th aria-sort="ascending" role="columnheader" scope="col"><a href="/apps?dir=desc&amp;sort=name">Name</a></th>`+
		`<th role="columnheader" scope="col"><a href="/apps?dir=asc&amp;sort=env">Environment</a></th>`+
		`<th role="columnheader" scope="col">Region</th>`)
	hasNone(t, asc, `aria-sort="none"`)
	if hrefs := sortHrefs(t, asc); len(hrefs) != 2 || hrefs[0].Query().Get("dir") != "desc" || hrefs[1].Query().Get("dir") != "asc" {
		t.Fatalf("asc sort hrefs = %v", hrefs)
	}
	desc := Table(TableProps{Path: "/apps", Columns: cols, SortBy: "name", SortDir: SortDesc}, nil)
	hasAll(t, desc, `<th aria-sort="descending" role="columnheader" scope="col"><a href="/apps?dir=asc&amp;sort=name">Name</a></th>`)
	if got := sortHrefs(t, desc)[0].Query().Get("dir"); got != "asc" {
		t.Errorf("desc flipped to %q", got)
	}
}

func TestTableSortReplacesTheSortAndCarriesTheQuery(t *testing.T) {
	col := []Column{{Key: "name", Header: "Name", Sortable: true}}
	u := sortHrefs(t, Table(TableProps{Path: "/apps", Query: url.Values{"q": {"x"}, "page": {"3"}, "sort": {"old"}, "dir": {"desc"}}, Columns: col}, nil))[0]
	q := u.Query()
	if u.Path != "/apps" || q.Get("q") != "x" || q.Get("page") != "3" || q.Get("sort") != "name" || q.Get("dir") != "asc" || len(q["sort"]) != 1 || len(q["dir"]) != 1 {
		t.Errorf("sort URL wrong: %v", u)
	}
	nq := sortHrefs(t, Table(TableProps{Path: "/apps", SortParam: "orderBy", DirParam: "order", Columns: col}, nil))[0].Query()
	if nq.Get("orderBy") != "name" || nq.Get("order") != "asc" || nq.Has("sort") {
		t.Errorf("named sort params wrong: %v", nq)
	}
	if href := hereHrefs(t, Table(TableProps{Columns: col}, nil))[0]; href != "?dir=asc&sort=name" {
		t.Errorf("empty Path href = %q", href)
	}
}

func TestTableRefusesWhatItCannotRender(t *testing.T) {
	sortable := []Column{{Key: "name", Header: "Name", Sortable: true}}
	refuse(t, "Columns", func() { Table(TableProps{Empty: render.HTML("<p>nothing</p>")}, nil) })
	refuse(t, "Key", func() { Table(TableProps{Columns: []Column{{Header: "Name"}}}, nil) })
	refuse(t, "two columns", func() {
		Table(TableProps{Columns: []Column{{Key: "name", Header: "Name"}, {Key: "name", Header: "Also name"}}}, nil)
	})
	refuse(t, "owner", func() {
		Table(TableProps{Columns: sortable, Rows: []Row{{Cells: map[string]render.HTML{"owner": render.Text("dom")}}}}, nil)
	})
	refuse(t, "Path", func() { Table(TableProps{Path: "https://evil.example/apps", Columns: sortable}, nil) })
	refuse(t, "Endpoint", func() { Table(TableProps{Columns: sortable, Island: Island{Signal: "apps"}}, nil) })
	refuse(t, "Signal", func() { Table(TableProps{Columns: sortable, Island: Island{Endpoint: "/island/apps"}}, nil) })
}

func TestTableHeaderlessColumns(t *testing.T) {
	got := Table(TableProps{Path: "/apps", Columns: []Column{{Key: "actions"}, {Key: "env", Sortable: true}}}, nil)
	hasAll(t, got, `<th aria-hidden="true" role="columnheader" scope="col"></th>`, `<a aria-label="Sort by env" href="/apps?dir=asc&amp;sort=env"></a>`)
	hasAll(t, Table(TableProps{Path: "/apps", Columns: []Column{{Key: "env", Sortable: true}}, Strings: &Strings{TableSortBy: "Trier par {{column}}"}}, nil), `aria-label="Trier par env"`)
}

func TestTableCellsCarryTheHeaderTheyShowCollapsed(t *testing.T) {
	got := Table(TableProps{Columns: []Column{{Key: "name", Header: "Name"}, {Key: "actions"}},
		Rows: []Row{{Cells: map[string]render.HTML{"name": render.Text("blog"), "actions": render.Text("View")}}}}, nil)
	hasAll(t, got, `<td data-label="Name" role="cell">blog</td><td role="cell">View</td>`)
	if count(got, `data-label=`) != 1 {
		t.Errorf("data-label count != 1")
	}
}

func TestTableEmptyBodyKeepsTheHead(t *testing.T) {
	got := Table(TableProps{Columns: []Column{{Key: "name", Header: "Name", Sortable: true}, {Key: "env", Header: "Environment"}}, Empty: render.HTML(`<p>Nothing yet.</p>`)}, nil)
	hasAll(t, got, `<thead`, `<a href="?dir=asc&amp;sort=name">Name</a>`, `colspan="2"`, `<p>Nothing yet.</p>`)
	bare := Table(TableProps{Columns: []Column{{Key: "name", Header: "Name"}}}, nil)
	hasAll(t, bare, "<tbody")
	hasNone(t, bare, "<td")
}

func TestTableRootIsOneShapeWithAScrollRegion(t *testing.T) {
	cols := []Column{{Key: "app", Header: "Application"}}
	plain := Table(TableProps{Columns: cols}, nil)
	if !strings.HasPrefix(string(plain), "<div") {
		t.Errorf("root not div: %s", plain)
	}
	hasAll(t, plain, `<div data-hui-table=""><div data-cui-internal="" data-hui-table-scroll="" role="region" tabindex="0"><table role="table">`,
		`</table></div><span data-cui-internal="" data-hui-table-status="" role="status"></span></div>`)
	withFooter := Table(TableProps{Columns: cols, Footer: render.HTML(`<nav aria-label="Pages">Page 1 of 2</nav>`)}, nil)
	if closeIdx, nav := strings.Index(string(withFooter), "</table>"), strings.Index(string(withFooter), "<nav"); closeIdx < 0 || nav < closeIdx {
		t.Errorf("footer before table")
	}
	hasAll(t, withFooter, `</table></div><nav aria-label="Pages">Page 1 of 2</nav><span data-cui-internal="" data-hui-table-status="" role="status"></span></div>`)
}

func TestTableScrollRegionIsNamedByTheCaption(t *testing.T) {
	cols := []Column{{Key: "app", Header: "Application"}}
	hasAll(t, Table(TableProps{ID: "apps", Caption: "Applications", Columns: cols}, nil),
		`<div aria-labelledby="apps-caption" data-cui-internal="" data-hui-table-scroll="" role="region" tabindex="0"><table role="table"><caption id="apps-caption">Applications</caption>`)
	hasAll(t, Table(TableProps{Caption: "Recent deployments", Columns: cols}, nil),
		`<div aria-labelledby="table-recent-deployments-caption" data-cui-internal="" data-hui-table-scroll="" role="region" tabindex="0"><table role="table"><caption id="table-recent-deployments-caption">`)
	hasNone(t, Table(TableProps{Columns: cols}, nil), "aria-labelledby")
}

func TestTableRefusesAPathWithItsOwnQuery(t *testing.T) {
	sortable := []Column{{Key: "name", Header: "Name", Sortable: true}}
	refuse(t, "Query", func() { Table(TableProps{Path: "/apps?team=ops", Columns: sortable}, nil) })
	refuse(t, "Query", func() { Table(TableProps{Path: "/apps#results", Columns: sortable}, nil) })
}

func TestTableScrubsControlBytesFromTheCarriedQuery(t *testing.T) {
	q := sortHrefs(t, Table(TableProps{Path: "/apps",
		Query:   url.Values{"q": {"ev\r\nSet-Cookie: x=1"}, "\x01team": {"ops"}, "gone": {"\x00\x7f"}, "keep": {"yes"}},
		Columns: []Column{{Key: "name", Header: "Name", Sortable: true}}}, nil))[0].Query()
	if q.Get("q") != "evSet-Cookie: x=1" || q.Get("team") != "ops" || q.Has("gone") || q.Get("keep") != "yes" || q.Get("sort") != "name" {
		t.Errorf("scrubbed query = %v", q)
	}
}

func TestTableColumnVariantLandsOnHeaderAndCells(t *testing.T) {
	cls := Classes{PartRoot: "tbl", PartHeader: "tbl__h", PartCell: "tbl__c", "cell--end": "tbl__c--end", "header--end": "tbl__h--end"}
	got := Table(TableProps{
		Columns: []Column{{Key: "name", Header: "Name"}, {Key: "cost", Header: "Cost", Variant: "end"}},
		Rows: []Row{
			{Cells: map[string]render.HTML{"name": render.Text("blog"), "cost": render.Text("12")}},
			{Cells: map[string]render.HTML{"name": render.Text("shop"), "cost": render.Text("34")}},
		},
	}, cls)
	if count(got, `tbl__h--end`) != 1 || count(got, `tbl__c--end`) != 2 {
		t.Errorf("variant counts wrong")
	}
	hasAll(t, got,
		`<th class="tbl__h" role="columnheader" scope="col">Name</th><th class="tbl__h tbl__h--end" role="columnheader" scope="col">Cost</th>`,
		`<td class="tbl__c" data-label="Name" role="cell">blog</td><td class="tbl__c tbl__c--end" data-label="Cost" role="cell">12</td>`)
	hasNone(t, Table(TableProps{Columns: []Column{{Key: "cost", Header: "Cost", Variant: "end"}}, Rows: []Row{{Cells: map[string]render.HTML{"cost": render.Text("12")}}}}, nil), "class=")
}

// --- SortableList ---

func TestSortableListRendersTheRowsAndContract(t *testing.T) {
	h := renderSortable(SortableListProps{Label: "Priorities", RPCPath: "/api/reorder", Group: "board", Container: "todo", Version: "v3",
		ConflictRPC: "/api/conflict?col=todo", Items: []SortableItem{{Key: "a", Label: "First"}, {Key: "b", Label: "Second"}}})
	hasAll(t, h,
		`data-hui-sortable=""`, `role="listbox"`, `aria-label="Priorities"`, `data-hui-sortable-rpc="/api/reorder"`,
		`data-hui-sortable-group="board"`, `data-hui-sortable-container="todo"`, `data-hui-sortable-version="v3"`,
		`data-hui-sortable-conflict="/api/conflict?col=todo"`, `data-hui-sortable-item=""`, `data-hui-sort-key="a"`,
		`data-hui-sortable-grip=""`, `tabindex="0"`, `aria-roledescription="sortable item"`, `aria-label="Drag First"`, `>Second<`,
		`data-hui-sortable-s-grabbed="Grabbed {{label}}. Arrow keys to move, Space to drop."`,
		`data-hui-sortable-s-position="Position {{position}} in {{list}}."`,
		`data-hui-sortable-s-saved="Order saved."`, `data-hui-sortable-s-cancelled="Cancelled."`,
	)
	if strings.Count(h, `role="option"`) != 2 {
		t.Errorf("option count != 2")
	}
}

func TestSortableListAnnouncementsComeFromStrings(t *testing.T) {
	h := renderSortable(SortableListProps{Label: "Priorités", Items: []SortableItem{{Key: "a", Label: "Premier"}},
		Strings: &Strings{SortableGrabbed: "{label} saisi.", SortablePosition: "Position {position} dans {list}."}})
	hasAll(t, h, `data-hui-sortable-s-grabbed="{label} saisi."`, `aria-label="Drag Premier"`)
}

func TestSortableListEmptyColumnStaysADropTarget(t *testing.T) {
	h := renderSortable(SortableListProps{Label: "Done", Group: "b", Container: "done", RPCPath: "/m"})
	hasAll(t, h, `data-hui-sortable=""`, `data-hui-sortable-group="b"`, `data-hui-sortable-container="done"`, `data-hui-sortable-rpc="/m"`)
	hasNone(t, h, "<li")
}

func TestSortableListOmitsTheWiringItWasNotGiven(t *testing.T) {
	hasNone(t, renderSortable(SortableListProps{Label: "L", RPCPath: "/m", Items: []SortableItem{{Key: "a", Label: "A"}}}),
		`data-hui-sortable-group`, `data-hui-sortable-container`, `data-hui-sortable-version`, `data-hui-sortable-conflict`)
}

func TestSortableListContentReplacesTheLabelBody(t *testing.T) {
	h := renderSortable(SortableListProps{Label: "L", Items: []SortableItem{{Key: "a", Label: "Hidden", Content: render.Raw("<b>Rich</b>")}}})
	hasAll(t, h, "<b>Rich</b>")
	hasNone(t, h, ">Hidden<")
}

func TestSortableItemsRendersTheRowsWithoutTheWrapper(t *testing.T) {
	h := SortableItems(SortableListProps{Label: "To do", Items: []SortableItem{{Key: "k1", Label: "Design API"}}}, nil)
	hasNone(t, h, "<ol")
	hasAll(t, h, `data-hui-sortable-item=""`)
	hasNone(t, SortableItems(SortableListProps{Label: "Empty"}, nil), "<li")
}

func TestSortableListScrubsCarriedLabels(t *testing.T) {
	h := renderSortable(SortableListProps{Label: "L", Items: []SortableItem{{Key: "a", Label: "Ev\r\nil<script>"}}})
	if strings.ContainsAny(h, "\r\n") {
		t.Errorf("control bytes in %q", h)
	}
	hasNone(t, h, "<script>")
}

func TestSortableListKeysAreData(t *testing.T) {
	h := renderSortable(SortableListProps{Label: "L", Items: []SortableItem{
		{Key: "a b", Label: "A"}, {Key: `x"y`, Label: "B"}, {Key: "a#b", Label: "C"},
		{Key: "a<b>", Label: "D"}, {Key: "it's", Label: "E"}, {Key: "k\x00\r\n", Label: "F"},
	}})
	if strings.ContainsAny(h, "\r\n\x00") {
		t.Errorf("control bytes in %q", h)
	}
	hasAll(t, h, `data-hui-sort-key="a b"`, `data-hui-sort-key="x&quot;y"`, `data-hui-sort-key="a#b"`,
		`data-hui-sort-key="a&lt;b&gt;"`, `data-hui-sort-key="it&#39;s"`, `data-hui-sort-key="k"`)
}

func TestSortableListRefusesBrokenConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    SortableListProps
	}{
		{"blank label", SortableListProps{Items: []SortableItem{{Key: "a", Label: "A"}}}},
		{"form and autosave", SortableListProps{Label: "L", Name: "rank", RPCPath: "/save"}},
		{"empty key", SortableListProps{Label: "L", Items: []SortableItem{{Key: "", Label: "A"}}}},
		{"blank item label", SortableListProps{Label: "L", Items: []SortableItem{{Key: "a", Label: " "}}}},
	} {
		mustRefuse(t, tc.name, func() { SortableList(tc.p, nil) })
	}
}

func TestSortableListInteractiveItemsRenderAPlainList(t *testing.T) {
	p := SortableListProps{Label: "Backlog", RPCPath: "/api/reorder", InteractiveItems: true, Version: "v1", ConflictRPC: "/api/conflict",
		Items: []SortableItem{{Key: "a", Label: "First", Content: render.HTML(`<a href="/a">First</a><button type="button">Assign</button>`)}, {Key: "b", Label: "Second"}}}
	for _, h := range []string{renderSortable(p), string(SortableItems(p, nil))} {
		hasNone(t, h, `role=`, `tabindex=`, `aria-roledescription=`, `aria-hidden="true" data-hui-sortable-grip`)
		if strings.Count(h, `<button aria-label="Drag `) != 2 || strings.Count(h, `data-hui-sortable-grip="" type="button"`) != 2 {
			t.Errorf("grip buttons wrong:\n%s", h)
		}
		hasAll(t, h, `<a href="/a">First</a><button type="button">Assign</button>`)
	}
	hasAll(t, renderSortable(p), `<ol aria-label="Backlog"`, `data-hui-sortable-version="v1"`, `data-hui-sortable-conflict="/api/conflict"`)
}

func TestSortableListDefaultStaysAListbox(t *testing.T) {
	h := renderSortable(SortableListProps{Label: "P", Items: []SortableItem{{Key: "a", Label: "A"}}})
	hasAll(t, h, `role="listbox"`, `role="option"`, `tabindex="0"`, `<span aria-hidden="true" data-hui-sortable-grip=""`)
	hasNone(t, h, "<button")
}

func TestSortableListExtraAttrsCannotSetTheRole(t *testing.T) {
	for _, interactive := range []bool{false, true} {
		hasNone(t, renderSortable(SortableListProps{Label: "P", InteractiveItems: interactive, ExtraAttrs: html.Attrs{"ROLE": "grid"},
			Items: []SortableItem{{Key: "a", Label: "A"}}}), `"grid"`)
	}
}

func TestSortableListInteractiveItemsKeepFieldAndPreview(t *testing.T) {
	h := renderSortable(SortableListProps{Label: "Backlog", Name: "rank", InteractiveItems: true, Items: []SortableItem{
		{Key: "a,b", Label: "First", Preview: render.HTML(`<strong>One</strong>`)},
		{Key: "c", Label: "Second", Content: render.HTML(`<a href="/c">Second</a>`)},
	}})
	hasNone(t, h, `role=`)
	if strings.Count(h, `type="hidden"`) != 2 {
		t.Errorf("hidden field count != 2")
	}
	for _, row := range strings.Split(h, "</li>")[:2] {
		if last := row[strings.LastIndex(row, "<"):]; !strings.HasPrefix(last, "<input") || !strings.Contains(last, `name="rank"`) {
			t.Errorf("hidden field not last child: %s", row)
		}
	}
	hasAll(t, h, `name="rank"`, `value="a,b"`, `<template data-hui-sortable-preview`, `<strong>One</strong>`, `data-hui-sortable-preview="Second"`, `data-hui-sortable-name="rank"`)
}

// --- StepWizard & BackToTop ---

func TestStepWizardPostsItsActions(t *testing.T) {
	steps := []WizardStep{{Heading: "Source"}, {Heading: "Build"}, {Heading: "Deploy"}}
	first := StepWizard(StepWizardProps{Action: "/setup", Steps: steps, Current: 0}, nil)
	hasAll(t, first, `action="/setup"`, `method="POST"`, `name="wizard_action" type="submit" value="next"`)
	hasNone(t, first, `value="back"`)
	hasAll(t, StepWizard(StepWizardProps{Action: "/setup", Steps: steps, Current: 1}, nil), `name="wizard_action" type="submit" value="back"`)
	hasAll(t, StepWizard(StepWizardProps{Action: "/setup", Steps: steps, Current: 2}, nil), ">Submit</button>")
}

func TestStepWizardRailNamesItsSteps(t *testing.T) {
	got := StepWizard(StepWizardProps{Action: "/setup", Steps: []WizardStep{{Heading: "Source"}, {Heading: "Build"}}, Current: 1}, nil)
	hasAll(t, got, `aria-label="Step 2 of 2"`, `aria-label="Step 1: Source"`, `aria-current="step"`,
		`data-hui-step-wizard-current="1"`, `data-hui-step-wizard-status=""`, `>Step 2 of 2</span>`)
}

func TestStepWizardErrorsRideTheExistingFocusHook(t *testing.T) {
	summary := ValidationSummary(ValidationSummaryProps{ID: "w-errors", Errors: []FieldError{{Message: "Pick a region"}}}, nil)
	hasAll(t, StepWizard(StepWizardProps{Action: "/setup", ID: "w", Steps: []WizardStep{{Heading: "Source"}}, Errors: summary}, nil), `data-hui-form-errors=""`)
}

func TestStepWizardIslandCarriesTheRPCContract(t *testing.T) {
	hasAll(t, StepWizard(StepWizardProps{Action: "/setup", ID: "w", Steps: []WizardStep{{Heading: "Source"}}, Island: Island{Endpoint: "/island/setup", Signal: "setup"}}, nil),
		`data-cui-rpc="/island/setup"`, `data-cui-rpc-signal="setup"`)
}

func TestStepWizardRefusesBrokenFlows(t *testing.T) {
	steps := []WizardStep{{Heading: "Source"}}
	for _, tc := range []struct {
		prop string
		p    StepWizardProps
	}{
		{"Steps", StepWizardProps{Action: "/setup"}},
		{"Heading", StepWizardProps{Action: "/setup", Steps: []WizardStep{{}}}},
		{"Heading", StepWizardProps{Action: "/setup", Steps: []WizardStep{{Heading: "  "}}}},
		{"outside", StepWizardProps{Action: "/setup", Steps: steps, Current: 1}},
		{"Action", StepWizardProps{Steps: steps}},
		{"GET or POST", StepWizardProps{Action: "/setup", Steps: steps, Method: "PUT"}},
		{"requires ID", StepWizardProps{Action: "/setup", Steps: steps, Errors: render.Text("x")}},
		{"needs a Signal", StepWizardProps{Action: "/setup", Steps: steps, Island: Island{Endpoint: "/island/setup"}}},
	} {
		refuse(t, tc.prop, func() { StepWizard(tc.p, nil) })
	}
}

func TestStepWizardDefaultButtonIsNext(t *testing.T) {
	h := string(enterWizard(1))
	first := regexp.MustCompile(`<button[^>]*type="submit"[^>]*>`).FindString(h)
	hasAll(t, first, `value="next"`, ` hidden=""`, `tabindex="-1"`)
	if back, next := strings.Index(h, `value="back"`), strings.LastIndex(h, `value="next"`); back < 0 || next < back {
		t.Fatalf("visible order changed: back=%d next=%d", back, next)
	}
}

func TestBackToTopAnchorContract(t *testing.T) {
	hasAll(t, BackToTop(BackToTopProps{Href: "#main-content", Label: "Back to top"}, nil), `href="#main-content"`, `data-hui-back-to-top=""`)
	hasAll(t, BackToTop(BackToTopProps{Href: "#toc", Target: "toc", Label: "Up", Threshold: 480, Smooth: true}, nil),
		`data-hui-back-to-top-target="toc"`, `data-hui-back-to-top-threshold="480"`, `data-hui-back-to-top-smooth=""`)
}

func TestBackToTopRefusesBrokenLinks(t *testing.T) {
	refuse(t, "Href", func() { BackToTop(BackToTopProps{Label: "Up"}, nil) })
	refuse(t, "the anchor policy allows", func() { BackToTop(BackToTopProps{Href: "javascript:alert(1)", Label: "Up"}, nil) })
	refuse(t, "an element id", func() { BackToTop(BackToTopProps{Href: "#t", Target: "#main", Label: "Up"}, nil) })
	refuse(t, "negative", func() { BackToTop(BackToTopProps{Href: "#t", Label: "Up", Threshold: -1}, nil) })
}

// --- Carousel ---

func TestCarouselSharedSlidesKeepOwnIDs(t *testing.T) {
	slides := []CarouselSlide{{Content: render.Text("One")}}
	hasAll(t, renderCarousel(CarouselProps{Label: "A", ID: "a", Slides: slides}), `id="a-track-slide-0"`)
	hasAll(t, renderCarousel(CarouselProps{Label: "B", ID: "b", Slides: slides}), `id="b-track-slide-0"`)
	if slides[0].ID != "" {
		t.Errorf("render mutated caller slice ID = %q", slides[0].ID)
	}
}

func TestCarouselRendersTrackControlsAndDots(t *testing.T) {
	h := renderCarousel(CarouselProps{Label: "Featured work", ID: "feat", Slides: []CarouselSlide{{Content: render.Text("One")}, {Content: render.Text("Two")}}})
	hasAll(t, h,
		`aria-label="Featured work" aria-roledescription="carousel"`,
		`<div data-hui-carousel-status="Slide 1 of 2" data-hui-carousel-status-fmt="Slide {{n}} of {{total}}|2" data-hui-carousel-track="" id="feat-track" tabindex="0">`,
		`<div aria-current="true" aria-label="Slide 1 of 2" aria-roledescription="slide" id="feat-track-slide-0" role="group">`,
		`<div aria-label="Slide 2 of 2" aria-roledescription="slide" id="feat-track-slide-1" role="group">`,
		`<button aria-current="true" aria-label="Go to slide 1" data-hui-carousel-goto="0" type="button">1</button>`,
		`<button aria-label="Go to slide 2" data-hui-carousel-goto="1" type="button">2</button>`,
		`<button aria-disabled="true" data-cui-internal="" data-hui-carousel-prev="" type="button">Previous</button>`,
		`<button data-cui-internal="" data-hui-carousel-next="" type="button">Next</button>`,
	)
	hasNone(t, h, "href=", "data-hui-carousel-pause")
}

func TestCarouselControlsBeforeTheTrack(t *testing.T) {
	h := renderCarousel(CarouselProps{Label: "Order", ID: "ord", AutoRotateMS: 5000, Slides: []CarouselSlide{{Content: render.Text("One")}, {Content: render.Text("Two")}}})
	prev, next, track, dots, pause := strings.Index(h, "data-hui-carousel-prev"), strings.Index(h, "data-hui-carousel-next"),
		strings.Index(h, "data-hui-carousel-track"), strings.Index(h, "data-hui-carousel-goto"), strings.Index(h, "data-hui-carousel-pause")
	if prev < 0 || !(prev < next && next < track && track < dots && dots < pause) {
		t.Errorf("order prev=%d next=%d track=%d dots=%d pause=%d", prev, next, track, dots, pause)
	}
}

func TestCarouselArrowsStartDisabledAtTheEnds(t *testing.T) {
	hasNone(t, renderCarousel(CarouselProps{Label: "L", Loop: true, Slides: []CarouselSlide{{Content: render.Text("a")}, {Content: render.Text("b")}}}), "aria-disabled")
	if strings.Count(renderCarousel(CarouselProps{Label: "L", Slides: []CarouselSlide{{Content: render.Text("a")}}}), `aria-disabled="true"`) != 2 {
		t.Error("lone slide should disable both arrows")
	}
}

func TestCarouselRotatingDrawsAPauseButton(t *testing.T) {
	h := Carousel(CarouselProps{Label: "Hero", ID: "hero", NoDots: true, NoArrows: true, AutoRotateMS: 5000,
		Slides: []CarouselSlide{{Content: render.Text("a")}, {Content: render.Text("b")}}, Strings: &Strings{CarouselPause: "Pausar diapositivas"}}, nil)
	hasAll(t, h, `<button aria-pressed="false" data-cui-internal="" data-hui-carousel-pause="" type="button">Pausar diapositivas</button>`)
}

func TestCarouselBareRotating(t *testing.T) {
	h := renderCarousel(CarouselProps{Label: "Hero", ID: "hero", NoDots: true, NoArrows: true, Loop: true, AutoRotateMS: 6000,
		Slides: []CarouselSlide{{Content: render.Text("Only")}}})
	hasAll(t, h, `data-hui-carousel-loop=""`, `data-hui-carousel-rotate-ms="6000"`)
	hasNone(t, h, "data-hui-carousel-goto", "data-hui-carousel-prev")
}

func TestCarouselRefusesBrokenConfiguration(t *testing.T) {
	one := []CarouselSlide{{Content: render.Text("s")}}
	for _, tc := range []struct {
		name string
		p    CarouselProps
	}{
		{"whitespace label", CarouselProps{Label: "  \t", Slides: one}},
		{"no slides", CarouselProps{Label: "L"}},
		{"negative rotate", CarouselProps{Label: "L", AutoRotateMS: -1, Slides: one}},
		{"negative visible", CarouselProps{Label: "L", VisiblePerView: -1, Slides: one}},
		{"duplicate slide ids", CarouselProps{Label: "L", Slides: []CarouselSlide{{ID: "dup", Content: render.Text("a")}, {ID: "dup", Content: render.Text("b")}}}},
	} {
		mustRefuse(t, tc.name, func() { Carousel(tc.p, nil) })
	}
}

func TestCarouselVisiblePerViewClampsAtEight(t *testing.T) {
	hasAll(t, renderCarousel(CarouselProps{Label: "L", VisiblePerView: 99, Slides: []CarouselSlide{{Content: render.Text("s")}}}), `data-hui-carousel`)
}

func TestCarouselSlideStatusThroughStrings(t *testing.T) {
	h := Carousel(CarouselProps{Label: "Galerie", ID: "fr", Slides: []CarouselSlide{{Content: render.Text("Un")}, {Content: render.Text("Deux")}},
		Strings: &Strings{CarouselSlide: "Diapositive {{n}} sur {{total}}", CarouselGoTo: "Aller à la diapositive {{n}}"}}, nil)
	hasAll(t, h, `data-hui-carousel-status="Diapositive 1 sur 2"`, `aria-label="Aller à la diapositive 2"`, `aria-label="Diapositive 1 sur 2"`)
}

func TestCarouselReservesSlideIDs(t *testing.T) {
	ids := render.NewRegionBatch(render.WithIDScope(context.Background()), 1)
	ctx := ids.Context(0)
	out := string(ids.Settle(0)(Section(SectionProps{Title: "Features", Ctx: ctx}, nil) +
		Carousel(CarouselProps{Label: "Tour", Ctx: ctx, Slides: []CarouselSlide{{Content: render.Text("One"), ID: "section-features-title"}}}, nil)))
	if strings.Count(out, `id="section-features-title"`) != 1 {
		t.Errorf("duplicate section-features-title:\n%s", out)
	}
}

func TestCarouselHasALiveStatus(t *testing.T) {
	slides := []CarouselSlide{{Content: render.Text("One")}, {Content: render.Text("Two")}}
	live := regexp.MustCompile(`<span[^>]*data-hui-carousel-live=""[^>]*>([^<]*)</span>`)
	m := live.FindStringSubmatch(renderCarousel(CarouselProps{Label: "Featured", Slides: slides}))
	if m == nil || m[1] != "Slide 1 of 2" {
		t.Fatalf("live region = %v", m)
	}
	hasAll(t, m[0], `aria-live="polite"`, `aria-atomic="true"`)
	hasAll(t, live.FindString(renderCarousel(CarouselProps{Label: "Featured", Slides: slides, AutoRotateMS: 5000})), `aria-live="off"`)
}

func TestCarouselAndPaneHostWordsGoThroughStrings(t *testing.T) {
	prev := stringsProbe
	stringsProbe = ProbeStrings()
	t.Cleanup(func() { stringsProbe = prev })
	hasNone(t, renderCarousel(CarouselProps{Label: "Featured", Slides: []CarouselSlide{{Content: render.Text("One")}}}),
		`aria-roledescription="carousel"`, `aria-roledescription="slide"`)
	hasNone(t, PaneHost(PaneHostProps{Primary: render.Text("P"), Secondary: render.Text("S"), Tertiary: render.Text("T")}, nil),
		`aria-label="Secondary"`, `aria-label="Tertiary"`)
}

func TestPaneHostDefaultNamesFollowStrings(t *testing.T) {
	w := &Strings{PaneSecondary: "Secundario", PaneTertiary: "Terciario"}
	hasAll(t, PaneHost(PaneHostProps{Primary: render.Text("P"), Secondary: render.Text("S"), Tertiary: render.Text("T"), TertiaryLabel: "Cliente", Strings: w}, nil),
		`aria-label="Secundario"`, `aria-label="Cliente"`)
}

// --- Gallery, Lightbox, JSONTree ---

func TestGalleryRendersNamedListWithSafeLinks(t *testing.T) {
	h := renderGallery(GalleryProps{Label: "Screenshots", Items: []GalleryItem{
		{Src: "/one.png", Alt: "The dashboard", Caption: "Overview"},
		{Src: "/two.png", Alt: "The settings", Thumb: "/two-thumb.png", Width: 100, Height: 50},
	}})
	hasAll(t, h, `<ul aria-label="Screenshots">`, `href="/one.png"`, `alt="The dashboard" height="150" src="/one.png" width="200"`,
		`src="/two-thumb.png"`, `height="50" src="/two-thumb.png" width="100"`, `<figcaption><span>Overview</span></figcaption>`)
}

func TestGalleryHrefFnAndPerItemAttrs(t *testing.T) {
	h := renderGallery(GalleryProps{Label: "Photos", Items: []GalleryItem{{Src: "/one.png", Alt: "One"}, {Src: "/two.png", Alt: "Two"}},
		HrefFn: func(i int, _ GalleryItem) string {
			if i == 0 {
				return "/detail/one"
			}
			return ""
		}})
	hasAll(t, h, `href="/detail/one"`, `href="/two.png"`)
}

func TestGalleryUnsafeHrefDegrades(t *testing.T) {
	h := renderGallery(GalleryProps{Label: "P", Items: []GalleryItem{{Src: "/ok.png", Alt: "ok"}}, HrefFn: func(int, GalleryItem) string { return "javascript:alert(1)" }})
	hasNone(t, h, `href="javascript:`)
	hasAll(t, h, `href="#"`)
}

func TestGalleryHostileThumbAndAttrsDegrade(t *testing.T) {
	h := renderGallery(GalleryProps{Label: "P", Items: []GalleryItem{{Src: "/ok.png", Thumb: "javascript:alert(1)", Alt: "a"}},
		ExtraAttrsPerItem: map[int]html.Attrs{0: {"onclick": "alert(1)", "style": "display:none", "data-hui-lightbox": "forged", "data-gallery-tag": "kept"}}})
	hasNone(t, h, `src="javascript:`, "onclick", "style=", "data-hui-lightbox")
	hasAll(t, h, `src="/__gofastr/blank.png"`, `data-gallery-tag="kept"`)
}

func TestGalleryRefusesBrokenConfiguration(t *testing.T) {
	one := []GalleryItem{{Src: "/a.png", Alt: "a"}}
	for _, tc := range []struct {
		name string
		p    GalleryProps
	}{
		{"no items", GalleryProps{Label: "L"}},
		{"control bytes in lightbox name", GalleryProps{Label: "L", Lightbox: GalleryLightbox{Name: "a\rb"}, Items: one}},
		{"control bytes in lightbox group", GalleryProps{Label: "L", Lightbox: GalleryLightbox{Name: "lb", Group: "g\x7f"}, Items: one}},
		{"no src", GalleryProps{Label: "L", Items: []GalleryItem{{Alt: "a"}}}},
		{"no alt", GalleryProps{Label: "L", Items: []GalleryItem{{Src: "/a.png"}}}},
	} {
		mustRefuse(t, tc.name, func() { Gallery(tc.p, nil) })
	}
}

func TestGalleryLightboxWiring(t *testing.T) {
	h := renderGallery(GalleryProps{Label: "Shots", Lightbox: GalleryLightbox{Name: "docs"}, Items: []GalleryItem{{Src: "/one.png", Alt: "The dashboard", Caption: "Overview"}}})
	hasAll(t, h, `data-cui-open="docs"`, `data-fui-lightbox-group="docs-gallery"`,
		`data-cui-deeplink="src=%2Fone.png&amp;alt=The%20dashboard&amp;group=docs-gallery&amp;caption=Overview"`, `href="/one.png"`)
	h2 := renderGallery(GalleryProps{Label: "Shots", Lightbox: GalleryLightbox{Name: "docs", Group: "shots"}, Items: []GalleryItem{{Src: "/a.png", Alt: "A"}}})
	hasAll(t, h2, `data-fui-lightbox-group="shots"`)
	hasNone(t, h2, "caption=")
	hasNone(t, renderGallery(GalleryProps{Label: "Shots", Lightbox: GalleryLightbox{Name: "docs"}, Items: []GalleryItem{{Src: "/a.png", Alt: "A", Caption: "x\x00y"}}}), "x%00y")
}

func TestGalleryDeeplinkSurvivesAmpersands(t *testing.T) {
	const src, alt, caption = "/img/p.jpg?w=1200&fmt=webp", "Tom & Jerry = friends + foes", "50% off, a=b"
	got := runtimeDeeplinkParse(galleryDeeplink(t, GalleryItem{Src: src, Alt: alt, Caption: caption}))
	if got["src"] != src || got["alt"] != alt || got["caption"] != caption || len(got) != 4 {
		t.Fatalf("deeplink = %v", got)
	}
}

func TestGalleryDeeplinkSrcIsCleaned(t *testing.T) {
	if got := runtimeDeeplinkParse(galleryDeeplink(t, GalleryItem{Src: "javascript:alert(1)", Alt: "x"}))["src"]; got != "/__gofastr/blank.png" {
		t.Fatalf("src = %q", got)
	}
}

func TestLightboxViewerTitleIsTheLabelledByTarget(t *testing.T) {
	hasAll(t, LightboxViewer(LightboxViewerProps{Name: "photos"}, nil), `id="photos-title"`, ">Image viewer</span>")
}
func TestLightboxViewerLabelOverrideWins(t *testing.T) {
	hasAll(t, LightboxViewer(LightboxViewerProps{Name: "x", Label: "Slide 3 of 12"}, nil), ">Slide 3 of 12</span>")
}
func TestLightboxViewerBindsTheWidgetContractSignals(t *testing.T) {
	got := LightboxViewer(LightboxViewerProps{Name: "x", Caption: true, Download: true}, nil)
	hasAll(t, got, `data-cui-signal="alt"`, `data-cui-signal-attr="src"`, `data-cui-signal="caption"`, `data-cui-signal-attr="href"`)
	hasNone(t, got, `data-cui-signal-mode="html"`)
}
func TestLightboxViewerNamesTheZoomTargetByAttribute(t *testing.T) {
	bare := LightboxViewer(LightboxViewerProps{Name: "x"}, nil)
	hasAll(t, bare, `data-hui-lightbox-image=""`)
	hasNone(t, bare, `data-fui-lightbox-image`)
	wired := LightboxViewer(LightboxViewerProps{Name: "x", Wiring: LightboxWiring{Viewer: "x"}}, nil)
	hasAll(t, wired, `data-fui-lightbox-image=""`)
	hasNone(t, wired, `data-hui-lightbox-image`)
}
func TestLightboxViewerWiringSuppressesTheHostHooks(t *testing.T) {
	hasNone(t, LightboxViewer(LightboxViewerProps{Name: "x", Nav: true, Wiring: LightboxWiring{Viewer: "x", Nav: true}}, nil),
		"data-hui-lightbox=", "data-hui-lightbox-nav", "data-hui-lightbox-image", "data-hui-lightbox-prev", "data-hui-lightbox-next")
	hasNone(t, LightboxViewer(LightboxViewerProps{Name: "x", Nav: true}, nil), "data-fui-lightbox")
}
func TestLightboxViewerWiringNavNeedsAViewer(t *testing.T) {
	mustRefuse(t, "Wiring.Nav without Viewer", func() { LightboxViewer(LightboxViewerProps{Name: "x", Wiring: LightboxWiring{Nav: true}}, nil) })
}
func TestLightboxViewerControlsAreNamed(t *testing.T) {
	hasAll(t, LightboxViewer(LightboxViewerProps{Name: "x", Nav: true, Download: true}, nil),
		`aria-label="Previous image"`, `aria-label="Next image"`, `aria-label="Download image"`, `type="button"`)
}
func TestLightboxViewerPartialStringsFallBack(t *testing.T) {
	hasAll(t, LightboxViewer(LightboxViewerProps{Name: "x", Nav: true, Strings: &Strings{LightboxViewerLabel: "Visionneuse"}}, nil),
		">Visionneuse</span>", `aria-label="Previous image"`)
}
func TestLightboxViewerNilClassesCarriesNoClass(t *testing.T) {
	hasNone(t, LightboxViewer(LightboxViewerProps{Name: "x", Nav: true}, nil), "class=")
}
func TestLightboxViewerHooksAreTheAdmittedSet(t *testing.T) {
	sp, ok := SpecOf("LightboxViewer")
	want := []string{"data-hui-lightbox", "data-hui-lightbox-nav", "data-hui-lightbox-image", "data-hui-lightbox-prev", "data-hui-lightbox-next"}
	if !ok || !slices.Equal(sp.Hooks, want) {
		t.Errorf("hooks = %v, want %v", sp.Hooks, want)
	}
}

func TestJSONTreeDeterministicSortedKeys(t *testing.T) {
	a := renderTree(JSONTreeProps{Value: map[string]any{"zeta": 1, "alpha": 2, "mid": map[string]any{"y": 1, "a": 2}}})
	b := renderTree(JSONTreeProps{Value: map[string]any{"mid": map[string]any{"a": 2, "y": 1}, "alpha": 2, "zeta": 1}})
	if a != b || strings.Index(a, `"alpha"`) > strings.Index(a, `"mid"`) || strings.Index(a, `"mid"`) > strings.Index(a, `"zeta"`) {
		t.Errorf("JSONTree order/determinism failed")
	}
}
func TestJSONTreeKeepsBigIntegers(t *testing.T) {
	hasAll(t, renderTree(JSONTreeProps{Value: map[string]any{"id": int64(9007199254740993), "n": 1234567, "r": 0.5}}), ">9007199254740993<", ">1234567<", ">0.5<")
}
func TestJSONTreeRendersNativeDetailsAndWords(t *testing.T) {
	hasAll(t, renderTree(JSONTreeProps{Value: map[string]any{"tags": []any{"fast"}, "none": nil, "empty": []any{}}}),
		`<details data-cui-internal="" open`, `<summary`, `Object`, `Array`, `<li>`, "null", "[]")
}
func TestJSONTreeOpenDepthAndTruncation(t *testing.T) {
	val := map[string]any{"in": map[string]any{"leaf": 1}}
	if strings.Count(renderTree(JSONTreeProps{Value: val, OpenDepth: 0}), `<details data-cui-internal="" open`) != 1 {
		t.Error("OpenDepth 0 did not open only root")
	}
	all := renderTree(JSONTreeProps{Value: val, OpenDepth: -1})
	if strings.Count(all, `<details data-cui-internal="" open`)+strings.Count(all, "<details open") != 2 {
		t.Error("OpenDepth -1 did not open all")
	}
	trunc := renderTree(JSONTreeProps{Value: map[string]any{"s": "abcdefghijk"}, MaxStringLen: 5})
	hasAll(t, trunc, `abcde…`)
	hasNone(t, trunc, `fghijk`)
}
func TestJSONTreeRefusesUnmarshalableValues(t *testing.T) {
	mustRefuse(t, "channel", func() { JSONTree(JSONTreeProps{Value: make(chan int)}, nil) })
	mustRefuse(t, "func", func() { JSONTree(JSONTreeProps{Value: func() {}}, nil) })
}
func TestJSONTreeTruncatesOnRuneBoundary(t *testing.T) {
	h := renderTree(JSONTreeProps{Value: map[string]any{"name": "ééééé"}, MaxStringLen: 3})
	if !utf8.ValidString(h) {
		t.Fatalf("invalid UTF-8: %q", h)
	}
	hasAll(t, h, `&quot;ééé…&quot;`)
	hasNone(t, renderTree(JSONTreeProps{Value: "ééé", MaxStringLen: 3}), "…")
}

// --- Card, Page, Layout & Content Sweep ---

func TestCardArticleWithTitleLink(t *testing.T) {
	h := string(Card(CardProps{Title: "Release", TitleHref: "/blog/r", Article: true, Action: render.HTML(`<button type="button">Share</button>`)},
		Classes{PartCardTitleLink: "tl"}, render.Text("body")))
	if !strings.HasPrefix(h, "<article") || !strings.HasSuffix(h, "</article>") || strings.Count(h, "<a ") != 1 || strings.Index(h, "<button") < strings.Index(h, "</a>") {
		t.Errorf("article card wrong:\n%s", h)
	}
	hasAll(t, h, `><a class="tl" href="/blog/r">Release</a></h3>`, "</h3>")
	if !strings.HasPrefix(string(Card(CardProps{Title: "Plain"}, nil)), "<div") {
		t.Error("default card root changed")
	}
}
func TestCardTitleLinkRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    CardProps
	}{
		{"with Href", CardProps{Title: "x", Href: "/a", TitleHref: "/b"}},
		{"without title", CardProps{Desc: "d", TitleHref: "/b"}},
		{"refused URL", CardProps{Title: "x", TitleHref: "javascript:alert(1)"}},
		{"linked TitleContent", CardProps{TitleContent: render.HTML(`<A href="/x">x</A>`), TitleHref: "/b"}},
		{"article with Href", CardProps{Title: "x", Href: "/a", Article: true}},
	} {
		t.Run(tc.name, func(t *testing.T) { mustRefuse(t, tc.name, func() { Card(tc.p, nil) }) })
	}
}
func TestCardTitleLinkAllowsTagsThatStartWithA(t *testing.T) {
	for _, text := range []string{`Set <code>tabindex</code> on it`, `The contenteditable attribute`,
		`<span title="names tabindex here">x</span>`, `<abbr title="a > button">x</abbr>`, `<img src="/i.png" alt="">`} {
		hasAll(t, Card(CardProps{TitleContent: render.HTML(text), TitleHref: "/b"}, nil), `href="/b"`)
	}
	for _, tag := range []string{"abbr", "aside", "article", "area", "b", "em", "span"} {
		hasAll(t, Card(CardProps{TitleContent: render.HTML(`<` + tag + `>x</` + tag + `>`), TitleHref: "/b"}, nil), `href="/b"`)
	}
	for _, bad := range []string{`<a href="/x">x</a>`, `<A>x</A>`, "<a\thref=\"/x\">x</a>", `<a/>`,
		`<button type="button">Details</button>`, `<input type="checkbox">`, `<span tabindex="0">x</span>`,
		`<span contenteditable="true">x</span>`, `<audio controls src="/a.mp3"></audio>`, `<span tabindex>x</span>`,
		`<span contenteditable>x</span>`, `<span tabindex/>`, "<span class=\"k\" tabindex\n>x</span>",
		`<span title="1 > 0" tabindex="0">x</span>`, `<SPAN TabIndex="0">x</SPAN>`, `<img src="/m.png" alt="map" usemap="#m">`} {
		mustRefuse(t, bad, func() { Card(CardProps{TitleContent: render.HTML(bad), TitleHref: "/b"}, nil) })
	}
}
func TestCardTitleLinkAllowsPassiveMedia(t *testing.T) {
	for _, content := range []string{`<audio src="/sample.mp3" title="no controls"></audio>`, `<video src="/preview.mp4" muted></video>`} {
		if holdsInteractiveContent(content) {
			t.Errorf("treated passive media as interactive: %s", content)
		}
		hasAll(t, Card(CardProps{TitleHref: "/item", TitleContent: render.HTML(content)}, nil), `href="/item">`+content+`</a>`)
	}
	for _, content := range []render.HTML{`<audio controls src="/sample.mp3"></audio>`, `<video src="/preview.mp4" CONTROLS="false"></video>`} {
		refuse(t, "TitleHref", func() { Card(CardProps{TitleHref: "/item", TitleContent: content}, nil) })
	}
}

func TestPageHeaderRefusesATitlelessHeader(t *testing.T) {
	refuse(t, "Title", func() { PageHeader(PageHeaderProps{}, nil) })
}
func TestEmptyStateRefusesATitlelessRegion(t *testing.T) {
	refuse(t, "Title", func() { EmptyState(EmptyStateProps{}, nil) })
}
func TestStatCardRefusesAnUnlabelledValue(t *testing.T) {
	refuse(t, "Label", func() { StatCard(StatCardProps{Value: "12"}, nil) })
	refuse(t, "Value", func() { StatCard(StatCardProps{Label: "Builds"}, nil) })
}
func TestDetailListRefusesAnEmptyRecord(t *testing.T) {
	refuse(t, "Row", func() { DetailList(DetailListProps{}, nil) })
	refuse(t, "Label", func() { DetailList(DetailListProps{Rows: []DetailRow{{Value: render.Text("x")}}}, nil) })
	refuse(t, "Value", func() { DetailList(DetailListProps{Rows: []DetailRow{{Label: "Name"}}}, nil) })
}
func TestFieldsetRefusesAnUnnameableGroupError(t *testing.T) {
	refuse(t, "Error", func() { Fieldset(FieldsetProps{Error: "Pick a role."}, nil) })
}
func TestEmptyStateIsARegionNamedByItsHeading(t *testing.T) {
	got := EmptyState(EmptyStateProps{Title: "No apps yet", Description: "Deploy one."}, nil)
	hasAll(t, got, `role="region"`, `aria-label="No apps yet"`)
	hasNone(t, got, "aria-labelledby", "id=")
	hasAll(t, EmptyState(EmptyStateProps{Title: "No apps yet", ID: "apps-empty"}, nil), `aria-labelledby="apps-empty-title"`, `<h3 data-cui-internal="" id="apps-empty-title">`)
	twice := group(EmptyState(EmptyStateProps{Title: "No results"}, nil), EmptyState(EmptyStateProps{Title: "No results"}, nil))
	if count(twice, "id=") != 0 || count(twice, `aria-label="No results"`) != 2 {
		t.Errorf("twice empty state wrong:\n%s", twice)
	}
}
func TestPageHeaderClaimsNoBannerRole(t *testing.T) {
	got := PageHeader(PageHeaderProps{Title: "Apps"}, nil)
	hasAll(t, got, "<header>", "<h1>Apps</h1>")
	hasNone(t, got, "role=", "<h2")
}
func TestStatCardReadsLabelFirst(t *testing.T) {
	got := string(StatCard(StatCardProps{Label: "Active users", Value: "12,483"}, nil))
	if l, v := strings.Index(got, "Active users"), strings.Index(got, "12,483"); l < 0 || v < 0 || l > v {
		t.Errorf("label/value order wrong:\n%s", got)
	}
}
func TestStatCardDirectionLandsOnTheTrend(t *testing.T) {
	got := StatCard(StatCardProps{Label: "Active users", Value: "12,483", Trend: "+12% vs. last week", Direction: "up"},
		Classes{PartStatTrend: "trend", Part("stat-trend--up"): "trend--up"})
	hasAll(t, got, `class="trend trend--up"`, `data-direction="up"`)
	refuse(t, "Direction", func() { StatCard(StatCardProps{Label: "MRR", Value: "1", Trend: "+1", Direction: "sideways"}, nil) })
}
func TestDetailListRendersADescriptionList(t *testing.T) {
	got := DetailList(DetailListProps{Rows: []DetailRow{{Label: "Name", Value: render.Text("blog")}, {Label: "Status", Value: render.Text("running")}}}, nil)
	hasAll(t, got, "<dl>", `<dd>blog</dd>`)
	if count(got, `<dt data-cui-internal="">`) != 2 || count(got, "<dd>") != 2 {
		t.Errorf("dt/dd counts wrong")
	}
}
func TestFieldsetRendersTheNativeGroupSemantic(t *testing.T) {
	hasAll(t, Fieldset(FieldsetProps{Legend: "Notifications"}, nil, render.HTML("<input name=a>")), "<fieldset>", `<legend data-cui-internal="">Notifications</legend>`)
	bare := Fieldset(FieldsetProps{}, nil, render.HTML("<input name=a>"))
	hasNone(t, bare, "fieldset")
	hasAll(t, bare, "<div")
	hasAll(t, Fieldset(FieldsetProps{Legend: "Access", Error: "Pick at least one role."}, nil),
		`aria-describedby="fieldset-access-error"`, `<p data-cui-internal="" id="fieldset-access-error">`)
}
func TestFieldsetDescribesItsGroupWithDescriptionAndError(t *testing.T) {
	hasAll(t, Fieldset(FieldsetProps{Legend: "Access", Description: "Pick the roles blog may act with.", Error: "Pick at least one role."}, nil),
		`<p data-cui-internal="" id="fieldset-access-desc">`, `aria-describedby="fieldset-access-desc fieldset-access-error"`)
	refuse(t, "Description", func() { Fieldset(FieldsetProps{Description: "Pick one."}, nil) })
}

func TestStackJustifiesOnItsOwnAxis(t *testing.T) {
	hasAll(t, Stack(StackProps{Justify: "between"}, Classes{PartRoot: "s", "root--justify-between": "s--between"}), `class="s s--between"`)
}
func TestAlertBodyRendersMarkupAfterTheProse(t *testing.T) {
	got := string(Alert(AlertProps{Title: "Attention", Text: "Two apps.", Body: render.HTML("<ul><li>blog</li></ul>")}, nil))
	hasAll(t, got, "<ul><li>blog</li></ul>")
	if strings.Index(got, "<ul>") < strings.Index(got, "Two apps.") {
		t.Errorf("body before prose:\n%s", got)
	}
}
func TestCardHrefMakesTheSurfaceTheLink(t *testing.T) {
	hasAll(t, Card(CardProps{Title: "blog", Href: "/apps/blog"}, nil, render.HTML("<p>Up.</p>")), `<a href="/apps/blog">`, "<h3>blog</h3>")
	refuse(t, "Href", func() { Card(CardProps{Title: "blog", Href: "javascript:alert(1)"}, nil) })
}
func TestStepsHrefStateAndMarker(t *testing.T) {
	hasAll(t, Steps(StepsProps{Steps: []Step{{Label: "Source", Href: "/setup/source", Marker: "01"}, {Label: "Build"}}, Current: 2}, nil),
		`<a href="/setup/source">`, `<span aria-hidden="true">01</span>`)
	refuse(t, "Href", func() { Steps(StepsProps{Steps: []Step{{Label: "Source", Href: "javascript:x"}}}, nil) })
	refuse(t, "State", func() { Steps(StepsProps{Steps: []Step{{Label: "Source", State: "finished"}}}, nil) })
	hasAll(t, Steps(StepsProps{Steps: []Step{{Label: "Source"}, {Label: "Build", State: "done"}, {Label: "Deploy"}}, Current: 1}, nil),
		`<li aria-current="step" data-cui-internal="" data-state="current">`,
		`<li data-cui-internal="" data-state="done"><span><span aria-hidden="true">✓</span>`)
}
func TestStepsAllowsExactlyOneCurrentStep(t *testing.T) {
	refuse(t, "current", func() {
		Steps(StepsProps{Steps: []Step{{Label: "Source"}, {Label: "Build"}, {Label: "Deploy", State: "current"}}, Current: 2}, nil)
	})
	refuse(t, "current", func() {
		Steps(StepsProps{Steps: []Step{{Label: "Source", State: "current"}, {Label: "Build", State: "current"}}}, nil)
	})
	if count(Steps(StepsProps{Steps: []Step{{Label: "Source"}, {Label: "Build", State: "current"}}, Current: 2}, nil), `aria-current="step"`) != 1 {
		t.Error("expected 1 aria-current=step")
	}
}
func TestTimelineMetaQualifiesTheTitle(t *testing.T) {
	got := string(Timeline(TimelineProps{Events: []Event{{Title: "Role granted", Meta: "by dom"}}}, nil))
	hasAll(t, got, "<p>Role granted</p>", "<span>by dom</span>")
	if strings.Index(got, "Role granted") > strings.Index(got, "by dom") {
		t.Error("meta before title")
	}
}
func TestSpacerIsHiddenAndEmpty(t *testing.T) {
	hasAll(t, Spacer(SpacerProps{Grow: 1}, nil), `<span aria-hidden="true" data-hui-grow="1"></span>`)
}
func TestSpacerRefusesAGrowNoRuleCarries(t *testing.T) {
	mustRefuse(t, "grow 0", func() { Spacer(SpacerProps{Grow: 0}, nil) })
	mustRefuse(t, "grow 5", func() { Spacer(SpacerProps{Grow: 5}, nil) })
}
func TestSpacerRefusesALeaderAndARuleAtOnce(t *testing.T) {
	mustRefuse(t, "leader and rule", func() { Spacer(SpacerProps{Grow: 1, Leader: true, Rule: true}, nil) })
}

// --- Sweep Content ---

func TestSweepContentConfiguredHrefsAreRefused(t *testing.T) {
	refuse(t, "Href", func() { Card(CardProps{Title: "T", Href: "javascript:alert(1)"}, nil) })
	refuse(t, "Action", func() { Card(CardProps{Title: "T", Href: "/apps", Action: render.HTML(`<a href="/all">All</a>`)}, nil) })
	refuse(t, "Href", func() { StatCard(StatCardProps{Label: "L", Value: "1", Href: "//evil.example/x"}, nil) })
	refuse(t, "Action", func() {
		StepWizard(StepWizardProps{Action: "javascript:alert(1)", Steps: []WizardStep{{Heading: "S"}}}, nil)
	})
}
func TestSweepContentRPCSinksAreSameOrigin(t *testing.T) {
	refuse(t, "LazyPath", func() {
		Tree(TreeProps{ID: "t", Label: "T", LazySignalPrefix: "t", Nodes: []TreeNode{{ID: "v", Label: "v", LazyPath: "//evil.example/x"}}}, nil)
	})
	items := []SortableItem{{Key: "a", Label: "A"}}
	refuse(t, "RPCPath", func() {
		SortableList(SortableListProps{Label: "L", RPCPath: "https://evil.example/m", Items: items}, nil)
	})
	refuse(t, "ConflictRPC", func() {
		SortableList(SortableListProps{Label: "L", ConflictRPC: "//evil.example/c", Items: items}, nil)
	})
}
func TestSweepContentTreeIsOneTabStop(t *testing.T) {
	got := Tree(TreeProps{ID: "t", Label: "T", Nodes: []TreeNode{{ID: "a", Label: "A", Href: "/a"}, {ID: "b", Label: "B", Children: []TreeNode{{ID: "c", Label: "C", Href: "/c"}}}}}, nil)
	if count(got, `tabindex="0"`) != 1 {
		t.Error("tree has != 1 tabindex=0")
	}
	hasAll(t, got, `<a href="/a" tabindex="-1">`, `<a href="/c" tabindex="-1">`, `<button aria-hidden="true" data-hui-tree-toggle="" tabindex="-1" type="button">`)
}
func TestSweepContentBehaviorsRegisterTheirMarkersAndRequires(t *testing.T) {
	for _, tc := range []struct {
		name, marker string
		requires     []string
	}{
		{TreeBehaviorName, "[data-hui-tree]", []string{"rpc"}},
		{SortableListBehaviorName, "[data-hui-sortable]", nil},
		{SortableDragBehaviorName, "[data-hui-sortable]", []string{SortableListBehaviorName}},
		{CarouselBehaviorName, "[data-hui-carousel]", nil},
		{WizardBehaviorName, "[data-hui-step-wizard]", nil},
	} {
		e, ok := uiregistry.LookupBehavior(tc.name)
		if !ok || !slices.Equal(e.Markers, []string{tc.marker}) || !slices.Equal(e.Requires, tc.requires) {
			t.Errorf("%s: ok=%v markers=%v requires=%v", tc.name, ok, e.Markers, e.Requires)
		}
	}
}
func TestSweepContentTableCarriesAnExplicitEmptyFilter(t *testing.T) {
	q := sortHrefs(t, Table(TableProps{Path: "/apps", Query: url.Values{"saved": {"S"}, "filter": {""}}, Columns: []Column{{Key: "name", Header: "Name", Sortable: true}}}, nil))[0].Query()
	if v, ok := q["filter"]; !ok || len(v) != 1 || v[0] != "" || q.Get("saved") != "S" {
		t.Errorf("empty filter lost: %v", q)
	}
}
func TestSweepContentTableSortHrefMeetsTheAnchorPolicy(t *testing.T) {
	refuse(t, "Table Path", func() {
		Table(TableProps{Path: "/apps%0Ax", Columns: []Column{{Key: "name", Header: "Name", Sortable: true}}}, nil)
	})
}
func TestSweepContentSelectAllHeaderIsNamedAndNeverSubmitted(t *testing.T) {
	hasAll(t, Table(TableProps{Columns: []Column{{Key: "pick", SelectAll: "ids"}}}, nil), `<input aria-label="Select all rows" data-hui-table-select-all="ids" type="checkbox">`)
	named := Table(TableProps{Columns: []Column{{Key: "pick", Header: "Pick", SelectAll: "ids"}}}, nil)
	hasAll(t, named, `aria-label="Pick"`)
	hasNone(t, named, "name=")
}
func TestSweepContentPageSurfacesDefaultTheirHeadingLevel(t *testing.T) {
	hasAll(t, PageHeader(PageHeaderProps{Title: "Apps", Level: 9}, nil), "<h1>")
	hasAll(t, PageHeader(PageHeaderProps{Title: "Apps", Level: 2}, nil), "<h2>")
	hasAll(t, EmptyState(EmptyStateProps{Title: "None"}, nil), "<h3")
	hasAll(t, EmptyState(EmptyStateProps{Title: "None", Level: 7}, nil), "<h3")
	hasAll(t, EmptyState(EmptyStateProps{Title: "None", Level: 2}, nil), "<h2")
}
func TestSweepContentEyebrowsAreHidden(t *testing.T) {
	hasAll(t, PageHeader(PageHeaderProps{Title: "Northwind", Eyebrow: "Customers"}, nil), `<p aria-hidden="true">Customers</p>`)
	hasAll(t, Section(SectionProps{Title: "Cluster", Eyebrow: "01 / Overview"}, nil), `<p aria-hidden="true">01 / Overview</p>`)
}
func TestSweepContentStatCardActionSitsOutsideTheLink(t *testing.T) {
	got := string(StatCard(StatCardProps{Label: "Invoices", Value: "75", Href: "/invoices",
		Icon: render.HTML(`<svg width="1" height="1"></svg>`), Action: render.HTML(`<button type="button">New</button>`)}, nil))
	if open, closed, action := strings.Index(got, "<a "), strings.Index(got, "</a>"), strings.Index(got, "<button"); open < 0 || closed < open || action < closed {
		t.Errorf("action inside link:\n%s", got)
	}
	hasAll(t, got, `<span aria-hidden="true"><svg`)
}
func TestSweepContentSelectionDrawsItsBar(t *testing.T) {
	bar, body := render.HTML(`<form id="bulk"></form>`), render.HTML(`<p>rows</p>`)
	refuse(t, "Bar", func() { Selection(SelectionProps{Body: body, Bar: " "}, nil) })
	refuse(t, "Body", func() { Selection(SelectionProps{Bar: bar}, nil) })
	above := string(Selection(SelectionProps{Bar: bar, Body: body}, nil))
	if strings.Index(above, "<form") > strings.Index(above, "<p>rows") {
		t.Error("non-floating bar after rows")
	}
	hasNone(t, above, "data-hui-selection")
	floating := string(Selection(SelectionProps{Floating: true, Form: "bulk", Bar: bar, Body: body, Copy: render.HTML(`<button type="button">Copy</button>`)}, nil))
	if strings.Index(floating, "<p>rows") > strings.Index(floating, "<form") {
		t.Error("floating bar before rows")
	}
	hasAll(t, floating, `data-hui-selection=""`, `<span data-hui-selection-count="">0</span>`, `aria-label="Clear selection" data-cui-internal="" form="bulk" type="reset"`)
	hasNone(t, floating, "data-hui-selection-copy")
}
func TestSweepContentSortableRowIsTheOnlyControl(t *testing.T) {
	got := SortableList(SortableListProps{Label: "L", Items: []SortableItem{{Key: "a", Label: "A"}}}, nil)
	hasNone(t, got, "<button", "draggable", "aria-grabbed")
	hasAll(t, got, `<span aria-hidden="true" data-hui-sortable-grip=""><svg`)
}
func TestSweepContentRenewSortableVersionEscapesAndSkipsEmpty(t *testing.T) {
	w := httptest.NewRecorder()
	RenewSortableVersion(w, "v 1/é")
	if got := w.Header().Get(sortableVersionHeader); got != "v%201%2F%C3%A9" {
		t.Errorf("version header = %q", got)
	}
	empty := httptest.NewRecorder()
	RenewSortableVersion(empty, "")
	if _, ok := empty.Header()[sortableVersionHeader]; ok {
		t.Error("empty version set header")
	}
}
func TestSweepContentGalleryUnsafeSrcDegrades(t *testing.T) {
	got := Gallery(GalleryProps{Label: "P", Items: []GalleryItem{{Src: "javascript:alert(1)", Alt: "a"}}}, nil)
	hasNone(t, got, "javascript:")
	hasAll(t, got, `href="#"`, `src="/__gofastr/blank.png"`)
}
func TestSweepContentDerivedIDsAreUnique(t *testing.T) {
	ctx := render.WithIDScope(context.Background())
	out := string(group(
		Section(SectionProps{Title: "Apps", Ctx: ctx}, nil), Section(SectionProps{Title: "Apps", Ctx: ctx}, nil),
		Section(SectionProps{Title: "Kept", ID: "kept", Ctx: ctx}, nil), Section(SectionProps{Title: "Other", ID: "section-taken", Ctx: ctx}, nil),
		Section(SectionProps{Title: "Taken", Ctx: ctx}, nil),
		Carousel(CarouselProps{Label: "Tour", Ctx: ctx, Slides: []CarouselSlide{{Content: render.Text("1")}}}, nil),
		Carousel(CarouselProps{Label: "Tour", Ctx: ctx, Slides: []CarouselSlide{{Content: render.Text("1")}}}, nil),
	))
	if strings.Count(out, `id="section-apps-title"`) != 1 {
		t.Error("duplicate section-apps-title")
	}
	hasAll(t, out, `id="kept-title"`)
	assertUniqueIDs(t, "derived ids", out)
}
func TestSweepContentStepWizardHeadingTakesScriptFocus(t *testing.T) {
	hasAll(t, StepWizard(StepWizardProps{Action: "/setup", Steps: []WizardStep{{Heading: "Source"}}}, nil), `<h2 data-cui-internal="" tabindex="-1">Source</h2>`)
}
func TestSweepContentJSONTreeSortsKeys(t *testing.T) {
	got := renderTree(JSONTreeProps{Value: map[string]any{"zeta": 1, "alpha": 2, "mid": 3}})
	if a, m, z := strings.Index(got, "alpha"), strings.Index(got, "mid"), strings.Index(got, "zeta"); a < 0 || a > m || m > z {
		t.Error("JSONTree keys not sorted")
	}
}

func axNameOf(t *testing.T, ctx context.Context, sel string) string {
	t.Helper()
	var nodes []*chromedp.Node
	chromedptest.MustDof(t, ctx, "finding "+sel, chromedptest.Into(&nodes, chromedp.Nodes(chromedp.CSS(sel))))
	var name string
	chromedptest.MustDof(t, ctx, "reading accessible name of "+sel, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		ax, err := chromedp.Call(ctx, accessibility.GetPartialAXTree, accessibility.GetPartialAXTreeParams{BackendNodeID: nodes[0].BackendNodeID, FetchRelatives: new(false)})
		if err != nil || len(ax.Nodes) == 0 || ax.Nodes[0].Name == nil {
			return err
		}
		return json.Unmarshal(ax.Nodes[0].Name.Value, &name)
	}))
	return name
}

func TestE2E_TextareaJSONCheck(t *testing.T) {
	t.Parallel()
	ctx := openBehavior(t, `<form id="f">`+string(Textarea(TextareaProps{Name: "meta", ID: "meta", JSON: "Enter valid JSON"}, nil))+`</form>`, ControlsBehaviorName)
	type state struct {
		Valid   bool   `json:"valid"`
		Invalid string `json:"invalid"`
		Msg     string `json:"msg"`
	}
	set := func(v string) state {
		t.Helper()
		return evalInto[state](t, ctx, `(() => {
			const el = document.getElementById('meta');
			el.value = `+"`"+v+"`"+`;
			el.dispatchEvent(new Event('input', {bubbles: true}));
			return {valid: document.getElementById('f').checkValidity(), invalid: el.getAttribute('aria-invalid') || '', msg: el.validationMessage};
		})()`)
	}
	if s := set(`{"plan": `); s.Valid || s.Invalid != "true" || s.Msg != "Enter valid JSON" {
		t.Errorf("broken JSON = %+v", s)
	}
	if s := set(`{"plan": "pro"}`); !s.Valid || s.Invalid != "" {
		t.Errorf("valid JSON = %+v", s)
	}
	if s := set(``); !s.Valid {
		t.Errorf("empty text = %+v", s)
	}
}

type counterLiveCase struct {
	name       string
	firstFrame bool
	liveValue  string
}

func TestE2E_CounterAnimationDoesNotOverwriteALiveValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []counterLiveCase{
		{name: "before-first-frame", liveValue: "42"},
		{name: "between-frames", firstFrame: true, liveValue: "42"},
		{name: "matching-painted-value", firstFrame: true, liveValue: "0"},
	} {
		t.Run(tc.name, func(t *testing.T) { counterAnimationKeepsLiveValue(t, tc) })
	}
}

func counterAnimationKeepsLiveValue(t *testing.T, tc counterLiveCase) {
	from := 0
	counter := Counter(CounterProps{Signal: "seats", Label: "Seats", Value: 10, AnimateFrom: &from, DurationMS: 1200}, nil)
	ctx := openBehavior(t, `<script>window.__counterFrames=[];window.requestAnimationFrame=cb=>window.__counterFrames.push({callback:cb,requested:performance.now()});</script>`+string(counter), ControlsBehaviorName)
	const read = `document.querySelector('[data-cui-signal="seats"]').textContent + '|' + window.__gofastr.getSignal('seats')`
	const queued = `String(window.__counterFrames.length)`
	if got := evalString(t, ctx, read); got != "10|10" {
		t.Fatalf("before the first frame the counter shows|holds %q, want 10|10", got)
	}
	if got := evalString(t, ctx, queued); got != "1" {
		t.Fatalf("module load queued %s animation frames, want 1", got)
	}
	if tc.firstFrame {
		mustEval(t, ctx, `window.__counterFrames.splice(0).forEach(f => f.callback(f.requested))`)
		if got := evalString(t, ctx, read); got != "0|10" {
			t.Fatalf("the first frame shows|holds %q, want 0|10", got)
		}
	}
	mustEval(t, ctx, `window.__gofastr.setSignal('seats', `+tc.liveValue+`)`)
	want := tc.liveValue + "|" + tc.liveValue
	if got := evalString(t, ctx, read); got != want {
		t.Fatalf("the live write shows|holds %q, want %s", got, want)
	}
	mustEval(t, ctx, `window.__counterFrames.splice(0).forEach(f => f.callback(f.requested + 1200))`)
	if got := evalString(t, ctx, read); got != want {
		t.Fatalf("after the queued frame the counter shows|holds %q, want %s", got, want)
	}
	mustEval(t, ctx, `window.__gofastr._moduleScanners['headless-controls'](document)`)
	if got := evalString(t, ctx, queued); got != "0" {
		t.Fatalf("a rescan queued %s animation frames, want 0", got)
	}
	if got := evalString(t, ctx, read); got != want {
		t.Fatalf("a rescan of the same counter shows|holds %q, want %s", got, want)
	}
}

func TestE2E_StepperRespectsTheStepBase(t *testing.T) {
	t.Parallel()
	min, max := 1, 11
	n := NumberInput(NumberInputProps{Name: "qty", Label: "Qty", Min: &min, Max: &max, Step: 5, Value: "3"}, nil)
	ctx := openBehavior(t, `<form>`+string(n)+`</form>`, ControlsBehaviorName)
	step := `document.querySelector('[data-hui-number-input-increment]').click(); (() => { const i = document.getElementById('qty'); return i.value + '|' + i.validity.stepMismatch; })()`
	for _, want := range []string{"6|false", "11|false", "11|false"} {
		if got := evalString(t, ctx, step); got != want {
			t.Fatalf("+ (min 1, max 11, step 5) gave %q, want %s", got, want)
		}
	}
	if got := evalString(t, ctx, `document.querySelector('[data-hui-number-input-decrement]').click(); document.getElementById('qty').value`); got != "6" {
		t.Fatalf("- from 11 gave %q, want 6", got)
	}
}

func TestE2E_NamedCounterStepMovesTheSubmittedValue(t *testing.T) {
	body := `<form id="cf">` + string(Counter(CounterProps{Signal: "seats", Label: "Seats", Name: "seats", Value: 4}, nil)) + `</form>`
	ctx := behaviorPage(t, startBehaviorServer(t, body))
	mustEval(t, ctx, `window.__gofastr.setSignal('seats', 4); document.querySelector('[data-cui-signal-inc="seats"]').click()`)
	if !pollTrue(ctx, `new FormData(document.getElementById('cf')).get('seats') === '5'`) {
		t.Fatalf("after one step the form submits seats=%s, want 5",
			evalString(t, ctx, `String(new FormData(document.getElementById('cf')).get('seats')) + ' text=' + document.querySelector('input[name=seats]').textContent`))
	}
	if role := evalString(t, ctx, `document.querySelector('input[name=seats]').getAttribute('role') || ''`); role != "" {
		t.Fatalf("the counter's input was given role=%q over its spinbutton role", role)
	}
}

func TestE2E_CounterStepsFromItsOwnValue(t *testing.T) {
	t.Parallel()
	body := string(Counter(CounterProps{Signal: "qty", Label: "Quantity", Value: 4}, nil)) +
		`<form id="cf">` + string(Counter(CounterProps{Signal: "seats", Label: "Seats", Name: "seats", Value: 7}, nil)) + `</form>`
	ctx := openBehavior(t, body, ControlsBehaviorName)
	mustEval(t, ctx, `document.querySelector('[data-cui-signal-inc="qty"]').click(); document.querySelector('[data-cui-signal-inc="seats"]').click()`)
	mustPollf(t, ctx, `window.__gofastr.getSignal('qty') === 5 && document.querySelector('[data-cui-signal="qty"]').textContent === '5'`,
		"after one + on a counter showing 4 it reads %q (signal %q), want 5",
		evalString(t, ctx, `document.querySelector('[data-cui-signal="qty"]').textContent`),
		evalString(t, ctx, `String(window.__gofastr.getSignal('qty'))`))
	mustPollf(t, ctx, `new FormData(document.getElementById('cf')).get('seats') === '8'`,
		"after one + on a named counter holding 7 the form submits seats=%s, want 8",
		evalString(t, ctx, `String(new FormData(document.getElementById('cf')).get('seats'))`))
}

func TestE2E_CounterIslandSwapTakesTheServersValue(t *testing.T) {
	t.Parallel()
	first := string(Counter(CounterProps{Signal: "qty", Label: "Quantity", Value: 4}, nil))
	next := string(Counter(CounterProps{Signal: "qty", Label: "Quantity", Value: 9}, nil))
	ctx := openBehavior(t, `<div id="isl">`+first+`</div><template id="next">`+next+`</template>`, ControlsBehaviorName)
	const inc = `document.querySelector('[data-cui-signal-inc="qty"]').click()`
	mustEval(t, ctx, inc+`; `+inc)
	mustPoll(t, ctx, `window.__gofastr.getSignal('qty') === 6`, "two + from 4 did not reach 6")
	mustEval(t, ctx, `window.__gofastr._moduleScanners['headless-controls'](document)`)
	time.Sleep(200 * time.Millisecond)
	if got := evalString(t, ctx, `document.querySelector('[data-cui-signal="qty"]').textContent + '|' + window.__gofastr.getSignal('qty')`); got != "6|6" {
		t.Fatalf("a rescan of the same counter re-seeded it: shows|holds %q, want 6|6", got)
	}
	mustEval(t, ctx, `document.getElementById('isl').innerHTML = document.getElementById('next').innerHTML`)
	mustPoll(t, ctx, `window.__gofastr.getSignal('qty') === 9`, "after swap signal did not become 9")
	mustEval(t, ctx, inc)
	mustPoll(t, ctx, `document.querySelector('[data-cui-signal="qty"]').textContent === '10'`, "one + after swap did not show 10")
}

func TestE2E_ToggleButtonsKeepOneAccessibleName(t *testing.T) {
	t.Parallel()
	toggle := ToggleAction(ToggleActionProps{Endpoint: "/__hui/ok", IdleLabel: "Watch", CommittedLabel: "Watching", AllowUntoggle: true}, nil)
	ctx := openBehavior(t, string(toggle), BehaviorName)
	const btn = `[data-hui-action]`
	if got := axNameOf(t, ctx, btn); got != "Watch" {
		t.Fatalf("idle toggle is named %q, want Watch", got)
	}
	mustClick(t, ctx, btn)
	mustPoll(t, ctx, `document.querySelector('[data-hui-action]').getAttribute('data-state') === 'committed'`, "the toggle never committed")
	if got := evalString(t, ctx, `document.querySelector('[data-hui-action]').getAttribute('aria-pressed')`); got != "true" {
		t.Fatalf("committed toggle has aria-pressed=%q, want true", got)
	}
	if got := axNameOf(t, ctx, btn); got != "Watch" {
		t.Fatalf("committed toggle is named %q, want Watch", got)
	}
	if got := evalString(t, ctx, `String(document.querySelector('[data-hui-action-done]').hidden)`); got != "false" {
		t.Fatal("the committed label is not shown")
	}
	mustClick(t, ctx, btn)
	mustPoll(t, ctx, `document.querySelector('[data-hui-action]').getAttribute('data-state') === 'idle'`, "the toggle never untoggled")
	if got := axNameOf(t, ctx, btn); got != "Watch" {
		t.Fatalf("untoggled toggle is named %q, want Watch", got)
	}
}

func TestE2E_PasswordRevealSwapsAccessibleName(t *testing.T) {
	t.Parallel()
	ctx := openBehavior(t, string(Password(PasswordProps{Name: "pw", ID: "pw"}, nil)), BehaviorName)
	const reveal = `[data-hui-reveal]`
	if got := axNameOf(t, ctx, reveal); got != "Show password" {
		t.Fatalf("masked reveal button is named %q, want Show password", got)
	}
	mustClick(t, ctx, reveal)
	if got := evalString(t, ctx, `String(document.querySelector('[data-hui-reveal]').hasAttribute('aria-pressed'))`); got != "false" {
		t.Fatalf("revealed password's button must not set aria-pressed, got %q", got)
	}
	if got := axNameOf(t, ctx, reveal); got != "Hide password" {
		t.Fatalf("revealed password button is named %q, want Hide password", got)
	}
	if got := evalString(t, ctx, `document.querySelector('[data-hui-reveal]').textContent`); got != "Hide" {
		t.Fatalf("revealed password button text = %q, want Hide", got)
	}
	mustClick(t, ctx, reveal)
	if got := axNameOf(t, ctx, reveal); got != "Show password" {
		t.Fatalf("re-masked password button is named %q, want Show password", got)
	}
	if got := evalString(t, ctx, `document.querySelector('[data-hui-reveal]').textContent`); got != "Show" {
		t.Fatalf("re-masked password button text = %q, want Show", got)
	}
}

func TestE2E_RatingArrowsFollowReadingOrder(t *testing.T) {
	t.Parallel()
	ltr := Rating(RatingProps{Name: "ltr", Label: "LTR", Value: 3}, nil)
	rtl := Rating(RatingProps{Name: "rtl", Label: "RTL", Value: 3}, nil)
	ctx := behaviorPage(t, startBehaviorServer(t, string(ltr)+`<div dir="rtl">`+string(rtl)+`</div>`))
	for _, step := range []struct{ sel, key, name, want string }{
		{"#ltr-3", kb.ArrowRight, "ltr", "4"},
		{"#ltr-4", kb.ArrowLeft, "ltr", "3"},
		{"#ltr-3", kb.ArrowDown, "ltr", "4"},
		{"#rtl-3", kb.ArrowLeft, "rtl", "4"},
		{"#rtl-4", kb.ArrowRight, "rtl", "3"},
	} {
		chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(step.sel)), chromedp.KeyEvent(step.key))
		if got := evalString(t, ctx, `(document.querySelector('input[name=`+step.name+`]:checked') || {}).value || ''`); got != step.want {
			t.Fatalf("%s %s checked %q, want %s", step.sel, step.name, got, step.want)
		}
	}
}

func TestE2E_TagInputSafariCompositionEnterDoesNotCommit(t *testing.T) {
	t.Parallel()
	ctx := openBehavior(t, string(TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"go"}}, nil)), CollectionsBehaviorName)
	got := evalString(t, ctx, `(function(){
		var f = document.querySelector('[data-hui-tag-input-field]');
		var chips = function () { return document.querySelectorAll('[data-hui-tag-input-remove]').length; };
		f.value = '日本語';
		f.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', keyCode:229, bubbles:true, cancelable:true}));
		var safari = chips() + ':' + f.value;
		f.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', bubbles:true, cancelable:true}));
		return safari + '|' + chips();
	})()`)
	if got != "1:日本語|2" {
		t.Fatalf("[chips:field after Safari's composition Enter|chips after a plain Enter] = %q, want 1:日本語|2", got)
	}
}

func TestE2E_WhenRegionFollowsAFormReset(t *testing.T) {
	t.Parallel()
	region := ConditionalField(ConditionalFieldProps{When: "plan", Value: "pro", ID: "pro-only"}, nil, render.HTML(`<input id="seats" name="seats">`))
	body := `<form id="f"><select id="plan" name="plan"><option value="free" selected>Free</option><option value="pro">Pro</option></select>` + string(region) + `</form>`
	ctx := openBehavior(t, body, "headless-when")
	mustPoll(t, ctx, `document.getElementById('pro-only').hidden`, "the region never hid for the free plan")
	setSelectValue(t, ctx, "plan", "pro")
	mustPoll(t, ctx, `!document.getElementById('pro-only').hidden`, "the region never showed for pro")
	mustEval(t, ctx, `document.getElementById('f').reset()`)
	time.Sleep(300 * time.Millisecond)
	if got := evalString(t, ctx, `document.getElementById('plan').value + '|' + document.getElementById('pro-only').hidden + '|' + document.getElementById('seats').disabled`); got != "free|true|true" {
		t.Fatalf("after reset [plan|region hidden|seats disabled] = %q, want free|true|true", got)
	}
}

func TestE2E_LeaveGuardCountsAFormAssociatedControl(t *testing.T) {
	t.Parallel()
	ctx := openBehavior(t, `<form id="lf" data-hui-leave-guard><input name="a"></form><input id="outside" name="b" form="lf">`, "headless-leaveguard")
	chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.ID(`outside`), "x"))
	time.Sleep(200 * time.Millisecond)
	if !evalBool(t, ctx, `document.getElementById('lf').hasAttribute('data-hui-dirty')`) {
		t.Fatal("typing into a form=lf control outside the form element left the guarded form clean")
	}
	mustEval(t, ctx, `document.getElementById('lf').reset()`)
	mustPoll(t, ctx, `!document.getElementById('lf').hasAttribute('data-hui-dirty')`, "the guarded form's reset left it dirty")
}

func setSelectValue(t *testing.T, ctx context.Context, id, val string) {
	t.Helper()
	mustEval(t, ctx, `(() => { const sel = document.getElementById('`+id+`'); sel.value = `+string(mustJSON(val))+`; sel.dispatchEvent(new Event('change', {bubbles: true})); })()`)
}

func TestE2E_WhenFollowsBoolPair(t *testing.T) {
	t.Parallel()
	page := string(Form(FormProps{Action: "/x"}, nil,
		Input(InputProps{Type: "hidden", Name: "rush", Value: "false"}, nil),
		Choice(ChoiceProps{Type: "checkbox", Name: "rush", Value: "true", Label: "Rush", ID: "rush"}, nil),
		ConditionalField(ConditionalFieldProps{When: "rush", Values: []string{"true"}}, nil, Input(InputProps{Name: "by", ID: "rush-by"}, nil)),
		ConditionalField(ConditionalFieldProps{When: "rush", Values: []string{"false"}}, nil, Input(InputProps{Name: "slot", ID: "slow-slot"}, nil)),
	))
	ctx := behaviorPage(t, startBehaviorServer(t, page))
	const regions = `document.querySelectorAll('[data-hui-when]')`
	mustPoll(t, ctx, regions+`.length === 2 && `+regions+`[0].hidden && !`+regions+`[1].hidden`, `unchecked: true region must hide and false region show`)
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID("rush")))
	mustPoll(t, ctx, `!`+regions+`[0].hidden && `+regions+`[1].hidden`, `checked: true region must show and false region hide`)
}

func TestE2E_WhenInShowsEachListedValue(t *testing.T) {
	t.Parallel()
	hostile := `webhook, "both"]`
	sel := Select(SelectProps{Name: "notify", ID: "notify-sel", Options: []Option{{Value: "email", Label: "Email"}, {Value: hostile, Label: "Both"}, {Value: "none", Label: "None"}}, Selected: "none"}, nil)
	region := ConditionalField(ConditionalFieldProps{When: "notify", Values: []string{"email", hostile}}, nil, Input(InputProps{Name: "addr", ID: "in-addr"}, nil))
	ctx := behaviorPage(t, startBehaviorServer(t, string(Form(FormProps{Action: "/x"}, nil, sel, region))))
	mustPoll(t, ctx, `document.querySelector('[data-hui-when]').hidden`, "the region was never hidden for the unlisted value")
	if !evalBool(t, ctx, `document.getElementById('in-addr').disabled`) {
		t.Fatal("the hidden region left its control enabled")
	}
	for _, v := range []string{"email", hostile} {
		setSelectValue(t, ctx, "notify-sel", v)
		mustPollf(t, ctx, `!document.querySelector('[data-hui-when]').hidden`, "the region never showed for %q", v)
		if evalBool(t, ctx, `document.getElementById('in-addr').disabled`) {
			t.Fatalf("the shown region kept its control disabled for %q", v)
		}
	}
	setSelectValue(t, ctx, "notify-sel", "none")
	mustPoll(t, ctx, `document.querySelector('[data-hui-when]').hidden`, "the region never hid again for the unlisted value")
}

func TestE2E_WhenInFollowsRadioAndCheckbox(t *testing.T) {
	t.Parallel()
	page := string(Form(FormProps{Action: "/x"}, nil,
		Choice(ChoiceProps{Type: "radio", Name: "freq", Value: "daily", Label: "Daily", ID: "freq-daily"}, nil),
		Choice(ChoiceProps{Type: "radio", Name: "freq", Value: "weekly", Label: "Weekly", ID: "freq-weekly"}, nil),
		ConditionalField(ConditionalFieldProps{When: "freq", Values: []string{"daily", "weekly"}}, nil, Input(InputProps{Name: "at", ID: "radio-at"}, nil)),
		Choice(ChoiceProps{Type: "checkbox", Name: "digest", Value: "on", Label: "Digest", ID: "digest"}, nil),
		ConditionalField(ConditionalFieldProps{When: "digest", Values: []string{"on"}}, nil, Input(InputProps{Name: "when", ID: "digest-when"}, nil)),
	))
	ctx := behaviorPage(t, startBehaviorServer(t, page))
	mustPoll(t, ctx, `document.querySelectorAll('[data-hui-when]').length === 2 && document.querySelectorAll('[data-hui-when]')[0].hidden && document.querySelectorAll('[data-hui-when]')[1].hidden`,
		"the regions never hid for the unlisted starting values")
	for _, step := range []struct{ id, check, msg string }{
		{"freq-weekly", `!document.querySelectorAll('[data-hui-when]')[0].hidden`, "never showed for listed radio"},
		{"freq-daily", `!document.querySelectorAll('[data-hui-when]')[0].hidden`, "hid between two listed values"},
		{"digest", `!document.querySelectorAll('[data-hui-when]')[1].hidden`, "never showed for listed checkbox"},
		{"digest", `document.querySelectorAll('[data-hui-when]')[1].hidden`, "unchecked checkbox showed region"},
	} {
		chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID("#"+step.id)))
		mustPoll(t, ctx, step.check, step.msg)
	}
}

func TestE2E_WhenInHidesOnAnUnparsableList(t *testing.T) {
	t.Parallel()
	ctx := behaviorPage(t, startBehaviorServer(t, `<select name="plan" id="plan"><option value="pro">Pro</option></select><div data-hui-when="plan" data-hui-when-in="not json"><input name="seats" id="seats"></div>`))
	mustPoll(t, ctx, `document.querySelector('[data-hui-when]').hidden`, "unparsable list must hide")
	setSelectValue(t, ctx, "plan", "pro")
	mustPoll(t, ctx, `document.querySelector('[data-hui-when]').hidden && document.getElementById('seats').disabled`, "unparsable list matched a value")
}

func TestE2E_OneTimeCodeTypingPasteKeyboardAndFormSubmit(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	field := Field(FieldProps{Label: "Verification code", For: "otp-e2e", Required: true}, nil, func(c FieldControl) render.HTML {
		return OneTimeCode(OneTimeCodeProps{Name: "code", ID: c.ID, Digits: 6, GroupSize: 3, Required: c.Required, DescribedBy: c.DescribedBy}, nil)
	})
	ctx := openBehavior(t, `<form id="f">`+string(field)+`<button type="submit">Send</button></form>`, "headless-otp", ValidityBehaviorName)
	mustPoll(t, ctx, `!!document.querySelector('[data-hui-otp]')?.hasAttribute('data-hui-otp-ready')`, "OTP did not boot")
	assertOTPTypingAndForm(t, ctx)
	assertOTPBackspaceAndNav(t, ctx)
	assertOTPPasteAutofillAndReset(t, ctx)
}

func assertOTPTypingAndForm(t *testing.T, ctx context.Context) {
	t.Helper()
	mustClick(t, ctx, `label[for="otp-e2e"]`)
	mustPoll(t, ctx, `document.activeElement?.getAttribute('data-hui-otp-cell') === '0'`, "clicking label did not redirect focus to first digit cell")
	mustSendKeys(t, ctx, `[data-hui-otp-cell="0"]`, "0a42819")
	mustPoll(t, ctx, `document.getElementById('otp-e2e').value === '042819' && [...document.querySelectorAll('[data-hui-otp-cell]')].map(c => c.value).join('') === '042819'`, "typing digits did not sync")
	mustPoll(t, ctx, `(() => { const fd = [...new FormData(document.getElementById('f')).entries()]; return fd.length === 1 && fd[0][0] === 'code' && fd[0][1] === '042819'; })()`, "form serialization mismatch")
}

func assertOTPBackspaceAndNav(t *testing.T, ctx context.Context) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.Backspace), chromedp.KeyEvent(kb.Backspace))
	mustPoll(t, ctx, `document.getElementById('otp-e2e').value === '0428' && document.activeElement?.getAttribute('data-hui-otp-cell') === '4'`, "Backspace failed")
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.ArrowLeft))
	mustPoll(t, ctx, `document.activeElement?.getAttribute('data-hui-otp-cell') === '3'`, "ArrowLeft failed")
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.Tab))
	mustPoll(t, ctx, `document.activeElement?.getAttribute('data-hui-otp-cell') === '4'`, "Tab failed")
}

func assertOTPPasteAutofillAndReset(t *testing.T, ctx context.Context) {
	t.Helper()
	mustEval(t, ctx, `(() => { const c = document.querySelector('[data-hui-otp-cell="4"]'); c.focus(); const dt = new DataTransfer(); dt.setData('text/plain', '009-321'); c.dispatchEvent(new ClipboardEvent('paste', {bubbles: true, cancelable: true, clipboardData: dt})); })()`)
	mustPoll(t, ctx, `document.getElementById('otp-e2e').value === '009321' && [...document.querySelectorAll('[data-hui-otp-cell]')].map(c => c.value).join('') === '009321'`, "paste failed")
	mustEval(t, ctx, `(() => { const c0 = document.querySelector('[data-hui-otp-cell="0"]'); c0.value = '123456'; c0.dispatchEvent(new Event('input', {bubbles: true})); })()`)
	mustPoll(t, ctx, `document.getElementById('otp-e2e').value === '123456' && [...document.querySelectorAll('[data-hui-otp-cell]')].map(c => c.value).join('') === '123456'`, "SMS autofill failed")
	assertOTPInvalidAfterBlur(t, ctx)
	mustEval(t, ctx, `document.getElementById('f').reset()`)
	mustPoll(t, ctx, `document.getElementById('otp-e2e').value === '' && [...document.querySelectorAll('[data-hui-otp-cell]')].every(c => c.value === '')`, "form reset did not clear segmented cells")
}

func assertOTPInvalidAfterBlur(t *testing.T, ctx context.Context) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`new Promise(done => {
		const digit = document.querySelector('[data-hui-otp-cell="0"]');
		digit.focus(); digit.blur();
		document.getElementById('otp-e2e').setAttribute('aria-invalid', 'true');
		setTimeout(done, 0);
	})`, chromedp.EvalAwaitPromise))
	mustPoll(t, ctx, `document.getElementById('otp-e2e').getAttribute('aria-invalid') === 'true' && document.querySelector('[data-hui-otp]').hasAttribute('data-invalid') && [...document.querySelectorAll('[data-hui-otp-cell]')].every(c => c.getAttribute('aria-invalid') === 'true')`, "aria-invalid did not mirror to cells")
	mustEval(t, ctx, `document.getElementById('otp-e2e').removeAttribute('aria-invalid')`)
	mustPoll(t, ctx, `!document.querySelector('[data-hui-otp]').hasAttribute('data-invalid') && [...document.querySelectorAll('[data-hui-otp-cell]')].every(c => !c.hasAttribute('aria-invalid'))`, "clearing error left digits marked invalid")
}

func TestE2E_OneTimeCodeCanonicalAutofill(t *testing.T) {
	t.Parallel()
	field := Field(FieldProps{Label: "Recovery code", For: "otp"}, nil, func(c FieldControl) render.HTML {
		return OneTimeCode(OneTimeCodeProps{ID: c.ID, Name: "code"}, nil)
	})
	ctx := behaviorPage(t, startBehaviorServer(t, string(field)))
	mustPoll(t, ctx, `!!document.querySelector('[data-hui-otp-ready]')`, "OTP not bound")
	if got := axNameOf(t, ctx, "[data-hui-otp-cells]"); got != "Recovery code" {
		t.Errorf("group named %q", got)
	}
	got := evalString(t, ctx, `(() => {
		const input=document.getElementById('otp'), cells=[...document.querySelectorAll('[data-hui-otp-cell]')];
		const fill = (type, value) => { input.value = value; input.dispatchEvent(new Event(type, {bubbles: true})); return cells.map(c => c.value).join(''); };
		const before = fill('input', '012-345'), after = fill('change', '789012');
		cells[2].dispatchEvent(new KeyboardEvent('keydown', {key: 'Delete', bubbles: true}));
		return [before, after, cells.map(c => c.value || '_').join(''), input.value].join('/');
	})()`)
	if got != "012345/789012/78_012/78012" {
		t.Fatalf("canonical input/change and cell deletion: %q", got)
	}
}

func TestE2E_OneTimeCodeAutofocusAfterArrival(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	code := func(id string) string {
		return string(OneTimeCode(OneTimeCodeProps{Name: "code", ID: id, Digits: 4, Autofocus: true}, nil))
	}
	ctx := behaviorPage(t, startBehaviorServer(t, `<button id="busy">Busy</button><main id="page" tabindex="-1"></main><div id="first">`+code("one")+`</div>`))
	mustPoll(t, ctx, `document.activeElement?.closest('#first') && document.activeElement.getAttribute('data-hui-otp-cell') === '0'`, "fresh page did not focus cell 0")
	for from, want := range map[string]string{"page": "0", "busy": "null"} {
		mustEval(t, ctx, `(() => {
			const page = document.getElementById('page');
			document.getElementById('`+from+`').focus();
			page.innerHTML = `+strconv.Quote(code("two"))+`;
			window.__gofastr._moduleScanners['headless-otp'](page);
			window.settled = false;
			requestAnimationFrame(() => requestAnimationFrame(() => { window.settled = true; }));
		})()`)
		if !pollTrue(ctx, `window.settled && String(document.activeElement.getAttribute('data-hui-otp-cell')) === '`+want+`'`) {
			t.Errorf("from %s the focus is not cell %s", from, want)
		}
	}
}

func validityPage(t *testing.T, body string) func(...chromedp.Action[chromedp.Void]) {
	t.Helper()
	ctx := openBehavior(t, body, ValidityBehaviorName)
	return func(a ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		chromedptest.MustDo(t, ctx, a...)
	}
}

func invalidOf(id string, out *string) chromedp.Action[chromedp.Void] {
	return chromedptest.EvalInto(`String(document.getElementById('`+id+`').getAttribute('aria-invalid'))`, out)
}

func waitFor(js string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		return chromedp.Do(ctx, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(2*time.Second)))
	})
}

func TestE2E_UserInvalidMirrorsToAriaInvalid(t *testing.T) {
	t.Parallel()
	run := validityPage(t, `<form id="f"><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" type="email" required></div><div data-hui-field=""><label for="city">City</label><input id="city" name="city"></div></form>`)
	var before, typing, left, fixed string
	run(invalidOf("email", &before), chromedp.Click(chromedp.ID(`email`)), chromedp.SendKeys(chromedp.ID(`email`), "nope"), invalidOf("email", &typing),
		chromedp.KeyEvent(kb.Tab), waitFor(`document.getElementById('email').getAttribute('aria-invalid') === 'true'`), invalidOf("email", &left),
		chromedp.Click(chromedp.ID(`email`)), chromedp.SendKeys(chromedp.ID(`email`), "@example.com"), waitFor(`document.getElementById('email').getAttribute('aria-invalid') !== 'true'`), invalidOf("email", &fixed))
	if before != "null" || typing != "null" {
		t.Errorf("aria-invalid ran ahead: on load %q, while typing %q", before, typing)
	}
	if left != "true" {
		t.Errorf("left invalid reads aria-invalid=%q, want true", left)
	}
	if fixed != "false" {
		t.Errorf("fixed while typing reads aria-invalid=%q, want false", fixed)
	}
}

func TestE2E_BlockedSubmitMarksRefusedControls(t *testing.T) {
	t.Parallel()
	run := validityPage(t, `<form id="f"><div data-hui-field=""><label for="name">Name</label><input id="name" name="name" required></div><div data-hui-field=""><label for="code">Code</label><input id="code" name="code" required></div><button id="go">Save</button></form>`)
	var scripted, name, code string
	run(chromedp.Evaluate[chromedp.Void](`document.getElementById('f').checkValidity()`), chromedp.Sleep(50*time.Millisecond), invalidOf("name", &scripted),
		chromedp.Click(chromedp.ID(`go`)), waitFor(`document.getElementById('code').getAttribute('aria-invalid') === 'true'`), invalidOf("name", &name), invalidOf("code", &code))
	if scripted != "null" {
		t.Errorf("scripted checkValidity marked untouched field: %q", scripted)
	}
	if name != "true" || code != "true" {
		t.Errorf("blocked submit marked name=%q code=%q, want both true", name, code)
	}
}

func TestE2E_ServerVerdictStandsOverNativeValid(t *testing.T) {
	t.Parallel()
	run := validityPage(t, `<form id="f"><div data-hui-field=""><label for="slug">Slug</label><input id="slug" name="slug" aria-invalid="true" aria-describedby="slug-error" value="taken"><p id="slug-error" data-hui-field-error="">Already in use.</p></div><div data-hui-field=""><label for="other">Other</label><input id="other" name="other"></div></form>`)
	var got string
	run(chromedp.Click(chromedp.ID(`slug`)), chromedp.SendKeys(chromedp.ID(`slug`), "-2"), chromedp.Click(chromedp.ID(`other`)), chromedp.Sleep(100*time.Millisecond), invalidOf("slug", &got))
	if got != "true" {
		t.Errorf("native valid overwrote server verdict: %q", got)
	}
}

func TestE2E_RadioGroupSharesOneVerdict(t *testing.T) {
	t.Parallel()
	run := validityPage(t, `<form id="f"><fieldset data-hui-field=""><legend>Plan</legend><label data-hui-choice=""><input type="radio" id="pa" name="plan" value="a" required> Alpha</label><label data-hui-choice=""><input type="radio" id="pb" name="plan" value="b"> Beta</label><label data-hui-choice=""><input type="radio" id="pc" name="plan" value="c"> Gamma</label></fieldset><button id="go">Save</button></form>`)
	var refused, picked string
	const all = `['pa','pb','pc'].map((id) => String(document.getElementById(id).getAttribute('aria-invalid'))).join(',')`
	run(chromedp.Click(chromedp.ID(`go`)), waitFor(all+` === 'true,true,true'`), chromedptest.EvalInto(all, &refused),
		chromedp.Click(chromedp.ID(`pb`)), waitFor(all+` === 'false,false,false'`), chromedptest.EvalInto(all, &picked))
	if refused != "true,true,true" || picked != "false,false,false" {
		t.Errorf("radio verdicts: refused=%s picked=%s", refused, picked)
	}
}

func TestE2E_ServerVerdictStandsWithoutAnID(t *testing.T) {
	t.Parallel()
	run := validityPage(t, `<form id="f"><div data-hui-field=""><label>Slug <input name="slug" aria-invalid="true" value="taken"></label><p data-hui-field-error="live">Already in use.</p></div><div data-hui-field=""><label for="other">Other</label><input id="other" name="other"></div></form>`)
	var got string
	run(chromedp.Click(chromedp.CSS(`[name=slug]`)), chromedp.SendKeys(chromedp.CSS(`[name=slug]`), "-2"), chromedp.Click(chromedp.ID(`other`)), chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(`String(document.querySelector('[name=slug]').getAttribute('aria-invalid'))`, &got))
	if got != "true" {
		t.Errorf("native valid overwrote server verdict on control without id: %q", got)
	}
}

func TestE2E_LiveValidationSummaryMirrorsClientPatternAndBlocksSubmit(t *testing.T) {
	t.Parallel()
	sum := ValidationSummary(ValidationSummaryProps{ID: "sum", Live: true}, nil)
	run := validityPage(t, `<form id="f">`+string(sum)+`<div data-hui-field=""><label for="slug">Workspace slug</label><input id="slug" name="slug" required pattern="[a-z0-9]+(?:-[a-z0-9]+)*" title="Lowercase letters and hyphens only"></div><div data-hui-field=""><label for="other">Other</label><input id="other" name="other"></div><button id="go" type="submit">Save</button></form><script>window.__subs = 0; document.getElementById('f').addEventListener('submit', (e) => { e.preventDefault(); window.__subs++; });</script>`)
	var initHidden, afterBlurText, focusedID string
	var subs int
	run(chromedptest.EvalInto(`String(document.getElementById('sum').hidden)`, &initHidden),
		chromedp.Click(chromedp.ID(`slug`)), chromedp.SendKeys(chromedp.ID(`slug`), "My Space!"), chromedp.Click(chromedp.ID(`other`)),
		waitFor(`!document.getElementById('sum').hidden && document.querySelector('#sum a[href="#slug"]') !== null`),
		chromedptest.EvalInto(`document.querySelector('#sum a[href="#slug"]').textContent`, &afterBlurText),
		chromedp.Click(chromedp.ID(`go`)), waitFor(`document.activeElement && document.activeElement.id === 'sum'`),
		chromedptest.EvalInto(`document.activeElement.id`, &focusedID), chromedptest.EvalInto(`window.__subs`, &subs),
		chromedp.Evaluate[chromedp.Void](`(() => { const el = document.getElementById('slug'); el.value = 'acme-prod'; el.dispatchEvent(new Event('input', {bubbles: true})); })()`),
		waitFor(`document.getElementById('sum').hidden`))
	if initHidden != "true" {
		t.Errorf("empty Live summary should start hidden, got %q", initHidden)
	}
	if afterBlurText != "Workspace slug: Lowercase letters and hyphens only" {
		t.Errorf("client pattern message = %q", afterBlurText)
	}
	if focusedID != "sum" || subs != 0 {
		t.Errorf("blocked submit: activeElement=%q subs=%d; want sum and 0", focusedID, subs)
	}
}

func TestTagInputCommaAndPaste(t *testing.T) {
	t.Parallel()
	body := TagInput(TagInputProps{Name: "tags", Label: "Tags"}, nil)
	ctx := behaviorPage(t, startBehaviorServer(t, "<form>"+string(body)+"</form>"))
	if !pollTrue(ctx, controlsLoadedExpr(CollectionsBehaviorName)) {
		t.Fatal("collections did not load")
	}
	chromedptest.MustDof(t, ctx, "typing a comma",
		chromedp.Evaluate[chromedp.Void](`document.addEventListener('submit', e => {e.preventDefault(); window.submitted = true})`),
		chromedp.SendKeys(`[data-hui-tag-input-field]`, "desktop,"))
	got := evalString(t, ctx, `(() => {
		if (window.submitted) return 'submitted';
		const field = document.querySelector('[data-hui-tag-input-field]');
		const send = (value, inputType, isComposing = false) => {
			field.value = value;
			field.dispatchEvent(new InputEvent('input', {bubbles: true, inputType, isComposing}));
		};
		field.dispatchEvent(new KeyboardEvent('keydown', {key: 'Unidentified', keyCode: 229, bubbles: true}));
		send('one,', 'insertText');
		send('a,b,a', 'insertFromPaste');
		send('日本,', 'insertCompositionText', true);
		if (field.value !== '日本,') return 'committed during composition';
		field.dispatchEvent(new CompositionEvent('compositionend', {bubbles: true}));
		if (field.value) return 'composition left a draft';

		// A paste before the module loaded left text but no input event to handle.
		field.value = 'early,late';
		field.blur();
		return new FormData(field.form).getAll('tags').join('|') + ';' + field.value;
	})()`)
	if got != "desktop|one|a|b|日本|early|late;" {
		t.Fatalf("committed tags and draft = %q", got)
	}
}

// A native maxlength on the draft would refuse the comma after a full tag
// and cut a pasted list, so the script holds each tag to the cap instead.
// The keys and the paste are real: setting value skips the native limit.
func TestTagInputCommaAtTheLengthCap(t *testing.T) {
	t.Parallel()
	body := TagInput(TagInputProps{Name: "tags", Label: "Tags", MaxLength: 3}, nil)
	ctx := behaviorPage(t, startBehaviorServer(t, "<form>"+string(body)+"</form>"))
	if !pollTrue(ctx, controlsLoadedExpr(CollectionsBehaviorName)) {
		t.Fatal("collections did not load")
	}
	const state = `(() => {
		const field = document.querySelector('[data-hui-tag-input-field]');
		return new FormData(field.form).getAll('tags').join('|') + ';' + field.value;
	})()`
	chromedptest.MustDof(t, ctx, "typing a full tag and a comma",
		chromedp.SendKeys(`[data-hui-tag-input-field]`, "abc,"))
	if got := evalString(t, ctx, state); got != "abc;" {
		t.Fatalf("after typing abc, tags and draft = %q, want abc;", got)
	}
	chromedptest.MustDof(t, ctx, "typing past the cap",
		chromedp.SendKeys(`[data-hui-tag-input-field]`, "wxyz"))
	if got := evalString(t, ctx, state); got != "abc;wxy" {
		t.Fatalf("after typing wxyz, tags and draft = %q, want abc;wxy", got)
	}
	evalString(t, ctx, `(() => {
		const field = document.querySelector('[data-hui-tag-input-field]');
		field.focus();
		field.select();
		document.execCommand('insertText', false, 'one,two,three');
		field.blur();
		return '';
	})()`)
	if got := evalString(t, ctx, state); got != "abc|one|two|thr;" {
		t.Fatalf("after pasting a list, tags and draft = %q, want abc|one|two|thr;", got)
	}
}
