package uihost

import (
	"context"
	"encoding/json"
	stdhtml "html"
	"log/slog"
	"maps"
	"net/url"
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

func catalogJSONScript(ds *UIHost) string {
	ds.catalogCacheOnce.Do(func() {
		ds.catalogCache = catalogJSONScriptFor(ds, ds.activeTheme(), "")
	})
	return ds.catalogCache
}

func catalogJSONScriptFor(ds *UIHost, theme style.Theme, variantKey string) string {
	buf := catalogJSON(ds, theme, variantKey)
	if buf == nil {
		return ""
	}
	return `<script type="application/json" id="gofastr-catalog">` +
		escapeJSONForScript(buf) +
		`</script>`
}

type catalogEntry struct {
	StylePath string `json:"stylePath"`
	Version   string `json:"version"`
	LoadMode  string `json:"loadMode"`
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
	cat := make(map[string]catalogEntry, len(all))
	listed := make(map[string]bool, len(all))
	for _, e := range all {
		listed[e.Name] = true
		cat[e.Name] = catalogEntry{
			StylePath: "/__gofastr/comp/" + e.Name + ".css" + suffix,
			Version:   e.VersionForHash(theme, th),
			LoadMode:  loadModeString(e.Load),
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
	return `<script type="application/json" id="gofastr-signals">` +
		escapeJSONForScript(buf) +
		`</script>`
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
	return `<script type="application/json" id="gofastr-signals-page">` + escapeJSONForScript(buf) + `</script>`
}

func runtimeStringsScript(ctx context.Context) string {
	strs := runtime.StringsJSON(ctx)
	if strs == nil {
		return ""
	}
	return `<script type="application/json" id="gofastr-strings">` + escapeJSONForScript(strs) + `</script>`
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
		for scope, m := range map[string]map[string]any{"p": page, "g": global} {
			for k, v := range m {
				j, err := json.Marshal(v)
				if err != nil {
					continue
				}
				key := scope + ":" + k
				if prev, ok := sent[key]; ok && prev == string(j) {
					delete(m, k)
					continue
				}
				sent[key] = string(j)
			}
		}
	}
	if len(page) == 0 && len(global) == 0 {
		return ""
	}
	buf, err := json.Marshal(map[string]map[string]any{"p": page, "g": global})
	if err != nil {
		return ""
	}
	return `<script type="application/json" id="gofastr-signals-partial">` +
		escapeJSONForScript(buf) +
		`</script>`
}

func runtimeModuleManifestScript() string {
	return widget.RuntimeModuleManifestScript()
}

func runtimeModulePreloadLinks(pageHTML string, skip ...string) string {
	return runtimeModulePreloadLinksExtra(pageHTML, "", skip...)
}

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
		hash := widget.RuntimeModuleHash(name)
		href := "/__gofastr/runtime/" + name + ".js"
		if hash != "" {
			href += "?v=" + hash
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(`<link rel="preload" as="script" fetchpriority="low" href="` + href + `">`)
	}
	return b.String()
}

func escapeJSONForScript(buf []byte) string {
	return strings.ReplaceAll(string(buf), "</", `<\/`)
}

func isValidName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '_' || c == ':' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

type headScrubber struct {
	out        strings.Builder
	skipTag    string
	skipDepth  int
	inTitle    bool
	titleAttrs []xhtml.Attribute
	titleBuf   strings.Builder
}

// stripInlineScripts scrubs caller-supplied head HTML, rebuilding only
// allow-listed head elements from decoded tokens, and reruns the scrub until
// the output stops changing, dropping HTML still changing at the pass cap.
func stripInlineScripts(s string) string {
	return scrubToFixpoint(s, stripInlineScriptsOnce)
}

const headScrubMaxPasses = 8

var headScrubCapWarnOnce sync.Once

func scrubToFixpoint(s string, pass func(string) string) string {
	if s == "" {
		return s
	}
	for range headScrubMaxPasses {
		next := pass(s)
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

func stripInlineScriptsOnce(s string) string {
	var sc headScrubber
	z := xhtml.NewTokenizer(strings.NewReader(s))
	for {
		tt := z.Next()
		if tt == xhtml.ErrorToken {
			return sc.out.String()
		}
		sc.step(tt, z.Token())
	}
}

func (sc *headScrubber) step(tt xhtml.TokenType, tok xhtml.Token) {
	if sc.skipDepth > 0 {
		sc.skipDepth = advanceSkippedHead(tt, tok.Data, sc.skipTag, sc.skipDepth)
		return
	}
	if sc.inTitle {
		sc.stepTitle(tt, tok)
		return
	}
	if tt == xhtml.StartTagToken || tt == xhtml.SelfClosingTagToken {
		sc.stepStart(tok)
	}
}

func (sc *headScrubber) stepTitle(tt xhtml.TokenType, tok xhtml.Token) {
	if tt == xhtml.TextToken {
		sc.titleBuf.WriteString(tok.Data)
		return
	}
	if tt == xhtml.EndTagToken && tok.Data == "title" {
		writeHeadTag(&sc.out, "title", sc.titleAttrs)
		sc.out.WriteString(stdhtml.EscapeString(sc.titleBuf.String()))
		sc.out.WriteString("</title>")
		sc.inTitle = false
	}
}

func (sc *headScrubber) stepStart(tok xhtml.Token) {
	switch tok.Data {
	case "meta":
		if attrs, ok := scrubMetaAttrs(tok.Attr); ok {
			writeHeadTag(&sc.out, "meta", attrs)
		}
	case "link":
		if attrs, ok := scrubLinkAttrs(tok.Attr); ok {
			writeHeadTag(&sc.out, "link", attrs)
		}
	case "title":
		sc.inTitle = true
		sc.titleAttrs = scrubHeadAttrs(tok.Attr)
		sc.titleBuf.Reset()
	default:
		if isSkippedHeadContainer(tok.Data) {
			sc.skipTag = tok.Data
			sc.skipDepth = 1
		}
	}
}

func isSkippedHeadContainer(tag string) bool {
	switch tag {
	case "script", "style", "svg", "math", "iframe", "object", "template", "noscript", "textarea", "xmp", "noembed", "noframes", "plaintext":
		return true
	}
	return false
}

func advanceSkippedHead(tt xhtml.TokenType, tag, skipTag string, depth int) int {
	if tag != skipTag {
		return depth
	}
	if tt == xhtml.StartTagToken || tt == xhtml.SelfClosingTagToken {
		return depth + 1
	}
	if tt == xhtml.EndTagToken {
		return depth - 1
	}
	return depth
}

func scrubHeadAttrs(raw []xhtml.Attribute) []xhtml.Attribute {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]xhtml.Attribute, 0, len(raw))
	for _, a := range raw {
		k := strings.ToLower(a.Key)
		if seen[k] {
			continue
		}
		seen[k] = true
		if !isSafeHeadAttrName(k) || strings.HasPrefix(k, "on") || k == "autofocus" {
			continue
		}
		out = append(out, xhtml.Attribute{Key: k, Val: a.Val})
	}
	return out
}

func isSafeHeadAttrName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		c := name[i]
		isAlpha := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isAlpha {
			return false
		}
		if !isAlpha && !isDigit && c != '-' && c != '_' && c != ':' && c != '.' {
			return false
		}
	}
	return true
}

