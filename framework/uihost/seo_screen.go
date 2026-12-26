package uihost

import (
	"context"
	"fmt"
	stdhtml "html"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/seo"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	xhtml "golang.org/x/net/html"
)

// OGArticle holds per-page Open Graph article:* values; empty fields are not emitted.
type OGArticle struct {
	PublishedTime string
	ModifiedTime  string
	Author        string
	Tags          []string
}

// OG holds per-page Open Graph values; empty fields are not emitted.
type OG struct {
	Title       string
	Description string
	Image       string
	URL         string
	Type        string
	SiteName    string
	Locale      string
	Article     *OGArticle
}

// TwitterCard holds per-page Twitter Card values; empty fields are not emitted.
type TwitterCard struct {
	Card        string
	Title       string
	Description string
	Image       string
	Site        string
}

// SEOScreen is a screen that adds raw HTML to <head>. The HTML passes the
// WithHeadHTML scrub, which is a backstop and not an escaper: escape
// dynamic values yourself.
type SEOScreen interface {
	HeadHTML() string
}

// HreflangLink is one <link rel="alternate" hreflang> of a page.
type HreflangLink struct {
	Lang string
	URL  string
}

// ScreenHreflangs is a screen that declares its hreflang alternates.
type ScreenHreflangs interface {
	ScreenHreflangs() []HreflangLink
}

// ScreenCanonical is a screen that declares its <link rel="canonical">.
type ScreenCanonical interface {
	ScreenCanonical() string
}

// ScreenRobots is a screen that declares its <meta name="robots">; SEO.Robots wins.
type ScreenRobots interface {
	ScreenRobots() string
}

// ScreenSchema is a screen that declares Schema.org items, emitted as JSON-LD.
type ScreenSchema interface {
	ScreenSchema(ctx context.Context) []seo.Thing
}

// ScreenStatusCode is a screen that overrides the status of a page that
// rendered; zero or 200 keeps 200.
type ScreenStatusCode interface {
	ScreenStatusCode() int
}

// SEO is every per-page SEO declaration in one value; empty fields are skipped.
type SEO struct {
	Description string
	Canonical   string
	Hreflangs   []HreflangLink
	Robots      string
	OG          *OG
	Twitter     *TwitterCard
	Schema      []seo.Thing
}

// ScreenSEO is a screen that declares its SEO as one bundle. A set field
// beats the per-concern interface for the same value; an empty one falls
// through to it. ctx is the request's.
type ScreenSEO interface {
	ScreenSEO(ctx context.Context) SEO
}

func scanDescriptions(html string, keep int) (out, first string) {
	if !strings.Contains(html, "<") {
		return html, ""
	}
	var b strings.Builder
	seen := 0
	z := xhtml.NewTokenizer(strings.NewReader(html))
	for {
		tt := z.Next()
		raw := z.Raw()
		if tt == xhtml.ErrorToken {
			b.Write(raw)
			return b.String(), first
		}
		if !atDescriptionMeta(z, tt) {
			b.Write(raw)
			continue
		}
		if seen == 0 {
			first = string(raw)
		}
		seen++
		if seen > keep {
			separate(&b)
		} else {
			b.Write(raw)
		}
	}
}

func atDescriptionMeta(z *xhtml.Tokenizer, tt xhtml.TokenType) bool {
	if tt != xhtml.StartTagToken && tt != xhtml.SelfClosingTagToken {
		return false
	}
	tok := z.Token()
	return tok.Data == "meta" && isDescriptionMeta(tok.Attr)
}

func separate(b *strings.Builder) {
	if s := b.String(); s != "" && s[len(s)-1] != '>' && s[len(s)-1] != '\n' {
		b.WriteByte('\n')
	}
}

func isDescriptionMeta(attrs []xhtml.Attribute) bool {
	for _, a := range attrs {
		if a.Key == "name" {
			return strings.EqualFold(strings.TrimSpace(a.Val), "description")
		}
	}
	return false
}

type siteHeadState struct {
	hostRest     string
	hostSocial   []string
	siteDescTag  string
	siteDescText string
	siteTags     []string
	siteKeys     map[string]bool
	siteTagKeys  []map[string]bool
}

