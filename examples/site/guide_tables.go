package main

import (
	"context"
	"net/url"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

var tableGuides = map[string]componentGuide{
	"globalsearch": {
		Use:     "Use GlobalSearch for an always-visible inline search field that queries a server endpoint as the reader types. Choose CommandPalette when search belongs behind a modal trigger and ⌘K shortcut instead of taking bar width.",
		Notes:   "Requires ID, Name, Label, RPCPath, SignalName, and a same-origin NoScriptAction GET destination. Input debounces at 200ms by default (DebounceMs) and POSTs to RPCPath, swapping the returned headless.ComboboxRows HTML into SignalName. Shortcut defaults to \"/\" (pass \" \" to disable it; ShowHint defaults to true while a shortcut is active) and Sticky pins the bar below a sticky header. Arrow keys move through suggestions, Enter opens or picks the active row, and Escape closes the list then clears the query.",
		Related: []string{"commandpalette", "searchinput", "searchresults", "combobox"},
		Examples: []componentExample{
			{
				Title:       "Inline search bar",
				Description: "Default / focus shortcut with chord hint, debounced RPC wiring, and /search as the no-script GET fallback.",
				Demo:        exampleGlobalSearchBar,
			},
			{
				Title:       "Without focus shortcut",
				Description: "Disable the / focus shortcut with Shortcut: \" \" and hide the keycap badge when placing a second search bar on a page.",
				Demo:        exampleGlobalSearchNoShortcut,
			},
		},
	},
	"commandpalette": {
		Use:     "Use CommandPalette for keyboard-first navigation and full-text site search inside a modal dialog. Mount the returned widget builder once at startup and render CommandPaletteTrigger in shared chrome; use GlobalSearch for a persistent inline field.",
		Notes:   "Requires FallbackHref (a real same-origin path for no-script navigation) and either Commands (client-filtered static list) or RPCPath (server search answering ui.PaletteResults HTML, debounced at 150ms). Set Search: true with Commands and SearchPage to layer battery/sitesearch full-text results after starter commands. Name defaults to \"command-palette\", Shortcut to \"Meta+K\", and Trigger to PaletteTriggerHidden; pass PaletteTriggerField for a visible search button that collapses to a 44px touch target on phones. Arrow keys navigate results, Enter opens the active item, and Escape closes the modal.",
		Related: []string{"globalsearch", "searchresults", "modal", "shortcuthint"},
		Examples: []componentExample{
			{
				Title:       "Visible field trigger",
				Description: "PaletteTriggerField renders a clickable, touch-friendly trigger with shortcut keycaps wired to the live site-command-palette modal.",
				Demo:        exampleCommandPaletteFieldTrigger,
			},
			{
				Title:       "Custom shortcut and prompt",
				Description: "Override Shortcut, TriggerText, and TriggerLabel for a task-specific jump prompt while keeping /search as FallbackHref.",
				Demo:        exampleCommandPaletteCustomShortcut,
			},
		},
	},
	"searchresults": {
		Use:     "Use SearchResults for a dedicated /search page that works as a plain GET form without JavaScript and pairs directly with battery/sitesearch.",
		Notes:   "Requires Action (the page's own GET path). ID defaults to \"search\". When Query is non-empty, a role=\"status\" line announces zero, singular, or plural match counts; empty Query hides the status line. Highlight matches with SearchSegment{Hit: true} (<mark>) and list heading deep links under Sections. Pagination renders automatically when PerPage > 0 and Total > PerPage, preserving ?q= across page links.",
		Related: []string{"searchinput", "globalsearch", "commandpalette", "pagination", "emptystate"},
		Examples: []componentExample{
			{
				Title:       "Empty query results",
				Description: "Zero matches announce the empty count in the status region while keeping the GET search input ready to revise.",
				Demo:        exampleSearchResultsEmpty,
			},
			{
				Title:       "Paginated results",
				Description: "Highlights matched runs with Hit: true and renders Pagination carrying ?q= when Total exceeds PerPage.",
				Demo:        exampleSearchResultsPaginated,
			},
		},
	},
	"filtertoolbar": {
		Use:     "Use FilterToolbar above a list or DataTable to submit search, facet filters, and sort order in one GET form so every filter lives in the URL.",
		Notes:   "Requires Action and at least one of Facets, Search, Sort, or Extra. Facets default to native <select> (FacetSelect) or render radio pills with Kind: FacetPills, prepending an \"All\" option unless one already has Value \"\". SortName defaults to \"sort\" and Label defaults to \"Filters\". Enable ClientNavigation for SPA GET navigation; leave it false when a kept layout depends on query params. Set Dropdown: true to move facets, sort, Extra, and Apply/Reset into a badged Filters panel, and pass non-form actions or ColumnPicker in Tools. Hidden fields cannot reuse a control's name.",
		Related: []string{"filterchipbar", "filterrows", "datatable", "columnpicker", "searchinput"},
		Examples: []componentExample{
			{
				Title:       "Search, facets, sort, and hidden state",
				Description: "Submits search text, select and pill facets, sort order, and hidden query state together on GET /components/filtertoolbar.",
				Demo:        exampleFilterToolbarQuery,
			},
			{
				Title:       "Compact dropdown mode with tools",
				Description: "Keeps the search input with a / focus shortcut on one row and folds facets, sort, and Apply/Reset into a badged Filters dropdown.",
				Demo:        exampleFilterToolbarDropdown,
			},
		},
	},
	"filterchipbar": {
		Use:     "Use FilterChipBar under a FilterToolbar to display active filters as removable chips alongside a Clear all control.",
		Notes:   "Each FilterChip requires Label and a same-origin DismissPath. With script, clicking a chip or Clear all POSTs to its path (sending optional DismissBody JSON) and swaps the returned HTML into RPCSignal (defaulting to SignalName, or \"filter-bar\"). Set SignalName to make the bar itself the data-cui-signal html region, or target an outer wrapper around the bar and table. Without script, dismiss and Clear all act as plain GET links. An empty Filters slice hides the bar via :empty and omits Clear all.",
		Related: []string{"filtertoolbar", "filterrows", "tag", "datatable"},
		Examples: []componentExample{
			{
				Title:       "Status tones and self-swapping signal",
				Description: "Sets SignalName so the bar itself receives the swapped HTML fragment and customizes ClearAllLabel.",
				Demo:        exampleFilterChipBarTones,
			},
			{
				Title:       "JSON dismiss payload without Clear all",
				Description: "Sends a static DismissBody payload on POST and omits ClearAllPath for a single-chip strip.",
				Demo:        exampleFilterChipBarJSONBody,
			},
		},
	},
	"filterrows": {
		Use:     "Use FilterRows when a list needs structured field, operator, and value conditions rather than fixed facets. Place it inside a GET form or pass it through FilterToolbarConfig.Extra.",
		Notes:   "Requires ID, FieldName, OpName, ValueName, Legend, and all three control labels (FieldLabel, OpLabel, ValueLabel); each control receives a numbered accessible label. FilterRows always appends one blank trailing row defaulted to Operators[0].Value so readers can add a condition without JavaScript. On the server, read r.URL.Query()[FieldName], [OpName], and [ValueName] by index and skip rows with an empty field or value. Below 420px container width, each row wraps its value input onto a full second line.",
		Related: []string{"filtertoolbar", "filterchipbar", "select", "formrepeater"},
		Examples: []componentExample{
			{
				Title:       "Two conditions in a GET form",
				Description: "Prefills two conditions plus the automatic blank row so submitting encodes repeated f, op, and v query parameters.",
				Demo:        exampleFilterRowsForm,
			},
			{
				Title:       "Inside FilterToolbar dropdown",
				Description: "Embeds FilterRows in FilterToolbarConfig.Extra with Applied: 1 so the Filters badge reflects active rule rows.",
				Demo:        exampleFilterRowsInToolbar,
			},
		},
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
		Use:     "Use Pagination below server-rendered lists or inside DataTableConfig.Pagination to walk pages through plain URL query links without JavaScript list math.",
		Notes:   "Page is 1-based and must fall within 1..Pages (Pages >= 1), or Pagination panics. PageParam defaults to \"p\" and Window defaults to 1 page on each side of the current page with ellipsis gaps. Carry active filters in Query rather than embedding them in Path (Path panics on ? or #). Disabled Previous/Next boundaries carry aria-disabled=\"true\" and tabindex=\"-1\". Set Island for in-place swaps inside an interactive.BindHTML region, and give multiple pagers on one page distinct AriaLabel values.",
		Related: []string{"datatable", "searchresults", "filtertoolbar"},
		Examples: []componentExample{
			{
				Title:       "Middle page preserving filters",
				Description: "Carries active status and sort query values on every link and expands Window to 2 pages around the current page.",
				Demo:        examplePaginationPreservingFilters,
			},
			{
				Title:       "Last page boundary",
				Description: "Disables Next with aria-disabled=\"true\" and tabindex=\"-1\" on the final page while keeping Previous active.",
				Demo:        examplePaginationLastPage,
			},
			{
				Title:       "Numbers only",
				Description: "OmitPrevNext removes Previous and Next for compact numbered strips.",
				Demo:        examplePaginationNumbersOnly,
			},
		},
	},
	"selection": {
		Use:     "Use Selection to reveal a bulk-action form only while one or more row checkboxes are checked, either inline above the rows or pinned as a floating bottom pill.",
		Notes:   "Requires both Bar and Body. Wire row checkboxes to Bar's form via ExtraAttrs: html.Attrs{\"form\": \"<form-id>\"} instead of nesting a form inside Body (inputs inside a nested form under Body are ignored by the :has() visibility rule). Inline mode requires zero JavaScript. Set Floating: true with Form to pin an inverse bottom bar showing a live checked count and a native type=\"reset\" clear button; add Copy (a same-origin CSV route) for a Copy CSV action. Pair with DataTable Column.SelectAll matching the row checkbox Name.",
		Related: []string{"datatable", "checkbox", "checkboxgroup", "form"},
		Examples: []componentExample{
			{
				Title:       "Floating bar with DataTable SelectAll",
				Description: "Combines Floating mode with a DataTable SelectAll header checkbox so checking rows reveals the sticky action pill and live count.",
				Demo:        exampleSelectionFloatingTable,
			},
			{
				Title:       "Inline bar with preselected rows",
				Description: "Pre-checking two rows reveals the zero-JS inline bulk bar with working submit and reset controls.",
				Demo:        exampleSelectionPreselected,
			},
		},
	},
	"columnpicker": {
		Use:     "Use ColumnPicker to toggle and reorder table columns through URL query links so column preferences stay bookmarkable and server-rendered.",
		Notes:   "Requires ID and Label. Each show/hide toggle and up/down control is a server-built link (ToggleHref, UpHref, DownHref); empty or unsafe hrefs render disabled with aria-disabled=\"true\". Locked: true keeps a required column visible without a toggle link. Both ResetHref and ResetLabel must be set to draw the Reset footer link. Because ColumnPicker renders links inside a ui.Dropdown without a <form>, it fits directly in FilterToolbarConfig.Tools.",
		Related: []string{"datatable", "filtertoolbar", "dropdown"},
		Examples: []componentExample{
			{
				Title:       "Columns menu with Reset and table",
				Description: "Pairs ColumnPicker (including both ResetHref and ResetLabel) beside the DataTable whose visible columns it controls.",
				Demo:        exampleColumnPickerWithTable,
			},
			{
				Title:       "Inside FilterToolbar tools",
				Description: "Places ColumnPicker inside FilterToolbarConfig.Tools so search and column choices share one row.",
				Demo:        exampleColumnPickerInToolbar,
			},
		},
	},
	"sortablelist": {
		Use:     "Use SortableList for drag-and-drop and keyboard-accessible reordering of a single list or linked multi-column kanban boards committed by server POST.",
		Notes:   "Requires Label and a unique Key and Label on every SortableItem; an empty Items slice remains a drop target. Keyboard contract: focus a row, press Space to grab, ArrowUp/ArrowDown to reorder, ArrowLeft/ArrowRight to cross columns sharing a Group, Space to drop, and Escape to cancel. Reordering POSTs form-encoded order, container, version, and moved fields to RPCPath and reverts automatically on non-2xx. For optimistic concurrency, set Version and ConflictRPC, call ui.RenewSortableVersion on 2xx and conflict responses, and answer ConflictRPC with ui.SortableListItems.",
		Related: []string{"datatable", "selection"},
		Examples: []componentExample{
			{
				Title:       "Single reorderable list",
				Description: "Standalone priority list with keyboard and drag reordering backed by a commit RPC.",
				Demo:        exampleSortableListSingle,
			},
			{
				Title:       "Custom row content",
				Description: "SortableItem.Content renders rich markup inside each row while Label remains the screen-reader drag name.",
				Demo:        exampleSortableListRichItems,
			},
		},
	},
}

func exampleGlobalSearchBar() render.HTML {
	return ui.GlobalSearch(ui.GlobalSearchConfig{
		ID:             "guide-global-search",
		Name:           "q",
		Label:          "Search docs and components",
		Placeholder:    "Search docs, components…",
		RPCPath:        "/__site/toggle/noop",
		SignalName:     "guide-global-search-results",
		NoScriptAction: "/search",
	})
}

func exampleGlobalSearchNoShortcut() render.HTML {
	showHint := false
	return ui.GlobalSearch(ui.GlobalSearchConfig{
		ID:             "guide-global-search-compact",
		Name:           "q",
		Label:          "Filter workspace",
		Placeholder:    "Filter workspace…",
		RPCPath:        "/__site/toggle/noop",
		SignalName:     "guide-global-search-compact-results",
		NoScriptAction: "/search",
		Shortcut:       " ",
		ShowHint:       &showHint,
		DebounceMs:     300,
	})
}

func exampleCommandPaletteFieldTrigger() render.HTML {
	return ui.CommandPaletteTrigger(context.Background(), ui.CommandPaletteConfig{
		Name:         "site-command-palette",
		Trigger:      ui.PaletteTriggerField,
		TriggerText:  "Search docs, components…",
		TriggerLabel: "Open site search palette",
		Shortcut:     "Mod+K",
		FallbackHref: "/search",
		Commands: []ui.PaletteCommand{
			{Label: "Get started", Href: "/get-started", Meta: "/get-started"},
			{Label: "Components", Href: "/components/", Meta: "/components/"},
			{Label: "All docs", Href: "/docs/", Meta: "/docs/"},
		},
	})
}

func exampleCommandPaletteCustomShortcut() render.HTML {
	return ui.CommandPaletteTrigger(context.Background(), ui.CommandPaletteConfig{
		Name:         "site-command-palette",
		Trigger:      ui.PaletteTriggerField,
		TriggerText:  "Jump to page…",
		TriggerLabel: "Open quick jump palette",
		Shortcut:     "Mod+P",
		FallbackHref: "/search",
		Commands: []ui.PaletteCommand{
			{Label: "Examples", Href: "/examples", Meta: "section"},
			{Label: "Plugins", Href: "/plugins", Meta: "section"},
		},
	})
}

func exampleSearchResultsEmpty() render.HTML {
	return ui.SearchResults(ui.SearchResultsConfig{
		Action: "/search",
		ID:     "guide-search-empty",
		Query:  "quantum-table",
		Total:  0,
	})
}

func exampleSearchResultsPaginated() render.HTML {
	return ui.SearchResults(ui.SearchResultsConfig{
		Action:  "/search",
		ID:      "guide-search-paged",
		Query:   "table",
		Total:   24,
		Page:    2,
		PerPage: 10,
		Results: []ui.SearchResult{
			{
				URL:   "/components/datatable",
				Title: "DataTable",
				Group: "Components",
				Excerpt: []ui.SearchSegment{
					{Text: "Sortable, paginated data "},
					{Text: "table", Hit: true},
					{Text: " with empty and responsive modes."},
				},
			},
			{
				URL:   "/components/pagination",
				Title: "Pagination",
				Group: "Components",
				Excerpt: []ui.SearchSegment{
					{Text: "Page controls that carry filter query params beside a "},
					{Text: "table", Hit: true},
					{Text: "."},
				},
			},
		},
	})
}

func exampleFilterToolbarQuery() render.HTML {
	return ui.FilterToolbar(ui.FilterToolbarConfig{
		ID:               "guide-filter-query",
		Action:           "/components/filtertoolbar",
		ClientNavigation: true,
		Label:            "Filter invoices",
		Search: &ui.FilterSearch{
			Name:        "q",
			Value:       "acme",
			Placeholder: "Search invoices…",
			Label:       "Search invoices",
		},
		Facets: []ui.Facet{
			{
				Name:     "status",
				Label:    "Status",
				Value:    "overdue",
				AllLabel: "Any status",
				Options: []ui.FacetOption{
					{Label: "Open", Value: "open"},
					{Label: "Paid", Value: "paid"},
					{Label: "Overdue", Value: "overdue"},
				},
			},
			{
				Name:  "tier",
				Label: "Tier",
				Kind:  ui.FacetPills,
				Value: "pro",
				Options: []ui.FacetOption{
					{Label: "Free", Value: "free"},
					{Label: "Pro", Value: "pro"},
				},
			},
		},
		Sort: []ui.SortOption{
			{Label: "Newest first", Value: "created_desc"},
			{Label: "Amount high to low", Value: "amount_desc"},
		},
		SortValue: "amount_desc",
		Hidden:    []ui.HiddenField{{Name: "view", Value: "table"}},
	})
}

func exampleFilterToolbarDropdown() render.HTML {
	return ui.FilterToolbar(ui.FilterToolbarConfig{
		ID:               "guide-filter-dropdown",
		Action:           "/components/filtertoolbar",
		ClientNavigation: true,
		Compact:          true,
		Dropdown:         true,
		Label:            "Compact issue filters",
		Search: &ui.FilterSearch{
			Name:        "q",
			Placeholder: "Filter issues…",
			Label:       "Filter issues",
			Shortcut:    "/",
		},
		Facets: []ui.Facet{
			{
				Name:  "priority",
				Label: "Priority",
				Value: "high",
				Options: []ui.FacetOption{
					{Label: "High", Value: "high"},
					{Label: "Normal", Value: "normal"},
				},
			},
		},
		Sort: []ui.SortOption{
			{Label: "Recently updated", Value: "updated_desc"},
			{Label: "Oldest first", Value: "created_asc"},
		},
		Tools: []render.HTML{
			ui.LinkButton(ui.LinkButtonConfig{
				Label:   "High priority only",
				Href:    "/components/filtertoolbar?priority=high",
				Variant: ui.ButtonSecondary,
			}),
		},
	})
}

func exampleFilterChipBarTones() render.HTML {
	return ui.FilterChipBar(ui.FilterChipBarConfig{
		ID:            "guide-filter-chips-tones",
		Label:         "Active issue filters",
		SignalName:    "guide-filter-chips-region",
		ClearAllPath:  "/__site/toggle/noop",
		ClearAllLabel: "Reset filters",
		Filters: []ui.FilterChip{
			{Label: "Status: Open", DismissPath: "/__site/toggle/noop", Variant: ui.StatusInfo},
			{Label: "Priority: Urgent", DismissPath: "/__site/toggle/noop", Variant: ui.StatusWarning},
			{Label: "SLA: Met", DismissPath: "/__site/toggle/noop", Variant: ui.StatusSuccess},
		},
	})
}

func exampleFilterChipBarJSONBody() render.HTML {
	return ui.FilterChipBar(ui.FilterChipBarConfig{
		ID:        "guide-filter-chips-body",
		Label:     "Pinned filter",
		RPCSignal: "guide-filter-chips-list",
		Filters: []ui.FilterChip{
			{
				Label:       "Owner: Ada",
				DismissPath: "/__site/toggle/noop",
				DismissBody: `{"drop":"owner"}`,
				Variant:     ui.StatusNeutral,
			},
		},
	})
}

func exampleFilterRowsForm() render.HTML {
	return ui.Form(ui.FormConfig{
		ID:         "guide-filter-rows-form",
		Action:     "/components/filterrows",
		Method:     "GET",
		HideSubmit: true,
	},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.FilterRows(ui.FilterRowsConfig{
				ID:         "guide-filter-rows",
				FieldName:  "f",
				OpName:     "op",
				ValueName:  "v",
				Legend:     "Match all conditions",
				FieldLabel: "Field",
				OpLabel:    "Operator",
				ValueLabel: "Value",
				Fields: []ui.SelectOption{
					{Value: "", Text: "Choose field…"},
					{Value: "status", Text: "Status"},
					{Value: "amount", Text: "Amount"},
					{Value: "customer", Text: "Customer"},
				},
				Operators: []ui.SelectOption{
					{Value: "eq", Text: "equals"},
					{Value: "gt", Text: "greater than"},
					{Value: "contains", Text: "contains"},
				},
				Rows: []ui.FilterRow{
					{Field: "status", Op: "eq", Value: "open"},
					{Field: "amount", Op: "gt", Value: "500"},
				},
			}),
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
				ui.Button(ui.ButtonConfig{Label: "Apply conditions", Type: "submit", Variant: ui.ButtonPrimary}),
				ui.LinkButton(ui.LinkButtonConfig{Label: "Reset", Href: "/components/filterrows", Variant: ui.ButtonGhost}),
			),
		),
	)
}

