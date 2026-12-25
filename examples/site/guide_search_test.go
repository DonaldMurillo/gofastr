package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
)

func TestSuggestionsPostCatalogRows(t *testing.T) {
	t.Parallel()
	site := newTestApp(t)
	for query, want := range map[string][]string{
		`{"q":"date picker"}`: {`href="/components/datepicker"`, `class="fui-global-search__option"`, `id="component-search-listbox-opt-0"`, `href="/components/searchresults?q=date+picker"`},
		`{"q":"zzzz"}`:        {"No components match", `aria-disabled="true"`},
		`{}`:                  {"View all matches (" + strconv.Itoa(len(catalogMatches(""))) + ")"},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, suggestionsPath, strings.NewReader(query))
		req.Header.Set("Content-Type", "application/json")
		site.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s: got %d", query, rec.Code)
		}
		for _, fragment := range want {
			if !strings.Contains(rec.Body.String(), fragment) {
				t.Errorf("POST %s: missing %q in %s", query, fragment, rec.Body.String())
			}
		}
	}
}

func TestSuggestionRequestValidation(t *testing.T) {
	t.Parallel()
	for payload, want := range map[string]int{
		`{"q":"date"}{}`: http.StatusBadRequest,
		`{"q":"` + strings.Repeat("a", 4096) + `"}`: http.StatusRequestEntityTooLarge,
	} {
		rec := httptest.NewRecorder()
		serveComponentSuggestions(rec, httptest.NewRequest(http.MethodPost, suggestionsPath, strings.NewReader(payload)))
		if rec.Code != want {
			t.Errorf("%d-byte payload: got %d, want %d", len(payload), rec.Code, want)
		}
	}
}

func TestCatalogResultsPageAndEmpty(t *testing.T) {
	t.Parallel()
	for query, want := range map[string][]string{
		"?q=date":          {"DatePicker", "DateField", "results for “date”"},
		"?q=zzzz":          {"No pages match “zzzz”"},
		"?page=2":          {`href="/components/` + componentGroups[0].Entries[6].Slug + `"`, `aria-current="page"`},
		"?q=search&page=9": {`href="/components/sortablelist"`},
	} {
		req := httptest.NewRequest(http.MethodGet, catalogSearchPath+query, nil)
		got := string(guideSearchResults(app.WithRequest(context.Background(), req)))
		for _, fragment := range want {
			if !strings.Contains(got, fragment) {
				t.Errorf("%s: missing %q", query, fragment)
			}
		}
	}
	req := httptest.NewRequest(http.MethodGet, catalogSearchPath+"?page=2", nil)
	if first := `href="/components/` + componentGroups[0].Entries[0].Slug + `"`; strings.Contains(string(guideSearchResults(app.WithRequest(context.Background(), req))), first) {
		t.Errorf("page 2 repeats page 1's %s", first)
	}
}

func TestHighlightMarksTheQuery(t *testing.T) {
	t.Parallel()
	segments := highlight("Pick a Date range", "date")
	if len(segments) != 3 || !segments[1].Hit || segments[1].Text != "Date" {
		t.Fatalf("highlight = %+v", segments)
	}
}

func TestSearchPaletteMountsAndLinksResolve(t *testing.T) {
	t.Parallel()
	site := newTestApp(t)
	mounted := false
	for _, route := range site.Router().Routes() {
		mounted = mounted || strings.Contains(route.Pattern, searchGuidePalette)
	}
	if !mounted {
		t.Fatal("search guide palette widget has no routes")
	}
	trigger := string(guideCommandPalette(context.Background()))
	for _, fragment := range []string{`data-cui-open="` + searchGuidePalette + `"`, `data-hui-shortcut-click="Mod+/"`, `href="` + catalogSearchPath + `"`} {
		if !strings.Contains(trigger, fragment) {
			t.Errorf("trigger missing %q", fragment)
		}
	}
	for _, command := range searchPalette().Commands {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, command.Href, nil)
		req.Host = "localhost:8083"
		site.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: got %d", command.Href, rec.Code)
		}
	}
}
