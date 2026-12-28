package main

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

var invoiceSetupLink = ui.LinkConfig{Text: "Shared invoice data, formatting and filtering", Href: invoicePath + "#phone"}

var toolbarSetupLink = ui.LinkConfig{Text: "Shared toolbar and invoice results code", Href: filterToolbarPath + "#example"}

var tableGuides = map[string]componentGuide{
	"globalsearch": cg(
		"Keep search in sight when people use it throughout a task. For occasional jumps, use CommandPalette instead.",
		"Share one GlobalSearchConfig between ui.GlobalSearch and cfg.Rows (or call ui.GlobalSearchRows with the same ID) so the input and listbox stay paired. NoScriptAction points to a GET results page.",
		"", "commandpalette searchresults combobox searchinput",
		exCtx("example", "Find a component", "Type “date”, then use the arrow keys and Enter to open a match. Escape closes the list.", guideGlobalSearch, "componentSearch", "guideGlobalSearch").withSetup("catalogSearchPath", "registerGuideSuggestions", "serveComponentSuggestions", "componentSuggestions", "componentEntry", "catalogMatch", "catalogMatches", "componentSearchTerm", "componentAliases", "matchesComponent"),
	),
	"commandpalette": cg(
		"Put frequent destinations behind one button and a keyboard shortcut. A short list of commands needs no search endpoint.",
		"Mount the widget once at startup. Render its trigger with the same name and shortcut. FallbackHref gives readers without JavaScript a working destination.",
		"", "globalsearch searchresults modal shortcuthint",
		exCtx("example", "Jump to a page", "Open the palette or press Ctrl+/ (⌘/ on Mac). Type “filter” to narrow the list. Enter opens the page; Escape takes you back.", guideCommandPalette, "guideCommandPalette", "searchPalette").withSetup("catalogSearchPath", "registerGuidePalette"),
	),
	"searchresults": cg(
		"Give a search its own URL when people need to browse several matches or share a result page.",
		"Action is the GET route. Supply only the current page of results, plus the total count and page size. The pager carries the query forward.",
		"", "globalsearch commandpalette pagination emptystate",
		exCtx("example", "Search the catalog", "Search for “chart” and follow the next page. Try “zzz” for an empty result, then clear the field and submit again.", guideSearchResults, "guideSearchResults").withSetup("catalogSearchPath", "componentEntry", "catalogMatch", "catalogMatches", "componentSearchTerm", "componentAliases", "matchesComponent", "catalogPage", "highlight"),
	),
	"filtertoolbar": cg(
		"Let people search, narrow and sort a list in one form. Each combination has a URL they can share.",
		"Use Action for the GET destination. Give each control a distinct name and read its value back from the query so the form always describes the visible rows.",
		"", "filterchipbar filterrows datatable columnpicker",
		exCtx("example", "Find overdue invoices", "Search for “Studio”, select Overdue and sort by Highest amount. Apply the filters to see what Go received.", guideFilterToolbar, "filterInvoiceToolbar").withSetup("filterToolbarPath", "filterSorts", "guideFilterToolbar", "filterInvoiceResults", "filterSortLabel", "filterQueryValue", "filterInvoiceList").withSetupLink(invoiceSetupLink),
	).wide(),
	"filterchipbar": cg(
		"Show what limits the current results and let people remove one filter without rebuilding the rest of the search.",
		"Each dismiss link carries the remaining filters. With JavaScript, POST returns the updated toolbar, chips and rows together. The same URL works as a GET without JavaScript.",
		"", "filtertoolbar filterrows tag",
		exCtx("example", "Remove a filter", "Dismiss Overdue to keep the sort order, then clear all filters. Reset restores the example.", guideFilterChipBar, "guideFilterChipBar", "filterChipParts").withSetup("filterToolbarPath", "filterChipResults", "filterInvoiceChips", "filterChipURL", "registerGuideFilters", "serveFilterChips").withSetupLink(toolbarSetupLink),
	).wide(),
	"filterrows": cg(
		"Let someone combine conditions when a single status or search field is not enough.",
		"Give the field, operator and value controls separate names. Read their repeated values in order. Validate each combination before using it to filter records.",
		"", "filtertoolbar filterchipbar datatable",
		exCtx("example", "Combine two conditions", "These invoices are unpaid and over $500. Change 500 to 1500 and apply both conditions to narrow the list.", guideFilterRows, "filterRowsControl").withSetup("filterToolbarPath", "filterFields", "guideFilterRows", "filterCondition", "filterInvoiceConditions", "filterInvoiceMatch", "filterOptionText", "filterConditionTable", "filterInvoiceList").withSetupLink(invoiceSetupLink),
	).wide(),
	"datatable": cg(
		"Open an invoice by customer name, or select several rows to see their total.",
		"On a phone, the customer and invoice number sit opposite the amount and payment status. Open the invoice for its due date. The Filters menu keeps sorting available when the column headings disappear.",
		"", "filtertoolbar pagination selection",
		ex("", "Invoice list", "Search invoices, sort a column or total the selected rows.", func() render.HTML { return invoiceTable(nil) }),
		ex("", "Basic table", "Pair each heading with a field on the invoice.", func() render.HTML { return basicInvoices(invoices()[:3]) }),
		ex("", "Table states", "Compare an empty result with a failed request.", invoiceStates),
	),
	"pagination": cg(
		"Split a long list into pages people can bookmark, revisit and share.",
		"Page starts at 1. Clamp it to Pages after filtering, then slice the records. Put filters in Query rather than appending them to Path.",
		"", "datatable filtertoolbar searchresults",
		exCtx("example", "Page through invoices", "Choose Paid and go to page 2. The filter stays in the URL. Switch back to All to start on page 1.", guidePagination, "guidePagination").withSetup("pagerPath", "pagerStatusLinks", "ledgerColumns").withSetupLink(invoiceSetupLink),
	).wide(),
	"selection": cg(
		"Offer a bulk action only after someone selects a row. Keep the action within reach as they scroll.",
		"Set Form and Name once on SelectionConfig, then build the header with SelectAll and each row with RowCheckbox (or Checkbox outside a table) so every checkbox submits with Bar. Set CustomBar with Floating to replace the built-in count and clear chrome with your own Bar, set SignalName to mirror the checked count to a client signal, or listen for the bubbling selection:change event (detail.count and detail.values) in a custom behavior.",
		"", "checkbox datatable form",
		exCtx("example", "Mark invoices paid", "Select two invoices and choose Mark paid. Check the total, then restore the invoices to try again.", guideSelection, "guideSelection").withSetup("paidPath", "paidBar", "paidNumbers", "paidReceipt", "paidRestore", "ledgerColumns").withSetupLink(invoiceSetupLink),
		ex("custom", "Custom floating bar and live signal", "Set CustomBar to compose your own floating pill and SignalName to keep other controls in sync without custom JavaScript.", customSelectionBar, "customSelectionBar"),
		ex("avatars", "Selectable custom visuals", "Click avatars to select reviewers with sel.Item (backed by headless.SelectionItem). Real checkboxes stay in the DOM for keyboard Space, form submission, and reset.", avatarSelection, "avatarSelection"),
	).wide(),
	"columnpicker": cg(
		"Let readers choose which details to show without changing the records in the table.",
		"Give each choice a toggle link and optional move links. Keep the identifying column locked. Phone rows use named slots, so changing column order affects the desktop table, not the phone layout.",
		"", "datatable filtertoolbar selection",
		exCtx("example", "Choose invoice details", "Open Columns, show Status and hide Due date. Reset columns to restore the starting view.", guideColumnPicker, "guideColumnPicker", "columnMenu").withSetup("columnsPath", "columnLabels", "shownColumns", "columnSwap", "columnsHref", "ledgerColumns").withSetupLink(invoiceSetupLink),
	).wide(),
	"sortablelist": cg(
		"Reorder rows locally, save a draft with a form, or autosave each drop.",
		"Set Name for a form or RPCPath for autosave, never both. A native form repeats Name once per key in display order. After ParseForm, read req.PostForm[\"priorities\"]. Reset restores the rendered order. Preview takes render.HTML, just like Content. Omit it to show Label while dragging. Keep previews visual: no controls or IDs. Reduced motion skips the slide on release. Linked lists share a Group and save mode. Use distinct names in one form or distinct Container values on an autosaving board.",
		"", "form datatable selection",
		exCtx("example", "Save release priorities", "Drag a handle to preview a ticket. Make several moves, then save the order or reset to the last save. On a keyboard, use Space to grab or drop, ↑ or ↓ to move, and Escape to cancel.", guidePriorities, "priorities", "priorityForm", "ticket").withSetup("priorityItems", "guidePriorities", "savePriorities"),
		ex("local", "Reorder locally", "Try a different meeting agenda. No request leaves the browser. Reload to start over.", localAgenda, "localAgenda"),
		exCtx("board", "Autosave each move", "Grab a card and use ← or → to change columns. Each drop saves immediately. Move another card in a second tab first to see how a stale save refreshes the destination.", kanbanDemo, "kanbanDemo"),
	).wide(),
}