func exampleFilterRowsInToolbar() render.HTML {
	rows := ui.FilterRows(ui.FilterRowsConfig{
		ID:         "guide-filter-rows-toolbar",
		FieldName:  "field",
		OpName:     "op",
		ValueName:  "val",
		Legend:     "Advanced rules",
		FieldLabel: "Column",
		OpLabel:    "Comparison",
		ValueLabel: "Value",
		Fields: []ui.SelectOption{
			{Value: "", Text: "Any column"},
			{Value: "region", Text: "Region"},
			{Value: "plan", Text: "Plan"},
		},
		Operators: []ui.SelectOption{
			{Value: "eq", Text: "is"},
			{Value: "neq", Text: "is not"},
		},
		Rows: []ui.FilterRow{{Field: "region", Op: "eq", Value: "eu"}},
	})
	return ui.FilterToolbar(ui.FilterToolbarConfig{
		ID:               "guide-filter-rows-bar",
		Action:           "/components/filterrows",
		ClientNavigation: true,
		Dropdown:         true,
		Label:            "Rule filters",
		Search:           &ui.FilterSearch{Name: "q", Placeholder: "Search records…", Label: "Search records"},
		Extra:            []render.HTML{rows},
		Applied:          1,
	})
}

func examplePaginationPreservingFilters() render.HTML {
	return ui.Pagination(ui.PaginationConfig{
		ID:        "guide-pagination-filtered",
		Page:      5,
		Pages:     12,
		PageParam: "page",
		Window:    2,
		Query:     url.Values{"status": {"open"}, "sort": {"newest"}},
		AriaLabel: "Filtered invoice pages",
	})
}