func (ds *UIHost) cachedSiteHead() *siteHeadState {
	ds.siteHeadOnce.Do(func() {
		scrubbed := stripInlineScripts(ds.headHTML)
		rest, headDesc := scanDescriptions(scrubbed, 0)
		hostRest, hostSocial := splitSocialTags(rest)
		descTag := headDesc
		if descTag == "" && ds.siteDescription != "" {
			descTag = fmt.Sprintf(`<meta name="description" content="%s">`, stdhtml.EscapeString(ds.siteDescription))
		}
		var hostSocialKeys map[string]bool
		if len(hostSocial) > 0 {
			hostSocialKeys = socialKeys(strings.Join(hostSocial, "\n"))
		}
		siteTags := slices.Concat(tagsWithout(ds.socialTags, hostSocialKeys), hostSocial)
		var siteKeys map[string]bool
		var siteTagKeys []map[string]bool
		if len(siteTags) > 0 {
			siteKeys = socialKeys(strings.Join(siteTags, "\n"))
			siteTagKeys = make([]map[string]bool, len(siteTags))
			for i, t := range siteTags {
				siteTagKeys[i] = socialKeys(t)
			}
		}
		ds.siteHead = siteHeadState{
			hostRest:     hostRest,
			hostSocial:   hostSocial,
			siteDescTag:  descTag,
			siteDescText: metaContent(descTag),
			siteTags:     siteTags,
			siteKeys:     siteKeys,
			siteTagKeys:  siteTagKeys,
		}
	})
	return &ds.siteHead
}

func (ds *UIHost) siteDescriptionTag() string {
	return ds.cachedSiteHead().siteDescTag
}

func (ds *UIHost) siteDescriptionText() string {
	return ds.cachedSiteHead().siteDescText
}

const canonicalDescPrefix = `<meta name="description" content="`

func metaContent(tag string) string {
	if tag == "" {
		return ""
	}
	if strings.HasPrefix(tag, canonicalDescPrefix) && strings.HasSuffix(tag, `">`) {
		val := tag[len(canonicalDescPrefix) : len(tag)-2]
		if strings.IndexByte(val, '"') < 0 {
			return strings.TrimSpace(stdhtml.UnescapeString(val))
		}
	}
	z := xhtml.NewTokenizer(strings.NewReader(tag))
	if tt := z.Next(); tt != xhtml.StartTagToken && tt != xhtml.SelfClosingTagToken {
		return ""
	}
	for _, a := range z.Token().Attr {
		if a.Key == "content" {
			return strings.TrimSpace(a.Val)
		}
	}
	return ""
}

func (ds *UIHost) ogTitleFallbackKeys(ctx context.Context, pageKeys, siteKeys map[string]bool) (key, tag string, titled bool) {
	title, _ := ctx.Value(pageTitleKey{}).(string)
	titled = title != ds.appTitle()
	key, tag = shareTagWithKey("title", title, titled, pageKeys, siteKeys)
	return key, tag, titled
}

func (ds *UIHost) appTitle() string {
	if ds.App == nil || ds.App.Name == "" {
		return "GoFastr"
	}
	return textsafe.StripInvisible(ds.App.Name)
}

func shareTagWithKey(field, text string, own bool, page, site map[string]bool) (string, string) {
	if text == "" || (len(page) == 0 && len(site) == 0) {
		return "", ""
	}
	attr, prefix := "property", "og:"
	if !hasKind(page, prefix) && !hasKind(site, prefix) {
		attr, prefix = "name", "twitter:"
	}
	key := prefix + field
	if page[key] || !own && site[key] || !hasKind(page, prefix) && !hasKind(site, prefix) {
		return "", ""
	}
	return key, fmt.Sprintf(`<meta %s="%s" content="%s">`, attr, key, stdhtml.EscapeString(text))
}

