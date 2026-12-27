package sitesearch

import (
	"bytes"
	"compress/gzip"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

func noErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func must[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func assert(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func expect(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf(format, args...)
	}
}

func extract(t *testing.T, url, doc string) Page {
	t.Helper()
	p, ok, err := Extract(url, strings.NewReader(doc))
	assert(t, err == nil && ok, "Extract(%s) = ok %v, err %v", url, ok, err)
	return p
}

const formsDoc = `<!doctype html><html><head><title>Forms · site</title></head><body>
<header><nav><a href="/">Home</a> Navigation chrome</nav></header>
<main>
  <nav aria-label="Docs">Sidebar links widget</nav>
  <article>
    <h1>Forms <a href="#forms" aria-hidden="true">#</a></h1>
    <p>Build a form from a <code>FormField</code> list.</p>
    <h2 id="validation">Validation</h2>
    <p>Errors render beside each field.</p>
    <div data-search-ignore><p>Live demo output ignoreme</p></div>
    <h3 id="server-errors">Server errors</h3>
    <p>The server returns a field map.</p>
    <dialog><h2>Confirm</h2><p>dialogtext</p></dialog>
    <div hidden>hiddentext</div>
  </article>
</main>
<footer>Footer colophon</footer>
</body></html>`

func corpus() []Page {
	return []Page{
		{URL: "/a", Title: "Tables", Sections: []Section{{Text: "Render rows. Palette mentioned once."}}},
		{URL: "/b", Title: "Command palette", Sections: []Section{{Text: "Open it with a shortcut."}}},
		{URL: "/c", Title: "Overlays", Sections: []Section{
			{Text: "Dialogs and sheets."},
			{ID: "palette", Heading: "Palette overlay", Text: "The overlay a palette opens, quokka."},
		}},
	}
}

func urls(rs []Result) string {
	u := make([]string, len(rs))
	for i, r := range rs {
		u[i] = r.URL
	}
	return strings.Join(u, " ")
}

func marked(segs []Segment) string {
	var b strings.Builder
	for _, s := range segs {
		if s.Hit {
			b.WriteString("[" + s.Text + "]")
		} else {
			b.WriteString(s.Text)
		}
	}
	return b.String()
}

func TestExtractSkipsChrome(t *testing.T) {
	p := extract(t, "/docs/forms", formsDoc)
	expect(t, p.Title == "Forms", "Title = %q", p.Title)
	want := []Section{
		{Text: "Build a form from a FormField list."},
		{ID: "validation", Heading: "Validation", Text: "Errors render beside each field."},
		{ID: "server-errors", Heading: "Server errors", Text: "The server returns a field map."},
	}
	assert(t, slices.Equal(p.Sections, want), "Sections = %+v, want %+v", p.Sections, want)
}

func TestExtractNoindex(t *testing.T) {
	_, ok, _ := Extract("/x", strings.NewReader(`<html><head><meta name="robots" content="NOINDEX, follow"></head><body><main><h1>X</h1></main></body></html>`))
	expect(t, !ok, "noindex page was indexed")
}

func TestExtractRobotsNoneDrops(t *testing.T) {
	for content, indexed := range map[string]bool{
		"none": false, "NONE": false, "nofollow, none": false, "noindex": false,
		"all": true, "nofollow": true, "max-snippet:-1": true, "index, nofollow": true,
	} {
		_, ok, _ := Extract("/x", strings.NewReader(`<html><head><meta name="robots" content="`+content+`"></head><body><main><h1>X</h1></main></body></html>`))
		expect(t, ok == indexed, "robots %q: indexed=%v want %v", content, ok, indexed)
	}
}

func TestExtractIgnoredNoindexKeepsPage(t *testing.T) {
	doc := `<html><body><main><h1>Robots</h1><pre data-search-ignore><meta name="robots" content="noindex"></pre></main></body></html>`
	for name, fn := range map[string]func(string, io.Reader) (Page, bool, error){"Extract": Extract, "hosted": extractHosted} {
		_, ok, _ := fn("/x", strings.NewReader(doc))
		expect(t, ok, "%s dropped page", name)
	}
}

func TestExtractSkipsHiddenMain(t *testing.T) {
	for _, hidden := range []string{
		`<div hidden><main>secretword</main></div>`, `<div data-search-ignore><main>secretword</main></div>`,
		`<section aria-hidden="true"><main>secretword</main></section>`, `<main hidden>secretword</main>`,
	} {
		p := extract(t, "/x", `<html><body>`+hidden+`<main>publicword</main></body></html>`)
		var text strings.Builder
		for _, s := range p.Sections {
			text.WriteString(s.Text + " ")
		}
		expect(t, !strings.Contains(text.String(), "secretword") && strings.Contains(text.String(), "publicword"), "%s: indexed %q", hidden, text.String())
	}
}

func TestExtractTitleFallback(t *testing.T) {
	expect(t, extract(t, "/x", `<html><head><title>Only title</title></head><body><main><p>body</p></main></body></html>`).Title == "Only title", "title fallback")
}

func TestExtractSeparatesBlocks(t *testing.T) {
	for _, tag := range []string{"address", "fieldset", "form", "legend", "caption", "hgroup", "main", "header", "menu"} {
		t.Run(tag, func(t *testing.T) {
			content := fmt.Sprintf("<%[1]s>support@example.com</%[1]s><%[1]s>sales@example.com</%[1]s>", tag)
			if tag == "caption" {
				content = "<table>" + content + "</table>"
			}
			page := extract(t, "/contacts", "<main>"+content+"</main>")
			assert(t, len(page.Sections) == 1 && page.Sections[0].Text == "support@example.com sales@example.com", "block = %+v", page.Sections)
			expect(t, len(Build([]Page{page}).Search("sales", 10)) == 1, "sales not found")
		})
	}
}

func TestExtractKeepsInlineWord(t *testing.T) {
	page := extract(t, "/inline", "<main>inter<span>oper</span><em>ability</em></main>")
	assert(t, len(page.Sections) == 1 && page.Sections[0].Text == "interoperability", "inline = %+v", page.Sections)
}

func TestIndexTermsSplitCamelCase(t *testing.T) {
	expect(t, strings.Join(indexTerms("CommandPalette"), ",") == "commandpalette,command,palette", "CommandPalette")
	expect(t, strings.Join(indexTerms("HTMLParser2"), ",") == "htmlparser2,html,parser", "HTMLParser2")
}

func TestSearchRanksTitleOverHeadingOverBody(t *testing.T) {
	expect(t, urls(Build(corpus()).Search("palette", 10)) == "/b /c /a", "palette ranking")
}

func TestSearchAndsTerms(t *testing.T) {
	idx := Build(corpus())
	expect(t, urls(idx.Search("palette overlay", 10)) == "/c", "palette overlay")
	expect(t, idx.Search("palette zebra", 10) == nil, "unmatched term")
}

func TestSearchPrefixesTerms(t *testing.T) {
	idx := Build(corpus())
	expect(t, urls(idx.Search("pal", 10)) == "/b /c /a", "pal")
	expect(t, idx.Search("p", 10) == nil, "one-rune query")
}

func TestSearchDeepLinksSections(t *testing.T) {
	idx := Build(corpus())
	rs := idx.Search("overlay", 10)
	assert(t, len(rs) == 1 && len(rs[0].Sections) == 1 && rs[0].Sections[0].ID == "palette", "overlay = %+v", rs)
	rs = idx.Search("quokka", 10)
	assert(t, len(rs) == 1 && len(rs[0].Sections) == 1 && rs[0].Excerpt == nil, "quokka = %+v", rs)
}

func TestExcerptMarksHits(t *testing.T) {
	got := marked(excerpt(strings.TrimSpace(strings.Repeat("lead word ", 10)+"the palette opens "+strings.Repeat("tail word ", 30)), []string{"pal"}))
	expect(t, strings.HasPrefix(got, "…") && strings.HasSuffix(got, "…") && strings.Contains(got, "the [palette] opens") &&
		!strings.Contains(got, "…ead") && !strings.Contains(got, "wor…"), "excerpt = %q", got)
}

func TestSearchMatchesSingularOfPlural(t *testing.T) {
	idx := Build([]Page{{URL: "/form", Title: "Form module", Sections: []Section{{}}}, {URL: "/class", Title: "Class names", Sections: []Section{{}}}})
	expect(t, urls(idx.Search("forms", 5)) == "/form", "forms")
	expect(t, idx.Search("classs", 5) == nil, "double-s")
}

func TestSearchLinksOnlyHeadingsWithIDs(t *testing.T) {
	rs := Build([]Page{{URL: "/p", Title: "Page", Sections: []Section{{}, {Heading: "Unlinked zebra"}, {ID: "linked", Heading: "Linked zebra"}}}}).Search("zebra", 5)
	expect(t, len(rs) == 1 && len(rs[0].Sections) == 1 && rs[0].Sections[0].ID == "linked", "zebra = %+v", rs)
}

func TestBuildDropsDuplicatePages(t *testing.T) {
	same := []Section{{Text: "identical text"}}
	expect(t, Build([]Page{{URL: "/a", Title: "Twin", Sections: same}, {URL: "/b", Title: "Twin", Sections: same}, {URL: "/a", Title: "Other", Sections: []Section{{Text: "other"}}}}).Len() == 1, "dup pages")
}

func TestSearchTitleNamesTheAnswer(t *testing.T) {
	many := strings.Repeat("Every table has rows. ", 5)
	idx := Build([]Page{
		{URL: "/migrations", Title: "Migrations", Sections: []Section{{Text: many}, {ID: "t", Heading: "Table changes", Text: many}}},
		{URL: "/toc", Title: "TableOfContents", Sections: []Section{{Text: "A table of contents. " + many}}},
		{URL: "/datatable", Title: "DataTable", Sections: []Section{{Text: "Rows and columns."}}},
	})
	expect(t, urls(idx.Search("table", 3)) == "/datatable /toc /migrations", "table")
	expect(t, urls(idx.Search("data table", 3)) == "/datatable", "data table")
}

func TestSearchTitlePrefixEarnsLess(t *testing.T) {
	idx := Build([]Page{{URL: "/builder", Title: "formbuilder", Sections: []Section{{}}}, {URL: "/form", Title: "Form module", Sections: []Section{{}}}})
	expect(t, urls(idx.Search("form", 2)) == "/form /builder", "form")
}

func TestExcerptOpensOnWholeWord(t *testing.T) {
	got := marked(excerpt("Install github.com/DonaldMurillo/gofastr-plugins/formbuilder today. "+strings.Repeat("Filler words here. ", 10)+"A form collects fields.", []string{"form"}))
	expect(t, strings.HasPrefix(got, "…") && !strings.Contains(got, "ithub") && strings.Contains(got, "A [form] collects"), "excerpt = %q", got)
	got2 := marked(excerpt(strings.Repeat("lead ", 12)+"https://example.com/really/long/path/to/formbuilder now", []string{"formbuilder"}))
	expect(t, strings.HasPrefix(got2, "…[formbuilder]"), "excerpt2 = %q", got2)
}

func TestExcerptMarksSingularOfPlural(t *testing.T) {
	expect(t, marked(excerpt("Build a form.", []string{"forms"})) == "Build a [form].", "plural excerpt")
}

func TestSearchMatchesGerund(t *testing.T) {
	idx := Build([]Page{
		{URL: "/picker", Title: "ThemePicker", Sections: []Section{{Text: "Pick a theme. theme theme."}}},
		{URL: "/theming", Title: "Theming", Sections: []Section{{Text: "Tokens drive caching and colors."}}},
	})
	expect(t, urls(idx.Search("theme", 2)) == "/theming /picker", "theme")
	expect(t, urls(idx.Search("cache", 2)) == "/theming", "cache")
	expect(t, marked(excerpt("Tokens drive caching.", []string{"cache"})) == "Tokens drive [caching].", "caching excerpt")
}

func TestSearchCamelTitleNamedWhole(t *testing.T) {
	res := Build([]Page{{URL: "/plural", Title: "Datatables", Sections: []Section{{}}}, {URL: "/datatable", Title: "DataTable", Sections: []Section{{}}}}).Search("datatable", 2)
	assert(t, urls(res) == "/datatable /plural" && res[0].Score >= titleBonus, "datatable: %s %d", urls(res), res[0].Score)
}

func TestSearchTitleWordRepeatsOnce(t *testing.T) {
	res := Build([]Page{{URL: "/form", Title: "Form, form", Sections: []Section{{}}}}).Search("form", 1)
	expect(t, len(res) == 1 && res[0].Score >= titleBonus, "form: %+v", res)
}

func TestSearchTitleTermTakesWidestSpan(t *testing.T) {
	res := Build([]Page{{URL: "/t", Title: "DataTable MyDatatable", Sections: []Section{{}}}}).Search("datatable", 1)
	expect(t, len(res) == 1 && res[0].Score >= titleBonus/2, "datatable: %+v", res)
}

func TestSearchTermsShareTitleWordOnce(t *testing.T) {
	idx := Build([]Page{{URL: "/formatter", Title: "Formatter", Sections: []Section{{}}}, {URL: "/options", Title: "Form Format Options", Sections: []Section{{}}}})
	expect(t, urls(idx.Search("form format", 2)) == "/options /formatter", "form format")
}

func TestExcerptAnchorIgnoresTermOrder(t *testing.T) {
	text := "formbuilder " + strings.Repeat("filler ", 40) + "forms."
	for _, terms := range [][]string{{"form", "forms"}, {"forms", "form"}} {
		expect(t, strings.Contains(marked(excerpt(text, terms)), "[forms]"), "terms %q", terms)
	}
}

func assertSearchPageWindow(t *testing.T, idx *Index, all []Result, offset, limit, want int) {
	t.Helper()
	got, total := idx.SearchPage("walrus", offset, limit)
	if total != len(all) || len(got) != want {
		t.Errorf("offset %d limit %d: %d of %d, want %d of %d", offset, limit, len(got), total, want, len(all))
		return
	}
	for i, r := range got {
		expect(t, r.URL == all[max(offset, 0)+i].URL, "offset %d[%d] = %s", offset, i, r.URL)
	}
}

func TestSearchPageOffsetsAndCounts(t *testing.T) {
	pages := make([]Page, 7)
	for i := range pages {
		pages[i] = Page{URL: "/p/" + string(rune('a'+i)), Title: "Walrus " + string(rune('a'+i)), Sections: []Section{{Text: strings.Repeat("walrus ", i+1)}}}
	}
	idx := Build(pages)
	all := idx.Search("walrus", 10)
	assert(t, len(all) == 7, "want 7 results")
	for _, c := range []struct{ offset, limit, want int }{{0, 3, 3}, {3, 3, 3}, {6, 3, 1}, {7, 3, 0}, {100, 3, 0}, {-2, 3, 3}, {2, math.MaxInt, 5}} {
		assertSearchPageWindow(t, idx, all, c.offset, c.limit, c.want)
	}
	_, total := idx.SearchPage("zzz", 0, 3)
	expect(t, total == 0, "no match counted %d", total)
}

func TestCappedTextEndsOnWord(t *testing.T) {
	kept := Build([]Page{{URL: "/w", Title: "W", Sections: []Section{{Text: strings.Repeat("walrus ", 400)}}}}).pages[0].Sections[0].Text
	expect(t, strings.HasSuffix(kept, "walrus…") && utf8.RuneCountInString(kept) <= excerptRunes, "kept len=%d", utf8.RuneCountInString(kept))
	expect(t, capRunes("short text", 20) == "short text" && capRunes(strings.Repeat("x", 30), 20) == strings.Repeat("x", 19)+"…", "capRunes")
}

func TestBuildDropsOffSiteURLs(t *testing.T) {
	var pages []Page
	for _, u := range []string{"javascript:alert(1)", "//evil.example/x", "https://evil.example/x", `/\evil.example`, "docs/forms", "/\t/evil.example", "/\n/evil.example", "/\r/evil.example", "/x\x00", "/x\x7f", "/ok"} {
		pages = append(pages, Page{URL: u, Title: "Walrus " + u, Sections: []Section{{Text: "walrus " + u}}})
	}
	idx := Build(pages)
	rs := idx.Search("walrus", 10)
	assert(t, idx.Len() == 1 && len(rs) == 1 && rs[0].URL == "/ok", "len=%d results=%+v", idx.Len(), rs)
}

func TestBuildIndexesTitleOnlyPage(t *testing.T) {
	rs := Build([]Page{{URL: "/a", Title: "Zanzibar"}}).Search("zanzibar", 10)
	assert(t, len(rs) == 1 && rs[0].URL == "/a", "results = %+v", rs)
}

func TestEmptyStaticIndexWritesArrayOfKeys(t *testing.T) {
	files := must(Build(nil).Files())(t)
	assert(t, bytes.Contains(files["manifest.json"], []byte(`"keys":[]`)), "manifest = %s", files["manifest.json"])
}

func TestOneIdentifierContributesEachTermOnce(t *testing.T) {
	scores := map[string]int{}
	addField(scores, "TreeTree", weightBody)
	assert(t, scores["tree"] == weightBody, "score = %d", scores["tree"])
}

func TestMixedCapitalizationTitleRetainsCamelPart(t *testing.T) {
	spans, _ := titleSlots("Formfield FormField")
	assert(t, spans["field"] != ([2]int{}), "title slots = %v", spans)
}

func TestZeroLimitSearchPageReportsTotal(t *testing.T) {
	page, total := Build([]Page{{URL: "/walrus", Title: "Walrus"}}).SearchPage("walrus", 0, 0)
	assert(t, len(page) == 0 && total == 1, "%d of %d", len(page), total)
}

func TestHeadingLineBreakSeparatesWords(t *testing.T) {
	assert(t, extract(t, "/palette", "<main><h1>Command<br>Palette</h1></main>").Title == "Command Palette", "br title")
}

func TestExtractTemplateDoesNotSetPageRobotsPolicy(t *testing.T) {
	_, ok, err := Extract("/docs", strings.NewReader(`<template><meta name="robots" content="noindex"></template><main><h1>Docs</h1></main>`))
	assert(t, err == nil && ok, "Extract ok=%t err=%v", ok, err)
}

func TestBuildDeduplicatesImplicitEmptyLead(t *testing.T) {
	assert(t, Build([]Page{{URL: "/one", Title: "Title"}, {URL: "/two", Title: "Title", Sections: []Section{{}}}}).Len() == 1, "want len 1")
}

func TestRepeatedBodyTermIsCapped(t *testing.T) {
	idx := Build([]Page{
		{URL: "/a", Title: "Alpha", Sections: []Section{{Text: strings.Repeat("cache ", 10)}}},
		{URL: "/h", Title: "Hotel", Sections: []Section{{}, {ID: "c", Heading: "cache", Text: "x"}}},
	})
	assert(t, urls(idx.Search("cache", 10)) == "/h /a", "cache ranking")
}

func loadDocsVocab(tb testing.TB) ([]string, []int, int) {
	tb.Helper()
	paths := must(filepath.Glob("../../framework/docs/content/*.md"))(tb)
	assert(tb, len(paths) > 0, "no docs corpus")
	freq := map[string]int{}
	for _, p := range paths {
		for _, w := range strings.FieldsFunc(strings.ToLower(string(must(os.ReadFile(p))(tb))), func(r rune) bool { return r < 'a' || r > 'z' }) {
			if len(w) >= minTermRunes {
				freq[w]++
			}
		}
	}
	vocab := slices.Sorted(maps.Keys(freq))
	slices.SortStableFunc(vocab, func(a, b string) int { return freq[b] - freq[a] })
	cum, total := make([]int, len(vocab)), 0
	for i, w := range vocab {
		total += freq[w]
		cum[i] = total
	}
	return vocab, cum, total
}

//gofastr:test-reads framework/docs/content/
func bigCorpus(tb testing.TB, n int) []Page {
	tb.Helper()
	vocab, cum, total := loadDocsVocab(tb)
	rng := rand.New(rand.NewPCG(1, 2))
	words := func(k int) string {
		out := make([]string, k)
		for i := range out {
			idx, _ := slices.BinarySearch(cum, 1+rng.IntN(total))
			out[i] = vocab[idx]
		}
		return strings.Join(out, " ")
	}
	pages := make([]Page, n)
	for i := range pages {
		a, b := vocab[50+rng.IntN(3000)], vocab[50+rng.IntN(3000)]
		secs := make([]Section, 6)
		for j := range secs {
			secs[j] = Section{Text: words(130)}
			if j > 0 {
				secs[j].ID, secs[j].Heading = fmt.Sprintf("s%d", j), words(3)
			}
		}
		pages[i] = Page{URL: fmt.Sprintf("/p/%d", i), Title: strings.ToUpper(a[:1]) + a[1:] + strings.ToUpper(b[:1]) + b[1:], Sections: secs}
	}
	return pages
}

func gzLen(b []byte) int {
	var buf bytes.Buffer
	w, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	_, _ = w.Write(b)
	_ = w.Close()
	return buf.Len()
}

func gzSizes(files map[string][]byte) map[string]int {
	names := slices.Collect(maps.Keys(files))
	sizes := make([]int, len(names))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := int(next.Add(1) - 1); i < len(names); i = int(next.Add(1) - 1) {
				sizes[i] = gzLen(files[names[i]])
			}
		})
	}
	wg.Wait()
	out := make(map[string]int, len(names))
	for i, n := range names {
		out[n] = sizes[i]
	}
	return out
}