func examplePaginationLastPage() render.HTML {
	return ui.Pagination(ui.PaginationConfig{
		ID:        "guide-pagination-last",
		Page:      8,
		Pages:     8,
		PageParam: "page",
		AriaLabel: "Last page example",
	})
}

func examplePaginationNumbersOnly() render.HTML {
	return ui.Pagination(ui.PaginationConfig{
		ID:           "guide-pagination-compact",
		Page:         3,
		Pages:        5,
		PageParam:    "page",
		OmitPrevNext: true,
		AriaLabel:    "Compact page strip",
	})
}

func exampleSelectionFloatingTable() render.HTML {
	type invoice struct{ id, number, customer, total string }
	invoices := []invoice{
		{"inv-201", "INV-201", "Northwind Freight", "$1,250.00"},
		{"inv-202", "INV-202", "Lumen Labs", "$890.00"},
		{"inv-203", "INV-203", "Cedar Studio", "$410.00"},
	}
	pick := func(row invoice) render.HTML {
		return ui.Checkbox(ui.ToggleConfig{
			Name:        "ids",
			ID:          "guide-sel-" + row.id,
			Value:       row.id,
			Label:       "Select " + row.number,
			LabelHidden: true,
			ExtraAttrs:  html.Attrs{"form": "guide-bulk-table-form"},
		})
	}
	return ui.Selection(ui.SelectionConfig{
		ID:       "guide-selection-table",
		Floating: true,
		Form:     "guide-bulk-table-form",
		Bar: ui.Form(ui.FormConfig{
			ID:         "guide-bulk-table-form",
			Action:     "/__gallery/demo-form?demo=selection",
			Method:     "POST",
			HideSubmit: true,
		}, ui.Button(ui.ButtonConfig{
			Label:   "Archive selected",
			Variant: ui.ButtonPrimary,
			Size:    ui.ButtonSizeSmall,
			Type:    "submit",
		})),
		Body: ui.DataTable(ui.DataTableConfig{
			ID:            "guide-selection-dt",
			Caption:       "Selectable invoices",
			CaptionHidden: true,
		}, invoices,
			ui.HTMLColumn(ui.Column{Header: "Select all invoices", SelectAll: "ids", Fit: true}, pick),
			ui.TextColumn(ui.Column{Header: "Invoice", RowHeader: true, Fit: true}, func(row invoice) string { return row.number }),
			ui.TextColumn(ui.Column{Header: "Customer"}, func(row invoice) string { return row.customer }),
			ui.TextColumn(ui.Column{Header: "Total", Align: "end", Fit: true}, func(row invoice) string { return row.total }),
		),
	})
}

