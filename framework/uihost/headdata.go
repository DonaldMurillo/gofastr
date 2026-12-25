package uihost

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	xhtml "golang.org/x/net/html"
)

func jsonScript(id string, buf []byte) string {
	if len(buf) == 0 {
		return ""
	}
	return `<script type="application/json" id="` + id + `">` + escapeJSONForScript(buf) + `</script>`
}

func catalogJSONScript(ds *UIHost) string {
	ds.catalogCacheOnce.Do(func() { ds.catalogCache = catalogJSONScriptFor(ds, ds.activeTheme(), "") })
	return ds.catalogCache
}

func catalogJSONScriptFor(ds *UIHost, theme style.Theme, variantKey string) string {
	return jsonScript("gofastr-catalog", catalogJSON(ds, theme, variantKey))
}

func catalogJSON(ds *UIHost, theme style.Theme, variantKey string) []byte {
	registry.Freeze()
	all := registry.All()
	if len(all) == 0 {
		return nil
	}
	suffix := ""
	if variantKey != "" {
		suffix = "?t=" + url.QueryEscape(variantKey)
	}
	th := style.ThemeHash(theme)
	cat := make(map[string]map[string]any, len(all))
	listed := make(map[string]bool, len(all))
	for _, e := range all {
		listed[e.Name] = true
		cat[e.Name] = map[string]any{
			"stylePath": "/__gofastr/comp/" + e.Name + ".css" + suffix,
			"version":   e.VersionForHash(theme, th),
			"loadMode":  loadModeString(e.Load),
		}
	}
	ds.catalogListed.Store(&listed)
	ds.catalogMarshalCount.Add(1)
	buf, err := json.Marshal(cat)
	if err != nil {
		return nil
	}
	return buf
}

func signalsJSONScript(seed map[string]any) string {
	if len(seed) == 0 {
		return ""
	}
	buf, err := json.Marshal(seed)
	if err != nil {
		return ""
	}
	return jsonScript("gofastr-signals", buf)
}

func signalPageNamesScript(seed map[string]any) string {
	var names []string
	for _, k := range slices.Sorted(maps.Keys(seed)) {
		if store.ScopeOf(k) != store.ScopeGlobal {
			names = append(names, k)
		}
	}
	if len(names) == 0 {
		return ""
	}
	buf, err := json.Marshal(names)
	if err != nil {
		return ""
	}
	return jsonScript("gofastr-signals-page", buf)
}

func runtimeStringsScript(ctx context.Context) string {
	return jsonScript("gofastr-strings", runtime.StringsJSON(ctx))
}

func headDataBlock(ctx context.Context, fragments ...string) string {
	seed := store.SeedForFragments(ctx, fragments...)
	block := signalsJSONScript(seed)
	if names := signalPageNamesScript(seed); names != "" {
		block += "\n" + names
	}
	if strs := runtimeStringsScript(ctx); strs != "" {
		if block != "" {
			block += "\n"
		}
		block += strs
	}
	return block
}

func injectHeadData(ctx context.Context, page string) string {
	block := headDataBlock(ctx, page)
	if block == "" {
		return page
	}
	if i := strings.LastIndex(page, "</head>"); i >= 0 {
		return page[:i] + block + "\n" + page[i:]
	}
	return page
}

func partialSeedIsland(ctx context.Context, html string) string {
	return partialSeedIslandDelta(ctx, html, nil)
}

func partialSeedIslandDelta(ctx context.Context, html string, sent map[string]string) string {
	page, global := store.SeedSplit(ctx, html)
	if sent != nil {
		pruneSentSeed(page, "p:", sent)
		pruneSentSeed(global, "g:", sent)
	}
	if len(page) == 0 && len(global) == 0 {
		return ""
	}
	buf, err := json.Marshal(map[string]map[string]any{"p": page, "g": global})
	if err != nil {
		return ""
	}
	return jsonScript("gofastr-signals-partial", buf)
}

func pruneSentSeed(m map[string]any, prefix string, sent map[string]string) {
	for k, v := range m {
		j, err := json.Marshal(v)
		if err != nil {
			continue
		}
		key := prefix + k
		if prev, ok := sent[key]; ok && prev == string(j) {
			delete(m, k)
			continue
		}
		sent[key] = string(j)
	}
}

func runtimeModuleManifestScript() string { return widget.RuntimeModuleManifestScript() }

func mergeNeededModules(pageHTML, extraHTML string) []string {
	mods := runtime.NeededModules(pageHTML)
	if extraHTML == "" {
		return mods
	}
	extra := runtime.NeededModules(extraHTML)
	if len(extra) == 0 {
		return mods
	}
	for _, m := range extra {
		if !slices.Contains(mods, m) {
			mods = append(mods, m)
		}
	}
	slices.Sort(mods)
	return mods
}