func fetched(t *testing.T, idx *Index, files map[string][]byte, q string) []string {
	t.Helper()
	var m manifest
	noErr(t, json.Unmarshal(files["manifest.json"], &m))
	out := []string{"manifest.json"}
	for _, term := range queryTerms(q) {
		out = append(out, shardsFor(m, term)...)
	}
	pageOf := make(map[string]int, len(idx.pages))
	for i, p := range idx.pages {
		pageOf[p.URL] = i
	}
	for _, r := range idx.Search(q, defaultLimit) {
		out = append(out, pageFile(m, pageOf[r.URL]))
	}
	seen, uniq := map[string]bool{}, []string{}
	for _, f := range out {
		if !seen[f] {
			seen[f] = true
			uniq = append(uniq, f)
		}
	}
	return uniq
}

func maxShardGz(gz map[string]int) (int, string) {
	biggest, name := 0, ""
	for f, n := range gz {
		if strings.HasPrefix(f, "t-") && n > biggest {
			biggest, name = n, f
		}
	}
	return biggest, name
}

func TestExportStaysSmall(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a 10,000-page index")
	}
	idx := Build(bigCorpus(t, 10000))
	files := must(idx.Files())(t)
	const manifestBudget, shardBudget, queryBudget = 30 << 10, 50 << 10, 150 << 10
	gz := gzSizes(files)
	expect(t, gz["manifest.json"] <= manifestBudget, "manifest: %d B gz", gz["manifest.json"])
	biggest, name := maxShardGz(gz)
	t.Logf("%d files; largest shard %s %d B gz; manifest %d B gz", len(files), name, biggest, gz["manifest.json"])
	expect(t, biggest <= shardBudget, "largest shard %s: %d B gz", name, biggest)
	for _, q := range []string{"form", "pro", "con", "re", "co", "st", "pa", "valid", "migration", "the", "session token"} {
		total := 0
		for _, f := range fetched(t, idx, files, q) {
			total += gz[f]
		}
		t.Logf("%q downloads %d B gz", q, total)
		expect(t, total <= queryBudget, "%q downloads %d B gz", q, total)
	}
}