func exampleSelectionPreselected() render.HTML {
	row := func(id, label string, checked bool) render.HTML {
		return ui.Checkbox(ui.ToggleConfig{
			Name:       "ids",
			ID:         "guide-inline-sel-" + id,
			Value:      id,
			Label:      label,
			Checked:    checked,
			ExtraAttrs: html.Attrs{"form": "guide-bulk-inline-form"},
		})
	}
	return ui.Selection(ui.SelectionConfig{
		ID: "guide-selection-inline",
		Bar: ui.Form(ui.FormConfig{
			ID:         "guide-bulk-inline-form",
			Action:     "/__gallery/demo-form?demo=selection",
			Method:     "POST",
			HideSubmit: true,
		}, ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
			ui.Button(ui.ButtonConfig{Label: "Mark reviewed", Variant: ui.ButtonPrimary, Size: ui.ButtonSizeSmall, Type: "submit"}),
			ui.Button(ui.ButtonConfig{Label: "Clear", Variant: ui.ButtonGhost, Size: ui.ButtonSizeSmall, Type: "reset"}),
		)),
		Body: ui.Stack(ui.StackConfig{Gap: ui.GapXS},
			row("t1", "CHK-101 · Reconcile March ledger", true),
			row("t2", "CHK-102 · Verify tax exemptions", true),
			row("t3", "CHK-103 · Export quarterly summary", false),
		),
	})
}

