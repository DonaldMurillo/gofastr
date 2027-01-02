package static

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"

	"slices"
	"strings"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/lazyre"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func (b *Builder) applyStaticMode(ctx context.Context, page string) string {
	page = stampStatic(page)
	page = applyStaticCSP(page, b.policy())
	page = b.rewriteBaseURLs(page)
	notice := string(ui.Banner(ui.BannerConfig{
		Ctx:         ctx,
		Title:       pageStaticTitle.Text(ctx),
		Body:        pageStaticBody.Text(ctx),
		Variant:     ui.BannerInfo,
		Dismissible: true,
		DismissID:   "gofastr-static-preview",
	}))
	if j := strings.Index(page, "<body"); j >= 0 {
		if k := strings.IndexByte(page[j:], '>'); k >= 0 {
			at := j + k + 1
			page = page[:at] + notice + page[at:]
		}
	}
	return page
}

func stampStatic(page string) string {
	if i := strings.Index(page, "<html"); i >= 0 {
		return page[:i+len("<html")] + " data-cui-static" + page[i+len("<html"):]
	}
	return page
}

var baseAttrURL = lazyre.Pattern{Expr: `(?i)([\s])(src|href|poster|action|formaction|data-cui-push-state|data-cui-match-prefix|data-cui-poll-src|data-hui-action-endpoint|data-hui-action-untoggle|data-cui-rpc|data-cui-rpc-navigate|data-cui-intercept-panel|data-search-page)="/([^/])`}

var pageLinkAttr = lazyre.Pattern{Expr: `(?i)([\s](?:href|action|data-cui-push-state)=")(/[^"?#]*)([?#][^"]*)?"`}

func (b *Builder) slashPageLinks(page string, pages map[string]bool) string {
	return pageLinkAttr.ReplaceAllStringFunc(page, func(m string) string {
		sub := pageLinkAttr.FindStringSubmatch(m)
		norm := b.slashTargetURL(sub[2]+sub[3], pages)
		if norm == sub[2]+sub[3] {
			return m
		}
		return sub[1] + norm + `"`
	})
}

func (b *Builder) slashTargetURL(target string, pages map[string]bool) string {
	p, rest := target, ""
	if i := strings.IndexAny(target, "?#"); i >= 0 {
		p, rest = target[:i], target[i:]
	}
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return target
	}
	rel := p
	if b.BasePath != "" {
		var ok bool
		if rel, ok = strings.CutPrefix(p, b.BasePath); !ok || (rel != "" && rel[0] != '/') {
			return target
		}
	}
	if rel == "" {
		rel = "/"
	} else if strings.HasSuffix(rel, "/") {
		return target
	}
	if key := coreapp.RoutePath(rel); !pages[key] && !pages[key+"/"] {
		return target
	}
	return slashed(p) + rest
}

func slashed(p string) string {
	if strings.HasSuffix(p, "/") {
		return p
	}
	return p + "/"
}

func pageSet(paths []string) map[string]bool {
	pages := make(map[string]bool, len(paths))
	for _, p := range paths {
		pages[p] = true
	}
	return pages
}

