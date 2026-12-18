//go:build chromium

package interactive

import (
	"net/http"
	"strconv"
	"testing"
)

// An item set Active by hand on a link urlsafe refuses (/a\b) renders
// without an href, so the mark is dropped and the matcher picks /a/b,
// as the sweep does. Before the fix the hand-set mark skipped the
// matcher: the server lit the href-less link and hydration lit /a/b
// beside it.
func TestSectionMenuRefusedHrefIgnoresActive(t *testing.T) {
	menu := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{Label: "Pages", Items: []SectionItem{
			{Label: "Backslash", Href: `/a\b`, Active: true}, {Label: "Slash", Href: "/a/b"},
		}}}}
	})
	runSectionMenuCases(t, []sectionMenuCase{
		{"hand-set mark on a refused href", menu + "/a/b", []string{"Slash"}, []string{"Slash"}},
	})
}

// Both sides read an href as the URL parser does, its ends trimmed of
// spaces first: " /orders" links /orders, "/search?q=hi " links
// /search?q=hi, and " #sec" is a fragment, current nowhere. Before the
// fix the server kept the spaces (no mark on /orders or the search) and
// the sweep lit " #sec" on every page.
func TestSectionMenuTrimsHrefEnds(t *testing.T) {
	menu := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{Label: "Pages", Items: []SectionItem{
			{Label: "Section", Href: " #sec"},
			{Label: "Orders", Href: " /orders"},
			{Label: "Hi", Href: "/search?q=hi "},
			{Label: "Tea", Href: "/search?q=tea"},
		}}}}
	})
	runSectionMenuCases(t, []sectionMenuCase{
		{"leading space", menu + "/orders", []string{"Orders"}, []string{"Orders"}},
		{"trailing space in the query", menu + "/search?q=hi", []string{"Hi"}, []string{"Hi"}},
	})
}

// An item set Active by hand whose href names no page, a fragment once
// its ends are trimmed (" #sec") or blank ("   "), is not marked, as
// the sweep skips it: /orders alone is current. Before the fix the
// hand-set mark checked only that urlsafe accepts the href, so the
// server lit " #sec" and hydration lit /orders beside it.
func TestSectionMenuActiveNeedsAPageLink(t *testing.T) {
	for _, href := range []string{" #sec", "   "} {
		menu := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
			return SectionMenuConfig{CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{Label: "Pages", Items: []SectionItem{
				{Label: "Section", Href: href, Active: true}, {Label: "Orders", Href: "/orders"},
			}}}}
		})
		runSectionMenuCases(t, []sectionMenuCase{
			{"hand-set mark on " + strconv.Quote(href), menu + "/orders", []string{"Orders"}, []string{"Orders"}},
		})
	}
}