func exampleColumnPickerWithTable() render.HTML {
	type invoice struct{ number, customer, amount string }
	invoices := []invoice{
		{"INV-301", "Northwind Freight", "$3,200.00"},
		{"INV-302", "Lumen Labs", "$1,450.00"},
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter},
			html.Span(html.TextConfig{}, render.Text("Visible columns: Number, Customer, Amount")),
			ui.ColumnPicker(ui.ColumnPickerConfig{
				ID:         "guide-column-picker",
				Label:      "Columns",
				ResetHref:  "/components/columnpicker",
				ResetLabel: "Reset to defaults",
				Columns: []ui.ColumnChoice{
					{Label: "Number", Shown: true, Locked: true},
					{
						Label:      "Customer",
						Shown:      true,
						ToggleHref: "/components/columnpicker?cols=number,amount",
						DownHref:   "/components/columnpicker?cols=number,amount,customer",
					},
					{
						Label:      "Amount",
						Shown:      true,
						ToggleHref: "/components/columnpicker?cols=number,customer",
						UpHref:     "/components/columnpicker?cols=number,amount,customer",
					},
					{
						Label:      "Memo",
						ToggleHref: "/components/columnpicker?cols=number,customer,amount,memo",
					},
				},
			}),
		),
		ui.DataTable(ui.DataTableConfig{
			ID:            "guide-column-picker-table",
			Caption:       "Invoices by visible column",
			CaptionHidden: true,
		}, invoices,
			ui.TextColumn(ui.Column{Header: "Number", RowHeader: true, Fit: true}, func(row invoice) string { return row.number }),
			ui.TextColumn(ui.Column{Header: "Customer"}, func(row invoice) string { return row.customer }),
			ui.TextColumn(ui.Column{Header: "Amount", Align: "end", Fit: true}, func(row invoice) string { return row.amount }),
		),
	)
}

