package uihost

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"hash/crc32"
	stdhtml "html"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

const firstPaintBudget = 16 << 10

const maxCachedBundles = 256

// WithNoInlineFirstPaint keeps every head resource a link: the component
// sheets, app.css and the color-scheme bootstrap. Set it when the
// Content-Security-Policy is written where the page's hashes cannot reach
// (a proxy, a CDN rule, a <meta> tag in a custom layout).
func WithNoInlineFirstPaint() Option {
	return func(ds *UIHost) { ds.noInlineFirstPaint = true }
}

type inlineBlock struct {
	body     string
	gz       int
	hash     string // 'sha256-<base64>'
	tagHTML  string // complete <style ...>body</style>\n when pre-built
	tagFlate []byte // byte-aligned RFC 1951 deflate stream (BFINAL=0, DefaultCompression)
	tagCRC   uint32 // IEEE CRC-32 of tagHTML
}

func deflateSyncBlock(s string) ([]byte, uint32) {
	if s == "" {
		return nil, 0
	}
	var out bytes.Buffer
	fw, err := flate.NewWriter(&out, flate.DefaultCompression)
	if err != nil {
		return nil, 0
	}
	_, _ = io.WriteString(fw, s)
	if err := fw.Flush(); err != nil {
		return nil, 0
	}
	return out.Bytes(), crc32.ChecksumIEEE([]byte(s))
}

func buildCompStyleTag(names []string, href, body string) string {
	var b strings.Builder
	b.Grow(len(body) + len(href) + 64)
	b.WriteString(`<style data-cui-bundle="`)
	b.WriteString(strings.Join(names, ","))
	if href != "" {
		b.WriteString(`" data-cui-bundle-href="`)
		b.WriteString(stdhtml.EscapeString(href))
	}
	b.WriteString(`">`)
	b.WriteString(body)
	b.WriteString("</style>\n")
	return b.String()
}

func buildAppStyleTag(body string) string {
	return `<style id="cui-app-css">` + body + "</style>\n"
}

func newInlineBlock(body string) (inlineBlock, bool) {
	if strings.IndexByte(body, 0) >= 0 {
		return inlineBlock{}, false
	}
	if strings.IndexByte(body, '\r') >= 0 {
		body = strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
	}
	low := asciicase.Lower(body)
	if strings.Contains(low, "</style") || strings.Contains(low, "</script") || strings.Contains(body, "<!--") {
		return inlineBlock{}, false
	}
	sum := sha256.Sum256([]byte(body))
	return inlineBlock{
		body: body,
		gz:   gzipLen(body),
		hash: "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'",
	}, true
}

func newStyleBlock(css string) (inlineBlock, bool) {
	if cssHasRelativeRef(css) {
		return inlineBlock{}, false
	}
	return newInlineBlock(css)
}

func cssHasRelativeRef(css string) bool {
	low := asciicase.Lower(css)
	if strings.Contains(low, "image-set(") {
		return true
	}
	for rest := low; ; {
		k := strings.Index(rest, "url(")
		if k < 0 {
			break
		}
		rest = rest[k+len("url("):]
		if relativeTarget(rest) {
			return true
		}
	}
	for rest := low; ; {
		k := strings.Index(rest, "@import")
		if k < 0 {
			break
		}
		rest = rest[k+len("@import"):]
		if q := strings.TrimLeft(rest, " \t\n\r\f"); q != "" && (q[0] == '"' || q[0] == '\'') && relativeTarget(q) {
			return true
		}
	}
	return false
}

func relativeTarget(s string) bool {
	s = strings.TrimLeft(s, " \t\n\r\f")
	if s != "" && (s[0] == '"' || s[0] == '\'') {
		s = s[1:]
	}
	if s == "" || s[0] == '/' || s[0] == '#' {
		return s == ""
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == ':':
			return i == 0
		case 'a' <= c && c <= 'z':
		case i > 0 && ('0' <= c && c <= '9' || c == '+' || c == '-' || c == '.'):
		default:
			return true
		}
	}
	return true
}

type countWriter int

func (c *countWriter) Write(p []byte) (int, error) {
	*c += countWriter(len(p))
	return len(p), nil
}

func gzipLen(parts ...string) int {
	var n countWriter
	zw := gzip.NewWriter(&n)
	for _, part := range parts {
		_, _ = io.WriteString(zw, part)
	}
	_ = zw.Close()
	return int(n)
}

type firstPaintCache struct {
	appOnce        sync.Once
	app            inlineBlock
	appOK          bool
	bundles        sync.Map // bundleKey → bundleBlock
	fastBundles    sync.Map // bundleKey{names, themeHash} → bundleBlock
	n              atomic.Int32
	nFast          atomic.Int32
	subsets        sync.Map // subsetKey → bundleBlock
	nSubsets       atomic.Int32
	behaviorOnce   sync.Once
	behaviorTokens map[string]struct{}
}

type bundleKey struct{ names, version string }

