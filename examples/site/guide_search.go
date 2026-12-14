package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

const (
	catalogSearchPath  = "/components/searchresults"
	suggestionsPath    = "/__site/components/suggest"
	componentSearchID  = "component-search"
	catalogPerPage     = 6
	suggestionsShown   = 5
	searchGuidePalette = "search-guide-palette"
)

func guideGlobalSearch(ctx context.Context) render.HTML {
	return ui.GlobalSearch(ui.GlobalSearchConfig{
		ID: componentSearchID, Name: "q", Label: "Search components",
		Placeholder: "Try date or table",
		RPCPath:     suggestionsPath, SignalName: "component-suggestions",
		NoScriptAction: catalogSearchPath, Ctx: ctx,
	})
}

func guideCommandPalette(ctx context.Context) render.HTML {
	return ui.CommandPaletteTrigger(ctx, searchPalette())
}

func guideSearchResults(ctx context.Context) render.HTML {
	query := app.QueryFromContext(ctx)
	search := strings.TrimSpace(query.Get("q"))
	page, _ := strconv.Atoi(query.Get("page"))
	matches := catalogMatches(search)
	return ui.SearchResults(ui.SearchResultsConfig{
		Action: catalogSearchPath, ID: "catalog-search", Query: search, Ctx: ctx,
		Results: catalogPage(matches, search, page), Total: len(matches),
		Page: page, PerPage: catalogPerPage,
	})
}

func registerGuidePalette(site *framework.App) {
	_, palette := ui.CommandPalette(searchPalette())
	widget.MountBuilder(site.Router(), palette)
}

func registerGuideSuggestions(site *framework.App) {
	site.Router().Post(suggestionsPath, http.HandlerFunc(serveComponentSuggestions))
}

func searchPalette() ui.CommandPaletteConfig {
	return ui.CommandPaletteConfig{
		Name:         searchGuidePalette,
		Trigger:      ui.PaletteTriggerField,
		TriggerText:  "Jump to a search component",
		TriggerLabel: "Open the search components palette",
		Placeholder:  "Filter search components…",
		Shortcut:     "Mod+/",
		FallbackHref: catalogSearchPath,
		Commands: []ui.PaletteCommand{
			{Label: "GlobalSearch", Href: "/components/globalsearch", Meta: "Suggestions as you type"},
			{Label: "CommandPalette", Href: "/components/commandpalette", Meta: "Keyboard jump list"},
			{Label: "SearchResults", Href: catalogSearchPath, Meta: "Browse matching pages"},
			{Label: "FilterToolbar", Href: "/components/filtertoolbar", Meta: "Filters kept in the URL"},
			{Label: "Site search guide", Href: "/docs/site-search", Meta: "battery/sitesearch"},
		},
	}
}

func serveComponentSuggestions(writer http.ResponseWriter, req *http.Request) {
	var body struct {
		Query string `json:"q"`
	}
	if err := handler.DecodeStrict(http.MaxBytesReader(writer, req.Body, 4<<10), &body); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(writer, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(writer, "invalid JSON body", http.StatusBadRequest)
		return
	}
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(writer, string(componentSuggestions(body.Query)))
}

func componentSuggestions(search string) render.HTML {
	search = strings.TrimSpace(search)
	matches := catalogMatches(search)
	options := []headless.ComboboxOption{{Label: "No components match", Disabled: true}}
	if len(matches) > 0 {
		options = options[:0]
		for _, match := range matches[:min(suggestionsShown, len(matches))] {
			options = append(options, headless.ComboboxOption{Label: match.entry.Name, Href: "/components/" + match.entry.Slug})
		}
		options = append(options, headless.ComboboxOption{
			Label: "View all matches (" + strconv.Itoa(len(matches)) + ")",
			Href:  catalogSearchPath + "?" + url.Values{"q": {search}}.Encode(),
		})
	}
	return headless.ComboboxRows(componentSearchID+"-listbox", options, headless.Classes{
		headless.PartComboboxOption: "fui-global-search__option",
		headless.PartText:           "fui-global-search__option-label",
	})
}

type catalogMatch struct {
	entry componentEntry
	group string
}

func catalogMatches(search string) []catalogMatch {
	term := componentSearchTerm(search)
	var matches []catalogMatch
	for _, group := range componentGroups {
		for _, entry := range group.Entries {
			if matchesComponent(entry, group.Name, term) {
				matches = append(matches, catalogMatch{entry: entry, group: group.Name})
			}
		}
	}
	return matches
}

func catalogPage(matches []catalogMatch, search string, page int) []ui.SearchResult {
	pages := max(1, (len(matches)+catalogPerPage-1)/catalogPerPage)
	start := (min(max(page, 1), pages) - 1) * catalogPerPage
	var results []ui.SearchResult
	for _, match := range matches[start:min(start+catalogPerPage, len(matches))] {
		results = append(results, ui.SearchResult{
			URL: "/components/" + match.entry.Slug, Title: match.entry.Name, Group: match.group,
			Excerpt: highlight(match.entry.Desc, search),
		})
	}
	return results
}

func highlight(text, search string) []ui.SearchSegment {
	lower, needle := strings.ToLower(text), strings.ToLower(search)
	at := strings.Index(lower, needle)
	if needle == "" || at < 0 || len(lower) != len(text) || len(needle) != len(search) {
		return []ui.SearchSegment{{Text: text}}
	}
	end := at + len(needle)
	return []ui.SearchSegment{{Text: text[:at]}, {Text: text[at:end], Hit: true}, {Text: text[end:]}}
}
