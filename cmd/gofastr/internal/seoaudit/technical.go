package seoaudit

import (
	"cmp"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/netguard"
)

// All requests stay on the supplied origin, even when the site's canonical
// URLs name a production host and the audit is running on localhost.
type site struct {
	coverageDir string
	base        string
	client      *http.Client
	origin      string
	prefix      string
	listed      map[string]bool
	sitemapOK   bool
	robotsOK    bool
	rules       []crawlRule
	googleRules []crawlRule
}

func newSite(raw string) (*site, error) {
	u, err := url.Parse(raw)
	if err != nil || !webURL(u) || u.Path != "" && u.Path != "/" {
		return nil, fmt.Errorf("use an HTTP(S) origin without credentials, path, query or fragment")
	}
	u.Host = strings.ToLower(u.Host)
	if u.Scheme == "https" && u.Port() == "443" || u.Scheme == "http" && u.Port() == "80" {
		u.Host = strings.TrimSuffix(u.Host, ":"+u.Port())
	}
	return &site{base: u.Scheme + "://" + u.Host, listed: map[string]bool{}, client: &http.Client{
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func webURL(u *url.URL) bool {
	return (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

func pathOf(u *url.URL) string {
	if u.Path == "" {
		return "/"
	}
	return u.EscapedPath()
}

func (s *site) get(path string, limit int64) ([]byte, error) {
	resp, err := s.client.Get(s.base + path)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s returned HTTP %d", path, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, limit)
	}
	return b, err
}

// sitemap reads both ordinary URL sets and the sitemap indexes GoFastr
// produces for larger sites. Never treat a part as an HTML page.
func (s *site) sitemap() bool {
	files := []string{"/sitemap.xml"}
	seen := map[string]bool{}
	ok := true
	for i := 0; i < len(files); i++ {
		path := files[i]
		if seen[path] || i > 50000 {
			return false
		}
		seen[path] = true
		parts, valid := s.readSitemap(path, i == 0)
		ok = ok && valid
		files = append(files, parts...)
	}
	return ok && len(s.listed) > 0
}

func (s *site) mapPath(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !webURL(u) {
		return "", false
	}
	origin := u.Scheme + "://" + u.Host
	if s.origin == "" {
		s.origin = origin
	}
	if !strings.EqualFold(origin, s.origin) {
		return "", false
	}
	p, underBase := strings.CutPrefix(pathOf(u), s.prefix)
	if !underBase || !strings.HasPrefix(p, "/") {
		return "", false
	}
	return p, true
}

func (s *site) readSitemap(path string, first bool) ([]string, bool) {
	var parts []string
	ok := true
	b, err := s.get(path, 50<<20)
	var doc struct {
		XMLName xml.Name
		URLs    []string `xml:"url>loc"`
		Parts   []string `xml:"sitemap>loc"`
	}
	if err != nil || xml.Unmarshal(b, &doc) != nil {
		return nil, false
	}
	locs := doc.URLs
	index := doc.XMLName.Local == "sitemapindex"
	if index && first {
		locs = doc.Parts
	} else if doc.XMLName.Local != "urlset" {
		return nil, false
	}
	if len(locs) == 0 || len(locs) > 50000 {
		ok = false
	}
	for _, raw := range locs {
		p, valid := s.mapPath(raw)
		if !valid {
			ok = false
			continue
		}
		if index {
			parts = append(parts, p)
			continue
		}
		if s.listed[p] {
			ok = false
		}
		s.listed[p] = true
	}
	return parts, ok
}

type crawlRule struct {
	re     *regexp.Regexp
	length int
	allow  bool
}

// Read the generic crawler groups, including consecutive User-agent lines.
// Longest match wins, with Allow breaking ties.
func (s *site) robots() bool {
	b, err := s.get("/robots.txt", 500<<10)
	if err != nil {
		return false
	}
	var group robotsGroup
	for _, line := range strings.Split(strings.TrimPrefix(string(b), "\ufeff"), "\n") {
		line, _, _ = strings.Cut(line, "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, v, ok := strings.Cut(line, ":")
		if !ok {
			return false
		}
		v = strings.TrimSpace(v)
		if !group.directive(s, key, v) {
			return false
		}
	}
	return group.valid
}

type robotsGroup struct{ directives, wildcard, google, valid, hasAgent bool }

func (g *robotsGroup) directive(s *site, key, v string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "sitemap":
		return s.validMapURL(v)
	case "user-agent":
		if v == "" {
			return false
		}
		if g.directives {
			g.wildcard, g.google = false, false
			g.directives = false
		}
		g.hasAgent = true
		g.wildcard = g.wildcard || v == "*"
		g.google = g.google || strings.EqualFold(v, "googlebot")
	case "allow", "disallow":
		if !g.hasAgent || v != "" && !strings.HasPrefix(v, "/") {
			return false
		}
		g.directives, g.valid = true, true
		if (!g.wildcard && !g.google) || v == "" {
			return true
		}
		return s.addRule(key, v, *g)
	}
	return true
}

var robotsEscape = regexp.MustCompile(`%[0-9A-Fa-f]{2}|[^\x21-\x7e]`)

// RFC 9309 section 2.2.2 compares escaped octets except for unreserved
// ASCII. Keep escaped delimiters distinct from slashes and rule operators.
func robotsPath(path string) string {
	return robotsEscape.ReplaceAllStringFunc(path, func(token string) string {
		if token[0] != '%' {
			return url.PathEscape(token)
		}
		value, _ := url.PathUnescape(token)
		if strings.Contains("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-._~", value) {
			return value
		}
		return strings.ToUpper(token)
	})
}

func (s *site) addRule(key, v string, group robotsGroup) bool {
	v = robotsPath(v)
	pattern := strings.ReplaceAll(regexp.QuoteMeta(strings.TrimSuffix(v, "$")), `\*`, ".*")
	if strings.HasSuffix(v, "$") {
		pattern += "$"
	}
	re, err := regexp.Compile("^" + pattern)
	if err != nil {
		return false
	}
	rule := crawlRule{re, len(v), strings.EqualFold(strings.TrimSpace(key), "allow")}
	if group.wildcard {
		s.rules = append(s.rules, rule)
	}
	if group.google {
		s.googleRules = append(s.googleRules, rule)
	}
	return true
}

func (s *site) allowed(path string) bool {
	path = robotsPath(s.prefix + path)
	return allowsPath(s.rules, path) && allowsPath(s.googleRules, path)
}

func allowsPath(rules []crawlRule, path string) bool {
	best, allowed := 0, true
	for _, r := range rules {
		if (r.length > best || r.length == best && r.allow) && r.re.MatchString(path) {
			best, allowed = r.length, r.allow
		}
	}
	return allowed
}

func (s *site) canonical(path string, links []string) bool {
	if len(links) != 1 {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(links[0]))
	return err == nil && webURL(u) && pathOf(u) == s.prefix+path && (s.origin == "" || strings.EqualFold(u.Scheme+"://"+u.Host, s.origin))
}

func noIndex(values []string) bool {
	for _, v := range values {
		for line := range strings.SplitSeq(v, "\n") {
			if blocksIndexing(strings.ToLower(line)) {
				return true
			}
		}
	}
	return false
}

func blocksIndexing(line string) bool {
	applies := true
	for field := range strings.SplitSeq(line, ",") {
		name, value, scoped := strings.Cut(field, ":")
		if scoped {
			switch strings.TrimSpace(name) {
			case "max-snippet", "max-image-preview", "max-video-preview", "unavailable_after":
				continue
			case "googlebot", "*":
				applies = true
			default:
				applies = false
			}
			field = value
		}
		if !applies || strings.Contains(field, ":") {
			continue
		}
		for _, word := range strings.Fields(field) {
			if word == "noindex" || word == "none" {
				return true
			}
		}
	}
	return false
}

func (s *site) validMapURL(v string) bool {
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	own, err := url.Parse(cmp.Or(s.origin, s.base))
	if err != nil {
		return false
	}
	sameOrigin := strings.EqualFold(u.Scheme+"://"+u.Host, own.Scheme+"://"+own.Host)
	if strings.EqualFold(u.Hostname(), own.Hostname()) && pathOf(u) == s.prefix+"/sitemap.xml" {
		return sameOrigin && webURL(u)
	}
	return sameOrigin || !netguard.IsLoopbackAuthority(u.Host)
}