func scrubMetaAttrs(raw []xhtml.Attribute) ([]xhtml.Attribute, bool) {
	attrs := scrubHeadAttrs(raw)
	for _, a := range attrs {
		if a.Key == "http-equiv" && isBlockedHTTPEquiv(a.Val) {
			return nil, false
		}
	}
	return attrs, true
}

func isBlockedHTTPEquiv(val string) bool {
	clean := strings.ToLower(strings.TrimSpace(val))
	switch clean {
	case "refresh", "content-security-policy", "set-cookie":
		return true
	}
	for i := range len(clean) {
		if clean[i] < 0x20 || clean[i] == 0x7f {
			return true
		}
	}
	return false
}

func scrubLinkAttrs(raw []xhtml.Attribute) ([]xhtml.Attribute, bool) {
	attrs := scrubHeadAttrs(raw)
	if !isSafeLinkAttrs(attrs) {
		return nil, false
	}
	return attrs, true
}

func isSafeLinkAttrs(attrs []xhtml.Attribute) bool {
	for _, a := range attrs {
		if a.Key == "rel" && hasDisallowedLinkRel(a.Val) {
			return false
		}
		if a.Key == "href" && a.Val != "" && !isSafeHeadURL(a.Val) {
			return false
		}
	}
	return true
}

func hasDisallowedLinkRel(rel string) bool {
	for _, tok := range strings.Fields(strings.ToLower(rel)) {
		switch tok {
		case "preload", "modulepreload", "prefetch":
			return true
		}
	}
	return false
}

func writeHeadTag(b *strings.Builder, tag string, attrs []xhtml.Attribute) {
	b.WriteByte('<')
	b.WriteString(tag)
	for _, a := range attrs {
		b.WriteByte(' ')
		b.WriteString(a.Key)
		b.WriteString(`="`)
		b.WriteString(stdhtml.EscapeString(a.Val))
		b.WriteByte('"')
	}
	b.WriteByte('>')
}

func isSafeHeadURL(u string) bool {
	return urlsafe.OK(u, urlsafe.Resource)
}