func BenchmarkBuild(b *testing.B) {
	pages := bigCorpus(b, 10000)
	b.ResetTimer()
	for b.Loop() {
		Build(pages)
	}
}

func BenchmarkSearch(b *testing.B) {
	idx := Build(bigCorpus(b, 10000))
	for _, q := range []string{"co", "pro", "form", "session token"} {
		b.Run(q, func(b *testing.B) {
			for b.Loop() {
				idx.Search(q, defaultLimit)
			}
		})
	}
}

func shardsFor(m manifest, term string) []string {
	from := term
	if st := stem(term); st != "" {
		from = st
	}
	var out []string
	for _, k := range m.Keys {
		if strings.HasPrefix(from, k) || prefixes(term) && strings.HasPrefix(k, from) {
			out = append(out, "t-"+hex.EncodeToString([]byte(k))+"-"+m.Hash+".json")
		}
	}
	if g := gerund(term); g != "" {
		for _, k := range m.Keys {
			if strings.HasPrefix(g, k) && !strings.HasPrefix(from, k) && !strings.HasPrefix(k, from) {
				out = append(out, "t-"+hex.EncodeToString([]byte(k))+"-"+m.Hash+".json")
			}
		}
	}
	return out
}

func pageFile(m manifest, page int) string { return "p" + strconv.Itoa(page) + "-" + m.Hash + ".json" }