func runtimeModulePreloadLinksExtra(pageHTML, extraHTML string, skip ...string) string {
	mods := mergeNeededModules(pageHTML, extraHTML)
	if len(mods) == 0 {
		return ""
	}
	var b strings.Builder
	for _, name := range mods {
		if slices.Contains(skip, name) {
			continue
		}
		href := "/__gofastr/runtime/" + name + ".js"
		if hash := widget.RuntimeModuleHash(name); hash != "" {
			href += "?v=" + hash
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(`<link rel="preload" as="script" fetchpriority="low" href="` + href + `">`)
	}
	return b.String()
}

func escapeJSONForScript(buf []byte) string { return strings.ReplaceAll(string(buf), "</", `<\/`) }

var validNameRe = regexp.MustCompile(`^[a-zA-Z0-9_:.-]+$`)

var scriptTagRe = regexp.MustCompile(`(?is)<scrip` + `t\b[^>]*?(/>|>.*?</scrip` + `t\s*>)`)

var dangerousHeadTagsRe = regexp.MustCompile(
	`(?is)<(iframe|object|style|svg|math|audio|video|form|button|picture|marquee|portal|template|noscript|foreignObject|details|summary)\b[^>]*?(/>|>(.*?</\s*\w+\s*>)?)`,
)

var voidHeadTagsRe = regexp.MustCompile(
	`(?is)<(base|embed|img|source)\b[^>]*?/?>`,
)

// A browser starts a new attribute after whitespace, a slash or the
// quote that closes the previous value. A leading space or slash goes
// with the match; a closing quote is kept, so the value before it stays
// closed.
var eventHandlerAttrRe = regexp.MustCompile(`(?is)(?:[\s/]|(["']))on[a-z]+\s*=\s*("[^"]*"|'[^']*'|[^\s/>]+)`)

var autofocusAttrRe = regexp.MustCompile(`(?is)(?:[\s/]|(["']))autofocus(\s*=\s*("[^"]*"|'[^']*'|[^\s/>]+))?`)

var metaRefreshRe = regexp.MustCompile(`(?is)<meta\b[^>]*http-equiv\s*=\s*["']?\s*refresh\s*["']?[^>]*>`)

var linkTagRe = regexp.MustCompile(`(?is)<link\b[^>]*?/?>`)

func stripInlineScripts(s string) string {
	if s == "" {
		return s
	}
	for range headScrubMaxPasses {
		next := stripInlineScriptsOnce(s)
		if next == s {
			return s
		}
		s = next
	}
	headScrubCapWarnOnce.Do(func() {
		slog.Default().Warn("uihost: caller-supplied head HTML still changed after the scrub's pass cap; dropping it",
			"passes", headScrubMaxPasses,
			"fix", "remove the nested script, handler or refresh markup from WithHeadHTML / SEOScreen.HeadHTML")
	})
	return ""
}

const headScrubMaxPasses = 8

var headScrubCapWarnOnce sync.Once

func stripInlineScriptsOnce(s string) string {
	out := scriptTagRe.ReplaceAllString(s, "")
	out = dangerousHeadTagsRe.ReplaceAllString(out, "")
	out = voidHeadTagsRe.ReplaceAllString(out, "")
	out = metaRefreshRe.ReplaceAllString(out, "")
	out = eventHandlerAttrRe.ReplaceAllString(out, "$1")
	out = autofocusAttrRe.ReplaceAllString(out, "$1")
	out = linkTagRe.ReplaceAllStringFunc(out, func(tag string) string {
		if isSafeLinkTag(tag) {
			return tag
		}
		return ""
	})
	return out
}

// isSafeLinkTag reads the tag's real attributes with the HTML tokenizer,
// the first of a repeated name winning as in a browser, so text inside
// another attribute's value is never mistaken for a rel or an href.
func isSafeLinkTag(tag string) bool {
	z := xhtml.NewTokenizer(strings.NewReader(tag))
	if tt := z.Next(); tt != xhtml.StartTagToken && tt != xhtml.SelfClosingTagToken {
		return false
	}
	attrs := map[string]string{}
	for _, a := range z.Token().Attr {
		if _, seen := attrs[a.Key]; !seen {
			attrs[a.Key] = a.Val
		}
	}
	for _, tok := range strings.Fields(strings.ToLower(attrs["rel"])) {
		switch tok {
		case "preload", "modulepreload", "prefetch":
			return false
		}
	}
	href, ok := attrs["href"]
	if !ok || href == "" {
		return true
	}
	return isSafeHeadURL(href)
}

func isSafeHeadURL(u string) bool {
	return urlsafe.OK(u, urlsafe.Resource)
}