type bundleBlock struct {
	inlineBlock
	names        []string // the components the block carries, for data-cui-bundle
	key          bundleKey
	droppable    []string
	droppableIdx map[string]int
	behaviorMask []byte
	prunePlan    *cssPrunePlan
	fullURL      string
	href         string
	ok           bool
	fitsHead     bool
}

var (
	schemeBlockOnce sync.Once
	schemeBlock     inlineBlock
	schemeBlockOK   bool
)

func colorSchemeBlock() (inlineBlock, bool) {
	schemeBlockOnce.Do(func() {
		if js, err := runtime.ColorSchemeJS(); err == nil {
			schemeBlock, schemeBlockOK = newInlineBlock(js)
		}
	})
	return schemeBlock, schemeBlockOK
}

func (ds *UIHost) appCSSBlock() (inlineBlock, bool) {
	c := &ds.firstPaint
	c.appOnce.Do(func() {
		body, _ := ds.appCSSCached()
		c.app, c.appOK = newStyleBlock(body)
		if c.appOK {
			c.app.tagHTML = buildAppStyleTag(c.app.body)
			c.app.tagFlate, c.app.tagCRC = deflateSyncBlock(c.app.tagHTML)
		}
	})
	return c.app, c.appOK
}

func (ds *UIHost) fullInlineHeadFits(comp inlineBlock) bool {
	app, appOK := ds.appCSSBlock()
	scheme, schemeOK := colorSchemeBlock()
	if !appOK || !schemeOK {
		return false
	}
	return scheme.gz+comp.gz+app.gz <= firstPaintBudget ||
		gzipLen(scheme.body, comp.body, app.body) <= firstPaintBudget
}

func (ds *UIHost) bundleBlockFor(names []string) bundleBlock {
	theme, th := ds.activeThemeHash()
	c := &ds.firstPaint
	fastKey := bundleKey{names: strings.Join(names, ","), version: th}
	if v, ok := c.fastBundles.Load(fastKey); ok {
		return v.(bundleBlock)
	}
	kept := make([]string, 0, len(names))
	entries := make([]*registry.Entry, 0, len(names))
	versions := make([]string, 0, len(names))
	for _, n := range names {
		e, ok := registry.Lookup(n)
		if !ok || !safeComponentName(n) {
			continue
		}
		kept = append(kept, n)
		entries = append(entries, e)
		versions = append(versions, e.VersionForHash(theme, th))
	}
	key := bundleKey{names: strings.Join(kept, ","), version: hashStrings(versions...)}
	if v, ok := c.bundles.Load(key); ok {
		blk := v.(bundleBlock)
		storeFastBundle(c, fastKey, blk)
		return blk
	}
	b := borrowBuilder()
	defer returnBuilder(b)
	for _, e := range entries {
		b.WriteString(e.ServedCSSForHash(theme, th))
		b.WriteByte('\n')
	}
	blk, ok := newStyleBlock(b.String())
	if ok {
		blk.tagHTML = buildCompStyleTag(kept, "", blk.body)
		blk.tagFlate, blk.tagCRC = deflateSyncBlock(blk.tagHTML)
	}
	plan := compileCSSPrunePlan(blk.body)
	var drop []string
	var dropIdx map[string]int
	var behMask []byte
	if plan != nil {
		drop = plan.droppable
		dropIdx, behMask = buildDroppableIndex(drop, ds.behaviorClassTokens())
	}
	out := bundleBlock{
		inlineBlock: blk, names: kept, key: key, ok: ok,
		droppable:    drop,
		droppableIdx: dropIdx,
		behaviorMask: behMask,
		prunePlan:    plan,
		fullURL:      liveSheetURL(names, theme, th),
		fitsHead:     ok && ds.fullInlineHeadFits(blk),
	}
	if c.n.Load() < maxCachedBundles {
		if _, loaded := c.bundles.LoadOrStore(key, out); !loaded {
			c.n.Add(1)
		}
	}
	storeFastBundle(c, fastKey, out)
	return out
}

func storeFastBundle(c *firstPaintCache, key bundleKey, blk bundleBlock) {
	if c.nFast.Load() < maxCachedBundles {
		if _, loaded := c.fastBundles.LoadOrStore(key, blk); !loaded {
			c.nFast.Add(1)
		}
	}
}

type firstPaintPlan struct {
	comp    *bundleBlock // nil when the page renders no component sheet
	app     inlineBlock
	scheme  inlineBlock
	linkApp bool // keep app.css cached separately when only the subset fits
}

func (p *firstPaintPlan) styleHashes() []string {
	var hashes []string
	if p.comp != nil {
		hashes = append(hashes, p.comp.hash)
	}
	if !p.linkApp {
		hashes = append(hashes, p.app.hash)
	}
	return hashes
}

func (p *firstPaintPlan) scriptHashes() []string { return []string{p.scheme.hash} }

