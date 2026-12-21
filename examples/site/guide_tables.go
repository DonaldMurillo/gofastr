package main

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

var invoiceSetupLink = ui.LinkConfig{Text: "Shared invoice data, formatting and filtering", Href: invoicePath + "#phone"}

var toolbarSetupLink = ui.LinkConfig{Text: "Shared toolbar and invoice results code", Href: filterToolbarPath + "#example"}

var tableGuides = map[string]componentGuide{
	"globalsearch": {
		Use:     "Keep search in sight when people use it throughout a task. For occasional jumps, use CommandPalette instead.",
		Notes:   "Share one GlobalSearchConfig between ui.GlobalSearch and cfg.Rows (or call ui.GlobalSearchRows with the same ID) so the input and listbox stay paired. NoScriptAction points to a GET results page.",
		Related: []string{"commandpalette", "searchresults", "combobox", "searchinput"},
		Examples: []componentExample{{ID: "example", Title: "Find a component", Description: "Type “date”, then use the arrow keys and Enter to open a match. Escape closes the list.",
			RenderCtx: guideGlobalSearch, Source: []string{"componentSearch", "guideGlobalSearch"},
			Setup: []string{"catalogSearchPath", "registerGuideSuggestions", "serveComponentSuggestions", "componentSuggestions", "componentEntry", "catalogMatch", "catalogMatches", "componentSearchTerm", "componentAliases", "matchesComponent"}}},
	},
	"commandpalette": {
		Use:     "Put frequent destinations behind one button and a keyboard shortcut. A short list of commands needs no search endpoint.",
		Notes:   "Mount the widget once at startup. Render its trigger with the same name and shortcut. FallbackHref gives readers without JavaScript a working destination. Assistant lets readers describe a page in plain words: a tool-calling model in a compute worker picks one of the Commands.",
		Related: []string{"globalsearch", "searchresults", "modal", "shortcuthint"},
		Examples: []componentExample{{ID: "example", Title: "Jump to a page", Description: "Open the palette or press Ctrl+/ (⌘/ on Mac). Type “filter” to narrow the list. Enter opens the page; Escape takes you back.",
			RenderCtx: guideCommandPalette, Source: []string{"guideCommandPalette", "searchPalette"}, Setup: []string{"catalogSearchPath", "registerGuidePalette"}}},
	},
	"searchresults": {
		Use:     "Give a search its own URL when people need to browse several matches or share a result page.",
		Notes:   "Action is the GET route. Supply only the current page of results, plus the total count and page size. The pager carries the query forward.",
		Related: []string{"globalsearch", "commandpalette", "pagination", "emptystate"},
		Examples: []componentExample{{ID: "example", Title: "Search the catalog", Description: "Search for “chart” and follow the next page. Try “zzz” for an empty result, then clear the field and submit again.",
			RenderCtx: guideSearchResults, Source: []string{"guideSearchResults"},
			Setup: []string{"catalogSearchPath", "componentEntry", "catalogMatch", "catalogMatches", "componentSearchTerm", "componentAliases", "matchesComponent", "catalogPage", "highlight"}}},
	},
	"filtertoolbar": {
		Wide:    true,
		Use:     "Let people search, narrow and sort a list in one form. Each combination has a URL they can share.",
		Notes:   "Use Action for the GET destination. Give each control a distinct name and read its value back from the query so the form always describes the visible rows.",
		Related: []string{"filterchipbar", "filterrows", "datatable", "columnpicker"},
		Examples: []componentExample{{ID: "example", Title: "Find overdue invoices", Description: "Search for “Studio”, select Overdue and sort by Highest amount. Apply the filters to see what Go received.",
			RenderCtx: guideFilterToolbar, Source: []string{"filterInvoiceToolbar"}, SetupLink: invoiceSetupLink,
			Setup: []string{"filterToolbarPath", "filterSorts", "guideFilterToolbar", "filterInvoiceResults", "filterSortLabel", "filterQueryValue", "filterInvoiceList"}}},
	},
	"filterchipbar": {
		Wide:    true,
		Use:     "Show what limits the current results and let people remove one filter without rebuilding the rest of the search.",
		Notes:   "Each dismiss link carries the remaining filters. With JavaScript, POST returns the updated toolbar, chips and rows together. The same URL works as a GET without JavaScript.",
		Related: []string{"filtertoolbar", "filterrows", "tag"},
		Examples: []componentExample{{ID: "example", Title: "Remove a filter", Description: "Dismiss Overdue to keep the sort order, then clear all filters. Reset restores the example.",
			RenderCtx: guideFilterChipBar, Source: []string{"guideFilterChipBar", "filterChipParts"}, SetupLink: toolbarSetupLink,
			Setup: []string{"filterToolbarPath", "filterChipResults", "filterInvoiceChips", "filterChipURL", "registerGuideFilters", "serveFilterChips"}}},
	},
	"filterrows": {
		Wide:    true,
		Use:     "Let someone combine conditions when a single status or search field is not enough.",
		Notes:   "Give the field, operator and value controls separate names. Read their repeated values in order. Validate each combination before using it to filter records.",
		Related: []string{"filtertoolbar", "filterchipbar", "datatable"},
		Examples: []componentExample{{ID: "example", Title: "Combine two conditions", Description: "These invoices are unpaid and over $500. Change 500 to 1500 and apply both conditions to narrow the list.",
			RenderCtx: guideFilterRows, Source: []string{"filterRowsControl"}, SetupLink: invoiceSetupLink,
			Setup: []string{"filterToolbarPath", "filterFields", "guideFilterRows", "filterCondition", "filterInvoiceConditions", "filterInvoiceMatch", "filterOptionText", "filterConditionTable", "filterInvoiceList"}}},
	},
	"datatable": {
		Use:     "Open an invoice by customer name, or select several rows to see their total.",
		Notes:   "On a phone, the customer and invoice number sit opposite the amount and payment status. Open the invoice for its due date. The Filters menu keeps sorting available when the column headings disappear.",
		Related: []string{"filtertoolbar", "pagination", "selection"},
		Examples: []componentExample{
			{Title: "Invoice list", Description: "Search invoices, sort a column or total the selected rows.", Demo: func() render.HTML { return invoiceTable(nil) }},
			{Title: "Basic table", Description: "Pair each heading with a field on the invoice.", Demo: func() render.HTML { return basicInvoices(invoices()[:3]) }},
			{Title: "Table states", Description: "Compare an empty result with a failed request.", Demo: invoiceStates},
		},
	},
	"pagination": {
		Wide:    true,
		Use:     "Split a long list into pages people can bookmark, revisit and share.",
		Notes:   "Page starts at 1. Clamp it to Pages after filtering, then slice the records. Put filters in Query rather than appending them to Path.",
		Related: []string{"datatable", "filtertoolbar", "searchresults"},
		Examples: []componentExample{{ID: "example", Title: "Page through invoices", Description: "Choose Paid and go to page 2. The filter stays in the URL. Switch back to All to start on page 1.",
			RenderCtx: guidePagination, Source: []string{"guidePagination"}, SetupLink: invoiceSetupLink,
			Setup: []string{"pagerPath", "pagerStatusLinks", "ledgerColumns"}}},
	},
	"selection": {
		Wide:    true,
		Use:     "Offer a bulk action only after someone selects a row. Keep the action within reach as they scroll.",
		Notes:   "Set Form and Name once on SelectionConfig, then build the header with SelectAll and each row with RowCheckbox (or Checkbox outside a table) so every checkbox submits with Bar. Set CustomBar with Floating to replace the built-in count and clear chrome with your own Bar, set SignalName to mirror the checked count to a client signal, or listen for the bubbling selection:change event (detail.count and detail.values) in a custom behavior.",
		Related: []string{"checkbox", "datatable", "form"},
		Examples: []componentExample{
			{ID: "example", Title: "Mark invoices paid", Description: "Select two invoices and choose Mark paid. Check the total, then restore the invoices to try again.",
				RenderCtx: guideSelection, Source: []string{"guideSelection"}, SetupLink: invoiceSetupLink,
				Setup: []string{"paidPath", "paidBar", "paidNumbers", "paidReceipt", "paidRestore", "ledgerColumns"}},
			{ID: "custom", Title: "Custom floating bar and live signal", Description: "Set CustomBar to compose your own floating pill and SignalName to keep other controls in sync without custom JavaScript.",
				Demo: customSelectionBar, Source: []string{"customSelectionBar"}},
			{ID: "avatars", Title: "Selectable custom visuals", Description: "Click avatars to select reviewers with sel.Item (backed by headless.SelectionItem). Real checkboxes stay in the DOM for keyboard Space, form submission, and reset.",
				Demo: avatarSelection, Source: []string{"avatarSelection"}},
		},
	},
	"columnpicker": {
		Wide:    true,
		Use:     "Let readers choose which details to show without changing the records in the table.",
		Notes:   "Give each choice a toggle link and optional move links. Keep the identifying column locked. Phone rows use named slots, so changing column order affects the desktop table, not the phone layout.",
		Related: []string{"datatable", "filtertoolbar", "selection"},
		Examples: []componentExample{{ID: "example", Title: "Choose invoice details", Description: "Open Columns, show Status and hide Due date. Reset columns to restore the starting view.",
			RenderCtx: guideColumnPicker, Source: []string{"guideColumnPicker", "columnMenu"}, SetupLink: invoiceSetupLink,
			Setup: []string{"columnsPath", "columnLabels", "shownColumns", "columnSwap", "columnsHref", "ledgerColumns"}}},
	},
	"sortablelist": {
		Wide:    true,
		Use:     "Reorder rows locally, save a draft with a form, or autosave each drop.",
		Notes:   "Set Name for a form or RPCPath for autosave, never both. A native form repeats Name once per key in display order. After ParseForm, read req.PostForm[\"priorities\"]. Reset restores the rendered order. Preview takes render.HTML, just like Content. Omit it to show Label while dragging. Keep previews visual: no controls or IDs. Reduced motion skips the slide on release. Linked lists share a Group and save mode. Use distinct names in one form or distinct Container values on an autosaving board.",
		Related: []string{"form", "datatable", "selection"},
		Examples: []componentExample{
			{ID: "example", Title: "Save release priorities", Description: "Drag a handle to preview a ticket. Make several moves, then save the order or reset to the last save. On a keyboard, use Space to grab or drop, ↑ or ↓ to move, and Escape to cancel.",
				RenderCtx: guidePriorities, Source: []string{"priorities", "priorityForm", "ticket"}, Setup: []string{"priorityItems", "guidePriorities", "savePriorities"}},
			{ID: "local", Title: "Reorder locally", Description: "Try a different meeting agenda. No request leaves the browser. Reload to start over.",
				Demo: localAgenda, Source: []string{"localAgenda"}},
			{ID: "board", Title: "Autosave each move", Description: "Grab a card and use ← or → to change columns. Each drop saves immediately. Move another card in a second tab first to see how a stale save refreshes the destination.",
				RenderCtx: kanbanDemo, Source: []string{"kanbanDemo"}},
		},
	},
}