func (b *Builder) slashLinks(res Result, exportedRoutes map[string]bool) error {
	pages := pageSet(res.Pages)
	files := make([]string, 0, len(res.Pages)+1)
	for _, p := range res.Pages {
		files = append(files, filepath.Join(b.OutDir, pathToFile(p)))
	}
	if slices.Contains(res.Assets, "/404.html") {
		files = append(files, filepath.Join(b.OutDir, "404.html"))
	}
	for _, f := range files {
		page, err := os.ReadFile(f)
		if err != nil {
			return fmt.Errorf("static: slash page links: %w", err)
		}
		out := b.filterRouteGraph(b.slashPageLinks(string(page), pages), exportedRoutes, pages)
		if out != string(page) {
			if err := b.writeGenerated(f, []byte(out)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *Builder) filterRouteGraph(page string, exportedRoutes, pages map[string]bool) string {
	if exportedRoutes == nil {
		return page
	}
	return baseRouteGraph.ReplaceAllStringFunc(page, func(block string) string {
		m := baseRouteGraph.FindStringSubmatch(block)
		var entries []json.RawMessage
		if err := json.Unmarshal([]byte(m[2]), &entries); err != nil {
			return block
		}
		kept := make([]json.RawMessage, 0, len(entries))
		for _, raw := range entries {
			if b.routeEntryExported(raw, exportedRoutes) {
				kept = append(kept, b.slashRouteEntryRedirect(raw, pages))
			}
		}
		body, err := marshalScriptJSON(kept)
		if err != nil {
			return block
		}
		return m[1] + body + m[3]
	})
}

func (b *Builder) slashRouteEntryRedirect(raw json.RawMessage, pages map[string]bool) json.RawMessage {
	if len(pages) == 0 {
		return raw
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return raw
	}
	redirRaw, ok := obj["redirect"]
	if !ok {
		return raw
	}
	var target string
	if err := json.Unmarshal(redirRaw, &target); err != nil || target == "" {
		return raw
	}
	norm := b.slashTargetURL(target, pages)
	if norm == target {
		return raw
	}
	encoded, err := json.Marshal(norm)
	if err != nil {
		return raw
	}
	obj["redirect"] = encoded
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return out
}

func (b *Builder) routeEntryExported(raw json.RawMessage, exportedRoutes map[string]bool) bool {
	var item struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		return false
	}
	p := item.Path
	if b.BasePath != "" {
		var ok bool
		p, ok = strings.CutPrefix(p, b.BasePath)
		if !ok {
			return false
		}
	}
	return exportedRoutes[p]
}

func marshalScriptJSON(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	s := strings.ReplaceAll(string(data), "\u2028", `\u2028`)
	return strings.ReplaceAll(s, "\u2029", `\u2029`), nil
}

func (b *Builder) rewriteBaseURLs(page string) string {
	if b.BasePath == "" {
		return page
	}
	replacementBase := strings.ReplaceAll(b.BasePath, "$", "$$")
	page = baseAttrURL.ReplaceAllString(page, "${1}${2}=\""+replacementBase+"/${3}")
	page = baseSrcsetAttr.ReplaceAllStringFunc(page, func(m string) string {
		sub := baseSrcsetAttr.FindStringSubmatch(m)
		return sub[1] + prefixSrcset(sub[2], b.BasePath) + `"`
	})
	page = baseRouteGraph.ReplaceAllStringFunc(page, func(block string) string {
		m := baseRouteGraph.FindStringSubmatch(block)
		return m[1] + prefixRouteGraph(m[2], b.BasePath) + m[3]
	})
	page = baseLazyScriptsAttr.ReplaceAllStringFunc(page, func(m string) string {
		sub := baseLazyScriptsAttr.FindStringSubmatch(m)
		return sub[1] + prefixLazyScripts(sub[2], b.BasePath) + `"`
	})
	page = strings.ReplaceAll(page, `"/__gofastr/`, `"`+b.BasePath+`/__gofastr/`)
	base, _ := json.Marshal(b.BasePath)
	page = baseLocales.ReplaceAllStringFunc(page, func(m string) string {
		return baseLocales.FindStringSubmatch(m)[1] + `"base":` + string(base)
	})
	return page
}

func prefixRouteGraph(body, base string) string {
	var entries []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &entries); err != nil {
		return strings.ReplaceAll(body, `"path":"/`, `"path":"`+base+`/`)
	}
	for _, e := range entries {
		prefixJSONPaths(e, base, "path", "docScripts", "redirect")
		if raw, ok := e["intercept"]; ok {
			var ic map[string]json.RawMessage
			if json.Unmarshal(raw, &ic) == nil {
				prefixJSONPaths(ic, base, "from", "also")
				if encoded, err := json.Marshal(ic); err == nil {
					e["intercept"] = encoded
				}
			}
		}
	}
	out, err := marshalScriptJSON(entries)
	if err != nil {
		return body
	}
	return out
}

func prefixJSONPaths(obj map[string]json.RawMessage, base string, keys ...string) {
	for _, k := range keys {
		raw, ok := obj[k]
		if !ok {
			continue
		}
		var one string
		if json.Unmarshal(raw, &one) == nil {
			obj[k], _ = json.Marshal(prefixRoot(one, base))
			continue
		}
		var many []string
		if json.Unmarshal(raw, &many) == nil {
			for i := range many {
				many[i] = prefixRoot(many[i], base)
			}
			obj[k], _ = json.Marshal(many)
		}
	}
}

func prefixRoot(p, base string) string {
	if strings.HasPrefix(p, base+"/__gofastr/") {
		return p
	}
	if strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") {
		return base + p
	}
	return p
}

var baseSrcsetAttr = lazyre.Pattern{Expr: `(?i)([\s](?:srcset|imagesrcset)=")([^"]*)"`}
var baseLazyScriptsAttr = lazyre.Pattern{Expr: `(?i)([\s]data-cui-lazy-scripts=")([^"]*)"`}

func prefixLazyScripts(v, base string) string {
	fields := strings.Fields(v)
	for i, u := range fields {
		if strings.HasPrefix(u, "/__gofastr/") {
			fields[i] = base + u
		}
	}
	return strings.Join(fields, " ")
}

func prefixSrcset(v, base string) string {
	space := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }
	var sb strings.Builder
	for i := 0; i < len(v); {
		j := i
		for j < len(v) && (space(v[j]) || v[j] == ',') {
			j++
		}
		sb.WriteString(v[i:j])
		i = j
		for j < len(v) && !space(v[j]) {
			j++
		}
		url := v[i:j]
		if strings.HasPrefix(url, "/") && !strings.HasPrefix(url, "//") {
			sb.WriteString(base)
		}
		sb.WriteString(url)
		i = j
		if strings.HasSuffix(url, ",") {
			continue
		}
		for j < len(v) && v[j] != ',' {
			j++
		}
		sb.WriteString(v[i:j])
		i = j
	}
	return sb.String()
}

var baseLocales = lazyre.Pattern{Expr: `(<script type="application/json" id="gofastr-locales">[^<]*?)"base":""`}

var baseRouteGraph = lazyre.Pattern{Expr: `(?s)(<script type="application/json" id="gofastr-routes">)(.*?)(</script>)`}

func (b *Builder) keepUnprefixed(p string) bool {
	dec, err := url.PathUnescape(p)
	if err != nil {
		dec = p
	}
	if rel := strings.TrimPrefix(dec, "/"); fs.ValidPath(rel) && rel != "." {
		if b.staticSourceFile(rel) {
			return true
		}
		for mount, fsys := range b.extraDirs {
			sub, ok := strings.CutPrefix(rel, strings.Trim(mount, "/")+"/")
			if strings.Trim(mount, "/") == "" {
				sub, ok = rel, true
			}
			if ok && fsys != nil && isFile(fsys, sub) {
				return true
			}
		}
	}
	rp := coreapp.RoutePath(p)
	if _, _, ok := b.Host.App.Router.Resolve(rp); ok {
		return false
	}
	if _, ok := b.Host.App.ResolveRedirect(rp); ok {
		return false
	}
	return true
}

func (b *Builder) rewriteJSAsset(body []byte) []byte {
	if b.BasePath == "" {
		return body
	}
	return []byte(strings.ReplaceAll(string(body), "/__gofastr/", b.BasePath+"/__gofastr/"))
}