func hasKind(keys map[string]bool, prefix string) bool {
	for k := range keys {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

func ogDescriptionFallbackKeys(own, siteDescText string, pageKeys, siteKeys map[string]bool) (string, string) {
	if len(pageKeys) == 0 && len(siteKeys) == 0 {
		return "", ""
	}
	text := siteDescText
	if own != "" {
		text = metaContent(own)
	}
	return shareTagWithKey("description", text, own != "", pageKeys, siteKeys)
}

func resolveScreenSEOFor(ctx context.Context, screen *app.Screen, comp component.Component) SEO {
	src := screenSource(screen, comp)
	var out SEO
	if b, ok := src.(ScreenSEO); ok {
		out = b.ScreenSEO(ctx)
	}
	owns := screenOwns(ctx, screen, comp)
	if d, ok := src.(app.ScreenDescriber); ok && out.Description == "" {
		out.Description = d.ScreenDescription(ctx)
	}
	if out.Description == "" && owns {
		out.Description = screen.Description
	}
	fillScreenSEO(ctx, src, &out)
	if meta, ok := articleMetaOf(ctx, src, screen.Article && owns, out.Description); ok {
		out.Schema = ensureArticleSchema(out.Schema, meta)
		out.OG = mergeArticleOG(out.OG, meta, ownHeadKeys(src))
	}
	return out
}

func screenSource(screen *app.Screen, comp component.Component) component.Component {
	if comp != nil {
		return comp
	}
	return screen.Component
}

func fillScreenSEO(ctx context.Context, src component.Component, out *SEO) {
	if r, ok := src.(ScreenRobots); ok && out.Robots == "" {
		out.Robots = r.ScreenRobots()
	}
	if c, ok := src.(ScreenCanonical); ok && out.Canonical == "" {
		out.Canonical = c.ScreenCanonical()
	}
	if h, ok := src.(ScreenHreflangs); ok && len(out.Hreflangs) == 0 {
		out.Hreflangs = h.ScreenHreflangs()
	}
	if s, ok := src.(ScreenSchema); ok && len(out.Schema) == 0 {
		out.Schema = s.ScreenSchema(ctx)
	}
}

func articleMetaOf(ctx context.Context, src component.Component, registered bool, desc string) (meta app.ArticleMeta, ok bool) {
	if !registered {
		sa, isArticle := src.(app.ScreenArticle)
		if !isArticle {
			return meta, false
		}
		meta = sa.ScreenArticle()
	}
	if t, titled := src.(app.ScreenTitler); titled && meta.Headline == "" {
		meta.Headline = app.SafeScreenTitle(ctx, t)
	}
	if meta.Description == "" {
		meta.Description = desc
	}
	return meta, true
}

func ownHeadKeys(src component.Component) map[string]bool {
	h, ok := src.(SEOScreen)
	if !ok {
		return nil
	}
	return socialKeys(stripInlineScripts(h.HeadHTML()))
}

func ogTags(og OG) []string {
	var out []string
	if og.Title != "" {
		out = append(out, fmt.Sprintf(`<meta property="og:title" content="%s">`,
			stdhtml.EscapeString(og.Title)))
	}
	if og.Description != "" {
		out = append(out, fmt.Sprintf(`<meta property="og:description" content="%s">`,
			stdhtml.EscapeString(og.Description)))
	}
	if og.Image != "" && isSafeHeadURL(og.Image) {
		out = append(out, fmt.Sprintf(`<meta property="og:image" content="%s">`,
			stdhtml.EscapeString(og.Image)))
	}
	if og.URL != "" && isSafeHeadURL(og.URL) {
		out = append(out, fmt.Sprintf(`<meta property="og:url" content="%s">`,
			stdhtml.EscapeString(og.URL)))
	}
	if og.Type != "" {
		out = append(out, fmt.Sprintf(`<meta property="og:type" content="%s">`,
			stdhtml.EscapeString(og.Type)))
	}
	if og.SiteName != "" {
		out = append(out, fmt.Sprintf(`<meta property="og:site_name" content="%s">`,
			stdhtml.EscapeString(og.SiteName)))
	}
	if og.Locale != "" {
		out = append(out, fmt.Sprintf(`<meta property="og:locale" content="%s">`,
			stdhtml.EscapeString(og.Locale)))
	}
	if og.Article != nil {
		out = append(out, ogArticleTags(og.Article)...)
	}
	return out
}

func ogArticleTags(a *OGArticle) []string {
	var out []string
	if a.PublishedTime != "" {
		out = append(out, fmt.Sprintf(`<meta property="article:published_time" content="%s">`,
			stdhtml.EscapeString(a.PublishedTime)))
	}
	if a.ModifiedTime != "" {
		out = append(out, fmt.Sprintf(`<meta property="article:modified_time" content="%s">`,
			stdhtml.EscapeString(a.ModifiedTime)))
	}
	if a.Author != "" {
		out = append(out, fmt.Sprintf(`<meta property="article:author" content="%s">`,
			stdhtml.EscapeString(a.Author)))
	}
	for _, tag := range a.Tags {
		if tag != "" {
			out = append(out, fmt.Sprintf(`<meta property="article:tag" content="%s">`,
				stdhtml.EscapeString(tag)))
		}
	}
	return out
}

func (ds *UIHost) hostHead() (rest string, social []string) {
	st := ds.cachedSiteHead()
	return st.hostRest, st.hostSocial
}

func splitSocialTags(head string) (rest string, social []string) {
	if len(socialKeys(head)) == 0 {
		return head, nil
	}
	seen := map[string]bool{}
	var b strings.Builder
	z := xhtml.NewTokenizer(strings.NewReader(head))
	for {
		tt := z.Next()
		raw := string(z.Raw())
		if tt == xhtml.StartTagToken || tt == xhtml.SelfClosingTagToken {
			if keys := socialKeys(raw); len(keys) > 0 {
				if !markRepeat(seen, keys) {
					social = append(social, raw)
				}
				separate(&b)
				continue
			}
		}
		b.WriteString(raw)
		if tt == xhtml.ErrorToken {
			return strings.TrimSpace(b.String()), social
		}
	}
}

func siteTagsNotOverridden(tags []string, screenHead string) []string {
	set := socialKeys(screenHead)
	expandTwitterOverrides(set)
	return tagsWithout(tags, set)
}

func expandTwitterOverrides(set map[string]bool) {
	if len(set) == 0 {
		return
	}
	for _, k := range []string{"title", "description", "image"} {
		if set["og:"+k] {
			set["twitter:"+k] = true
		}
	}
}

func siteTagsNotOverriddenWithKeys(tags []string, tagKeys []map[string]bool, set map[string]bool) []string {
	if len(tags) == 0 || len(set) == 0 {
		return tags
	}
	expandTwitterOverrides(set)
	out := make([]string, 0, len(tags))
	for i, t := range tags {
		if !setsAny(set, tagKeys[i]) {
			out = append(out, t)
		}
	}
	return out
}

func tagsWithout(tags []string, set map[string]bool) []string {
	if len(set) == 0 {
		return tags
	}
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		if !setsAny(set, socialKeys(t)) {
			out = append(out, t)
		}
	}
	return out
}

func socialKeys(head string) map[string]bool {
	if !mayHoldSocialKey(head) {
		return nil
	}
	return readSocialKeys(head)
}

func readSocialKeys(head string) map[string]bool {
	keys := map[string]bool{}
	z := xhtml.NewTokenizer(strings.NewReader(head))
	for {
		tt := z.Next()
		if tt == xhtml.ErrorToken {
			return keys
		}
		if tt != xhtml.StartTagToken && tt != xhtml.SelfClosingTagToken {
			continue
		}
		tok := z.Token()
		if tok.Data != "meta" {
			continue
		}
		for _, a := range tok.Attr {
			if k := strings.ToLower(strings.TrimSpace(a.Val)); (a.Key == "property" || a.Key == "name") && isSocialKey(k) {
				keys[k] = true
			}
		}
	}
}

func mayHoldSocialKey(head string) bool {
	if strings.IndexByte(head, '&') >= 0 {
		return true
	}
	for i, c := range []byte(head) {
		if c == ':' && (endsFold(head[:i], "og") || endsFold(head[:i], "tter") || endsFold(head[:i], "cle")) {
			return true
		}
	}
	return false
}

func endsFold(s, suffix string) bool {
	return len(s) >= len(suffix) && asciicase.EqualFold(s[len(s)-len(suffix):], suffix)
}

func markRepeat(seen, keys map[string]bool) bool {
	repeat := false
	for k := range keys {
		repeat = repeat || seen[k] && !repeatableOG(k)
		seen[k] = true
	}
	return repeat
}

func repeatableOG(k string) bool {
	for _, p := range []string{"og:image", "og:video", "og:audio", "og:locale:alternate", "article:tag", "article:author"} {
		if k == p || strings.HasPrefix(k, p+":") {
			return true
		}
	}
	return false
}

func isSocialKey(k string) bool {
	return strings.HasPrefix(k, "og:") || strings.HasPrefix(k, "twitter:") || strings.HasPrefix(k, "article:")
}

func setsAny(set, keys map[string]bool) bool {
	for k := range keys {
		if set[k] {
			return true
		}
		if parts := strings.SplitN(k, ":", 3); len(parts) == 3 {
			switch parts[1] {
			case "image", "video", "audio":
				if set[parts[0]+":"+parts[1]] {
					return true
				}
			}
		}
	}
	return false
}

func twitterTags(tc TwitterCard) []string {
	var out []string
	if tc.Card != "" {
		out = append(out, fmt.Sprintf(`<meta name="twitter:card" content="%s">`,
			stdhtml.EscapeString(tc.Card)))
	}
	if tc.Title != "" {
		out = append(out, fmt.Sprintf(`<meta name="twitter:title" content="%s">`,
			stdhtml.EscapeString(tc.Title)))
	}
	if tc.Description != "" {
		out = append(out, fmt.Sprintf(`<meta name="twitter:description" content="%s">`,
			stdhtml.EscapeString(tc.Description)))
	}
	if tc.Image != "" && isSafeHeadURL(tc.Image) {
		out = append(out, fmt.Sprintf(`<meta name="twitter:image" content="%s">`,
			stdhtml.EscapeString(tc.Image)))
	}
	if tc.Site != "" {
		out = append(out, fmt.Sprintf(`<meta name="twitter:site" content="%s">`,
			stdhtml.EscapeString(tc.Site)))
	}
	return out
}