func (ds *UIHost) planFirstPaint(names []string, markup ...string) (*firstPaintPlan, bool) {
	if ds.App == nil {
		return nil, false
	}
	scheme, ok := colorSchemeBlock()
	if !ok {
		return nil, false
	}
	app, ok := ds.appCSSBlock()
	if !ok {
		return nil, false
	}
	p := &firstPaintPlan{app: app, scheme: scheme}
	if len(names) == 0 {
		return p, app.gz+scheme.gz <= firstPaintBudget
	}
	b := ds.bundleBlockFor(names)
	if !b.ok {
		return nil, false
	}
	if len(b.names) == 0 {
		return p, app.gz+scheme.gz <= firstPaintBudget
	}
	if !b.fitsHead {
		if sub, ok := ds.subsetBlockFor(b, markup...); ok {
			b = sub
		}
	}
	p.comp = &b
	if b.fitsHead {
		return p, true
	}
	if b.href != "" && b.gz+scheme.gz <= firstPaintBudget {
		p.linkApp = true
		return p, true
	}
	return nil, false
}

func allowInlineHashes(h http.Header, styles, scripts []string) bool {
	const enforce, report = "Content-Security-Policy", "Content-Security-Policy-Report-Only"
	enforced := append([]string(nil), h.Values(enforce)...)
	for i, p := range enforced {
		np, ok := cspAllowInline(p, styles, scripts)
		if !ok {
			return false
		}
		enforced[i] = np
	}
	if len(enforced) > 0 {
		h.Del(enforce)
		for _, p := range enforced {
			h.Add(enforce, p)
		}
	}
	reported := append([]string(nil), h.Values(report)...)
	for i, p := range reported {
		if np, ok := cspAllowInline(p, styles, scripts); ok {
			reported[i] = np
		}
	}
	if len(reported) > 0 {
		h.Del(report)
		for _, p := range reported {
			h.Add(report, p)
		}
	}
	return true
}

type cspDirective struct {
	name string
	srcs []string
}

type cspCacheKey struct {
	policy  string
	styles  string
	scripts string
}

type cspCacheVal struct {
	out string
	ok  bool
}

const maxCSPCacheEntries = 512

var (
	cspAllowCache  sync.Map
	cspAllowCacheN atomic.Int32
)

func cspAllowInline(policy string, styles, scripts []string) (string, bool) {
	if strings.TrimSpace(policy) == "" {
		return policy, true
	}
	key := cspCacheKey{
		policy:  policy,
		styles:  strings.Join(styles, " "),
		scripts: strings.Join(scripts, " "),
	}
	if v, ok := cspAllowCache.Load(key); ok {
		cv := v.(cspCacheVal)
		return cv.out, cv.ok
	}
	parts := strings.Split(policy, ",")
	for i, part := range parts {
		np, ok := patchPolicy(part, styles, scripts)
		if !ok {
			storeCSPCache(key, cspCacheVal{ok: false})
			return "", false
		}
		parts[i] = np
	}
	res := strings.Join(parts, ", ")
	storeCSPCache(key, cspCacheVal{out: res, ok: true})
	return res, true
}

func storeCSPCache(key cspCacheKey, val cspCacheVal) {
	if cspAllowCacheN.Load() < maxCSPCacheEntries {
		if _, loaded := cspAllowCache.LoadOrStore(key, val); !loaded {
			cspAllowCacheN.Add(1)
		}
	}
}

func patchPolicy(policy string, styles, scripts []string) (string, bool) {
	var ds []cspDirective
	for _, raw := range strings.Split(policy, ";") {
		f := strings.Fields(raw)
		if len(f) == 0 {
			continue
		}
		ds = append(ds, cspDirective{name: f[0], srcs: f[1:]})
	}
	find := func(name string) int {
		for i, d := range ds {
			if strings.EqualFold(d.name, name) {
				return i
			}
		}
		return -1
	}
	for _, k := range []struct {
		kind   string
		hashes []string
	}{{"style", styles}, {"script", scripts}} {
		if len(k.hashes) == 0 {
			continue
		}
		idx, fromDefault := find(k.kind+"-src-elem"), false
		if idx < 0 {
			idx = find(k.kind + "-src")
		}
		if idx < 0 {
			idx, fromDefault = find("default-src"), true
		}
		if idx < 0 {
			continue // unrestricted
		}
		srcs := ds[idx].srcs
		if hasSource(srcs, func(s string) bool { return s == "'none'" }) {
			return "", false
		}
		inlineOK := hasSource(srcs, func(s string) bool { return s == "'unsafe-inline'" })
		keyed := hasSource(srcs, func(s string) bool {
			return strings.HasPrefix(s, "'nonce-") || strings.HasPrefix(s, "'sha")
		})
		if inlineOK && !keyed {
			continue
		}
		merged := append(append([]string(nil), srcs...), k.hashes...)
		if fromDefault {
			ds = append(ds, cspDirective{name: k.kind + "-src", srcs: merged})
		} else {
			ds[idx].srcs = merged
		}
	}
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = strings.Join(append([]string{d.name}, d.srcs...), " ")
	}
	return strings.Join(out, "; "), true
}

func hasSource(srcs []string, match func(string) bool) bool {
	for _, s := range srcs {
		if match(asciicase.Lower(s)) {
			return true
		}
	}
	return false
}
