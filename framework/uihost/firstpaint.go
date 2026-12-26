package uihost

import (
	"bytes"
	"compress/flate"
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
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"github.com/DonaldMurillo/gofastr/internal/memtrim"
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

// styleDeflateSem bounds concurrent 1 MiB DefaultCompression flate.Writers
// shared by deflateSyncBlock and gzipLen to one at a time without pinning the
// compressor tables in a sync.Pool past cold-start cache fill.
var styleDeflateSem = make(chan struct{}, 1)

func borrowStyleDeflater(w io.Writer) *flate.Writer {
	styleDeflateSem <- struct{}{}
	fw, _ := flate.NewWriter(w, flate.DefaultCompression)
	return fw
}

func releaseStyleDeflater(_ *flate.Writer) {
	<-styleDeflateSem
}

func deflateSyncBlock(s string) ([]byte, uint32) {
	if s == "" {
		return nil, 0
	}
	var out bytes.Buffer
	fw := borrowStyleDeflater(&out)
	defer releaseStyleDeflater(fw)
	_, _ = io.WriteString(fw, s)
	if err := fw.Flush(); err != nil {
		return nil, 0
	}
	h := crc32.NewIEEE()
	_, _ = io.WriteString(h, s)
	return bytes.Clone(out.Bytes()), h.Sum32()
}

func buildCompStyleTag(names []string, href, body string) (tag, css string) {
	var b strings.Builder
	b.Grow(len(body) + len(href) + 64)
	b.WriteString(`<style data-cui-bundle="`)
	b.WriteString(strings.Join(names, ","))
	if href != "" {
		b.WriteString(`" data-cui-bundle-href="`)
		b.WriteString(stdhtml.EscapeString(href))
	}
	b.WriteString(`">`)
	return finishStyleTag(&b, body)
}

func buildAppStyleTag(body string) (tag, css string) {
	const open = `<style id="cui-app-css">`
	var b strings.Builder
	b.Grow(len(open) + len(body) + len("</style>\n"))
	b.WriteString(open)
	return finishStyleTag(&b, body)
}

func finishStyleTag(b *strings.Builder, body string) (tag, css string) {
	start := b.Len()
	b.WriteString(body)
	b.WriteString("</style>\n")
	tag = b.String()
	return tag, tag[start : start+len(body)]
}

func (blk *inlineBlock) prepareStyle(tag, css string, wantsPrecomp bool) {
	blk.tagHTML, blk.body = tag, css
	if wantsPrecomp {
		blk.tagFlate, blk.tagCRC = deflateSyncBlock(tag)
	}
}

func (blk *inlineBlock) gzSize() int {
	if blk.gz == 0 && blk.body != "" {
		blk.gz = gzipLen(blk.body)
	}
	return blk.gz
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
	hw := sha256.New()
	_, _ = io.WriteString(hw, body)
	var sum [sha256.Size]byte
	return inlineBlock{
		body: body,
		hash: "'sha256-" + base64.StdEncoding.EncodeToString(hw.Sum(sum[:0])) + "'",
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
	fw := borrowStyleDeflater(&n)
	for _, part := range parts {
		_, _ = io.WriteString(fw, part)
	}
	_ = fw.Close()
	releaseStyleDeflater(fw)
	return int(n) + 18
}

type firstPaintCache struct {
	config         FirstPaintCacheConfig
	appOnce        sync.Once
	appMu          sync.Mutex
	app            inlineBlock
	appOK          bool
	tokensOnce     sync.Once
	tokens         map[string]bool
	storeOnce      sync.Once
	store          *paintStore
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
	schemeGZOnce    sync.Once
	schemeGZ        int
)

func colorSchemeBlock() (inlineBlock, bool) {
	schemeBlockOnce.Do(func() {
		if js, err := runtime.ColorSchemeJS(); err == nil {
			schemeBlock, schemeBlockOK = newInlineBlock(js)
		}
	})
	return schemeBlock, schemeBlockOK
}

func colorSchemeGZ(scheme inlineBlock) int {
	schemeGZOnce.Do(func() {
		schemeGZ = gzipLen(scheme.body)
	})
	return schemeGZ
}

func (ds *UIHost) appCSSBlock() (inlineBlock, bool) {
	return ds.appCSSBlockWith(true)
}

func (ds *UIHost) appCSSBlockWith(wantsPrecomp bool) (inlineBlock, bool) {
	c := &ds.firstPaint
	c.appOnce.Do(func() {
		body, _ := ds.appCSSCached()
		c.app, c.appOK = newStyleBlock(body)
		if c.appOK {
			tag, css := buildAppStyleTag(c.app.body)
			c.app.prepareStyle(tag, css, false)
		}
	})
	if !c.appOK {
		return inlineBlock{}, false
	}
	c.appMu.Lock()
	app := c.app
	needFlate := wantsPrecomp && app.tagHTML != "" && len(app.tagFlate) == 0
	c.appMu.Unlock()
	if needFlate {
		fl, crc := deflateSyncBlock(app.tagHTML)
		c.appMu.Lock()
		if len(c.app.tagFlate) == 0 {
			c.app.tagFlate, c.app.tagCRC = fl, crc
		}
		app = c.app
		c.appMu.Unlock()
	}
	return app, true
}

func (ds *UIHost) appCSSGZ(app inlineBlock) int {
	if app.gz > 0 {
		return app.gz
	}
	c := &ds.firstPaint
	c.appMu.Lock()
	gz := c.app.gz
	c.appMu.Unlock()
	if gz > 0 {
		return gz
	}
	gz = gzipLen(app.body)
	c.appMu.Lock()
	if c.app.gz == 0 {
		c.app.gz = gz
	}
	c.appMu.Unlock()
	return gz
}

func (ds *UIHost) plainTokensCached() map[string]bool {
	c := &ds.firstPaint
	c.tokensOnce.Do(func() {
		body, _ := ds.appCSSCached()
		memtrim.ReleaseColdBootPages()
		c.tokens = plainTokens(ds.activeTheme(), body)
		memtrim.ReleaseColdBootPages()
	})
	return c.tokens
}

// gzipWorstOverhead is the RFC 1952 header/trailer (18B) plus one stored
// deflate block header (5B), upper-bounding gzip length for inputs <= 64 KiB.
const gzipWorstOverhead = 23

func (ds *UIHost) fullInlineHeadFits(comp *inlineBlock) bool {
	app, appOK := ds.appCSSBlockWith(false)
	scheme, schemeOK := colorSchemeBlock()
	if !appOK || !schemeOK {
		return false
	}
	if len(scheme.body)+len(comp.body)+len(app.body)+gzipWorstOverhead <= firstPaintBudget {
		return true
	}
	return colorSchemeGZ(scheme)+comp.gzSize()+ds.appCSSGZ(app) <= firstPaintBudget ||
		gzipLen(scheme.body, comp.body, app.body) <= firstPaintBudget
}

func (ds *UIHost) bundleBlockFor(names []string) bundleBlock {
	return ds.bundleBlockForWith(names, true)
}

func (ds *UIHost) bundleBlockForWith(names []string, wantsPrecomp bool) bundleBlock {
	kept := make([]string, 0, len(names))
	entries := make([]*registry.Entry, 0, len(names))
	for _, n := range names {
		e, ok := registry.Lookup(n)
		if !ok || !safeComponentName(n) {
			continue
		}
		kept = append(kept, e.Name)
		entries = append(entries, e)
	}
	theme, th := ds.activeThemeHash()
	key := subsetKey{bundleKey: bundleKey{names: strings.Join(kept, ","), version: th}}
	return ds.firstPaint.blocks().getWith(key, wantsPrecomp, func() bundleBlock {
		return ds.buildBundleBlock(kept, entries, theme, key.bundleKey, wantsPrecomp)
	})
}

func (ds *UIHost) buildBundleBlock(kept []string, entries []*registry.Entry, theme style.Theme, key bundleKey, wantsPrecomp bool) bundleBlock {
	th := key.version
	versions := make([]string, 0, len(entries))
	for _, e := range entries {
		versions = append(versions, e.VersionForHash(theme, th))
	}
	key.version = hashStrings(versions...)
	sheets := make([]string, 0, len(entries))
	for _, e := range entries {
		sheets = append(sheets, e.ServedCSSForHash(theme, th))
	}
	blk, ok := newStyleBlock(shortenSheets(sheets, ds.plainTokensCached(), minify.Enabled()))
	if !ok {
		return bundleBlock{}
	}
	fits := ds.fullInlineHeadFits(&blk)
	out := bundleBlock{
		inlineBlock: blk, names: kept, key: key, ok: true,
		fitsHead: fits,
	}
	if out.fitsHead {
		tag, css := buildCompStyleTag(kept, "", blk.body)
		out.prepareStyle(tag, css, wantsPrecomp)
		return out
	}
	plan := compileCSSPrunePlan(blk.body)
	if plan == nil || len(plan.droppable) == 0 {
		return bundleBlock{}
	}
	out.prunePlan = plan
	out.droppable = plan.droppable
	out.droppableIdx, out.behaviorMask = buildDroppableIndex(plan.droppable, ds.behaviorClassTokens())
	out.fullURL = liveSheetURL(kept, theme, th)
	return out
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
	return ds.planFirstPaintWith(true, names, markup...)
}

func (ds *UIHost) planFirstPaintWith(wantsPrecomp bool, names []string, markup ...string) (*firstPaintPlan, bool) {
	if ds.App == nil {
		return nil, false
	}
	scheme, ok := colorSchemeBlock()
	if !ok {
		return nil, false
	}
	app, ok := ds.appCSSBlockWith(wantsPrecomp)
	if !ok {
		return nil, false
	}
	p := &firstPaintPlan{app: app, scheme: scheme}
	appSchemeFits := func() bool {
		if len(app.body)+len(scheme.body)+gzipWorstOverhead <= firstPaintBudget {
			return true
		}
		return ds.appCSSGZ(app)+colorSchemeGZ(scheme) <= firstPaintBudget
	}
	if len(names) == 0 {
		return p, appSchemeFits()
	}
	b := ds.bundleBlockForWith(names, wantsPrecomp)
	if !b.ok {
		return nil, false
	}
	if len(b.names) == 0 {
		return p, appSchemeFits()
	}
	if !b.fitsHead {
		b, ok = ds.subsetBlockFor(b, wantsPrecomp, markup...)
		if !ok {
			return nil, false
		}
		p.linkApp = !b.fitsHead
	}
	p.comp = &b
	return p, true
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