func exampleColumnPickerInToolbar() render.HTML {
	picker := ui.ColumnPicker(ui.ColumnPickerConfig{
		ID:         "guide-column-picker-tools",
		Label:      "Columns",
		ResetHref:  "/components/columnpicker",
		ResetLabel: "Reset",
		Columns: []ui.ColumnChoice{
			{Label: "Order", Shown: true, Locked: true},
			{Label: "Status", Shown: true, ToggleHref: "/components/columnpicker?cols=order,total", DownHref: "/components/columnpicker?cols=order,total,status"},
			{Label: "Total", Shown: true, ToggleHref: "/components/columnpicker?cols=order,status", UpHref: "/components/columnpicker?cols=order,total,status"},
		},
	})
	return ui.FilterToolbar(ui.FilterToolbarConfig{
		ID:               "guide-column-picker-toolbar",
		Action:           "/components/columnpicker",
		ClientNavigation: true,
		Label:            "Orders search and columns",
		Search:           &ui.FilterSearch{Name: "q", Placeholder: "Filter orders…", Label: "Filter orders"},
		Tools:            []render.HTML{picker},
	})
}

func exampleSortableListSingle() render.HTML {
	return ui.SortableList(ui.SortableListConfig{
		ID:      "guide-sortable-priorities",
		Label:   "Sprint priorities",
		RPCPath: "/__site/toggle/noop",
		Items: []ui.SortableItem{
			{Key: "guide-p1", Label: "Fix checkout retry backoff"},
			{Key: "guide-p2", Label: "Ship CSV invoice export"},
			{Key: "guide-p3", Label: "Add audit log retention policy"},
		},
	})
}

func exampleSortableListRichItems() render.HTML {
	return ui.SortableList(ui.SortableListConfig{
		ID:      "guide-sortable-rich",
		Label:   "Release checklist",
		RPCPath: "/__site/toggle/noop",
		Items: []ui.SortableItem{
			{
				Key:   "guide-r1",
				Label: "Run database migrations",
				Content: ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter},
					render.Text("Run database migrations"),
					ui.StatusPill(ui.StatusPillConfig{Label: "Required", Tone: ui.StatusPillAccent, Dot: true}),
				),
			},
			{
				Key:   "guide-r2",
				Label: "Warm search index",
				Content: ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter},
					render.Text("Warm search index"),
					ui.StatusPill(ui.StatusPillConfig{Label: "Automated", Dot: true}),
				),
			},
			{
				Key:   "guide-r3",
				Label: "Publish release notes",
				Content: ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter},
					render.Text("Publish release notes"),
					ui.StatusPill(ui.StatusPillConfig{Label: "Manual", Dot: true}),
				),
			},
		},
	})
}
