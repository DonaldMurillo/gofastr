package uihost

import (
	"context"
	"fmt"
	stdhtml "html"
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

type socialTag struct {
	html string
	keys []string
}

type parsedHostHead struct {
	rest           string
	siteDescTag    string
	siteDescText   string
	siteSocial     []socialTag
	siteSocialKeys map[string]bool
	hasOG          bool
	hasTwitter     bool
}

func (ds *UIHost) parsedHost() *parsedHostHead {
	ds.headCacheOnce.Do(func() {
		ds.headCache = buildParsedHostHead(ds.headHTML, ds.siteDescription, ds.socialTags)
	})
	return &ds.headCache
}

func buildParsedHostHead(headHTML, siteDescription string, configuredSocial []string) parsedHostHead {
	scrubbed := stripInlineScripts(headHTML)
	rest, hostDescTag := scanDescriptions(scrubbed, 0)
	rest, hostSocialRaw := splitSocialTags(rest)

	siteDescTag := hostDescTag
	if siteDescTag == "" && siteDescription != "" {
		siteDescTag = fmt.Sprintf(`<meta name="description" content="%s">`, stdhtml.EscapeString(siteDescription))
	}
	siteDescText := ""
	if siteDescTag != "" {
		siteDescText = metaContent(siteDescTag)
	}
	hostSocial, hostSocialKeys := parseSocialTags(hostSocialRaw)
	siteSocial, siteSocialKeys := mergeSiteSocialTags(configuredSocial, hostSocial, hostSocialKeys)
	return parsedHostHead{
		rest:           rest,
		siteDescTag:    siteDescTag,
		siteDescText:   siteDescText,
		siteSocial:     siteSocial,
		siteSocialKeys: siteSocialKeys,
		hasOG:          hasKind(siteSocialKeys, "og:"),
		hasTwitter:     hasKind(siteSocialKeys, "twitter:"),
	}
}

func parseSocialTags(raws []string) ([]socialTag, map[string]bool) {
	allKeys := map[string]bool{}
	tags := make([]socialTag, 0, len(raws))
	for _, raw := range raws {
		ks := socialKeys(raw)
		keyList := make([]string, 0, len(ks))
		for k := range ks {
			allKeys[k] = true
			keyList = append(keyList, k)
		}
		tags = append(tags, socialTag{html: raw, keys: keyList})
	}
	return tags, allKeys
}

func mergeSiteSocialTags(configured []string, hostSocial []socialTag, hostKeys map[string]bool) ([]socialTag, map[string]bool) {
	siteSocial := make([]socialTag, 0, len(configured)+len(hostSocial))
	siteKeys := map[string]bool{}
	for _, raw := range configured {
		ks := socialKeys(raw)
		if len(hostKeys) > 0 && setsAny(hostKeys, ks) {
			continue
		}
		keyList := make([]string, 0, len(ks))
		for k := range ks {
			siteKeys[k] = true
			keyList = append(keyList, k)
		}
		siteSocial = append(siteSocial, socialTag{html: raw, keys: keyList})
	}
	for _, st := range hostSocial {
		for _, k := range st.keys {
			siteKeys[k] = true
		}
		siteSocial = append(siteSocial, st)
	}
	return siteSocial, siteKeys
}

func (ds *UIHost) siteDescriptionTag() string {
	return ds.parsedHost().siteDescTag
}

func (ds *UIHost) siteDescriptionText() string {
	return ds.parsedHost().siteDescText
}

func metaContent(tag string) string {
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

func (ds *UIHost) appTitle() string { return textsafe.StripInvisible(ds.appName()) }

func shareTagWithKey(field, text string, own bool, page, site map[string]bool, siteHasOG, siteHasTwitter bool) (tag, key string) {
	attr, prefix := "property", "og:"
	hasOG := siteHasOG || hasKind(page, "og:")
	if !hasOG {
		attr, prefix = "name", "twitter:"
		if !siteHasTwitter && !hasKind(page, "twitter:") {
			return "", ""
		}
	}
	key = prefix + field
	if text == "" || page[key] || !own && site[key] {
		return "", ""
	}
	return fmt.Sprintf(`<meta %s="%s" content="%s">`, attr, key, stdhtml.EscapeString(text)), key
}

func hasKind(keys map[string]bool, prefix string) bool {
	for k := range keys {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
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
	if h, ok := src.(SEOScreen); ok {
		return socialKeys(stripInlineScripts(h.HeadHTML()))
	}
	return nil
}

func appendMeta(out []string, attr, key, value string) []string {
	if value == "" {
		return out
	}
	return append(out, fmt.Sprintf(`<meta %s="%s" content="%s">`, attr, key, stdhtml.EscapeString(value)))
}

func appendSafeMetaURL(out []string, attr, key, raw string) []string {
	if raw == "" || !isSafeHeadURL(raw) {
		return out
	}
	return appendMeta(out, attr, key, raw)
}

func appendMetaPairs(out []string, attr string, pairs [][2]string) []string {
	for _, p := range pairs {
		out = appendMeta(out, attr, p[0], p[1])
	}
	return out
}

func appendSocialMeta(out []string, keys map[string]bool, attr, key, value string) []string {
	if value == "" {
		return out
	}
	if keys != nil {
		keys[key] = true
	}
	return append(out, fmt.Sprintf(`<meta %s="%s" content="%s">`, attr, key, stdhtml.EscapeString(value)))
}

func appendSafeSocialURL(out []string, keys map[string]bool, attr, key, raw string) []string {
	if raw == "" || !isSafeHeadURL(raw) {
		return out
	}
	return appendSocialMeta(out, keys, attr, key, raw)
}

func appendSocialMetaPairs(out []string, keys map[string]bool, attr string, pairs [][2]string) []string {
	for _, p := range pairs {
		out = appendSocialMeta(out, keys, attr, p[0], p[1])
	}
	return out
}

func ogTags(og OG) []string {
	return ogTagsWithKeys(og, nil)
}

func ogTagsWithKeys(og OG, keys map[string]bool) []string {
	out := appendSocialMetaPairs(nil, keys, "property", [][2]string{{"og:title", og.Title}, {"og:description", og.Description}})
	out = appendSafeSocialURL(out, keys, "property", "og:image", og.Image)
	out = appendSafeSocialURL(out, keys, "property", "og:url", og.URL)
	out = appendSocialMetaPairs(out, keys, "property", [][2]string{{"og:type", og.Type}, {"og:site_name", og.SiteName}, {"og:locale", og.Locale}})
	if og.Article != nil {
		out = append(out, ogArticleTagsWithKeys(og.Article, keys)...)
	}
	return out
}

func ogArticleTagsWithKeys(a *OGArticle, keys map[string]bool) []string {
	out := appendSocialMetaPairs(nil, keys, "property", [][2]string{
		{"article:published_time", a.PublishedTime},
		{"article:modified_time", a.ModifiedTime},
		{"article:author", a.Author},
	})
	for _, tag := range a.Tags {
		out = appendSocialMeta(out, keys, "property", "article:tag", tag)
	}
	return out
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

func pageOverridesKey(k string, pageKeys map[string]bool, extra1, extra2 string) bool {
	if pageKeys[k] || (extra1 != "" && k == extra1) || (extra2 != "" && k == extra2) {
		return true
	}
	switch k {
	case "twitter:title":
		return pageKeys["og:title"] || extra1 == "og:title" || extra2 == "og:title"
	case "twitter:description":
		return pageKeys["og:description"] || extra1 == "og:description" || extra2 == "og:description"
	case "twitter:image":
		return pageKeys["og:image"] || extra1 == "og:image" || extra2 == "og:image"
	}
	return false
}

func siteTagOverridden(tagKeys []string, pageKeys map[string]bool, extra1, extra2 string) bool {
	if len(pageKeys) == 0 && extra1 == "" && extra2 == "" {
		return false
	}
	for _, k := range tagKeys {
		if pageOverridesKey(k, pageKeys, extra1, extra2) {
			return true
		}
		if parts := strings.SplitN(k, ":", 3); len(parts) == 3 {
			switch parts[1] {
			case "image", "video", "audio":
				if pageOverridesKey(parts[0]+":"+parts[1], pageKeys, extra1, extra2) {
					return true
				}
			}
		}
	}
	return false
}

func siteTagsNotOverridden(tags []string, screenHead string) []string {
	set := socialKeys(screenHead)
	for _, k := range []string{"title", "description", "image"} {
		if set["og:"+k] {
			set["twitter:"+k] = true
		}
	}
	return tagsWithout(tags, set)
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
	return twitterTagsWithKeys(tc, nil)
}

func twitterTagsWithKeys(tc TwitterCard, keys map[string]bool) []string {
	out := appendSocialMetaPairs(nil, keys, "name", [][2]string{
		{"twitter:card", tc.Card}, {"twitter:title", tc.Title}, {"twitter:description", tc.Description},
	})
	out = appendSafeSocialURL(out, keys, "name", "twitter:image", tc.Image)
	return appendSocialMeta(out, keys, "name", "twitter:site", tc.Site)
}
