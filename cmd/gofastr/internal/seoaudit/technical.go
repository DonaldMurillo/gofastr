package seoaudit

import (
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// All requests stay on the supplied origin, even when the site's canonical
// URLs name a production host and the audit is running on localhost.
type site struct {
	coverageDir string
	axe         bool
	base        string
	client      *http.Client
	origin      string
	prefix      string
	listed      map[string]bool
	sitemapOK   bool
	robotsOK    bool
	rules       []crawlRule
}

func newSite(raw string) (*site, error) {
	u, err := url.Parse(raw)
	if err != nil || !webURL(u) || u.Path != "" && u.Path != "/" {
		return nil, fmt.Errorf("use an HTTP(S) origin without credentials, path, query or fragment")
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
		b, err := s.get(path, 50<<20)
		var doc struct {
			XMLName xml.Name
			URLs    []string `xml:"url>loc"`
			Parts   []string `xml:"sitemap>loc"`
		}
		if err != nil || xml.Unmarshal(b, &doc) != nil {
			ok = false
			continue
		}
		locs := doc.URLs
		index := doc.XMLName.Local == "sitemapindex"
		if index && i == 0 {
			locs = doc.Parts
		} else if doc.XMLName.Local != "urlset" {
			ok = false
			continue
		}
		if len(locs) == 0 || len(locs) > 50000 {
			ok = false
		}
		for _, raw := range locs {
			u, err := url.Parse(strings.TrimSpace(raw))
			if err != nil || !webURL(u) {
				ok = false
				continue
			}
			origin := u.Scheme + "://" + u.Host
			if s.origin == "" {
				s.origin = origin
			}
			if !strings.EqualFold(origin, s.origin) {
				ok = false
				continue
			}
			p, underBase := strings.CutPrefix(pathOf(u), s.prefix)
			if !underBase || !strings.HasPrefix(p, "/") {
				ok = false
				continue
			}
			if index {
				files = append(files, p)
				continue
			}
			if s.listed[p] {
				ok = false
			}
			s.listed[p] = true
		}
	}
	return ok && len(s.listed) > 0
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
	var wildcard, hasAgent, directives, valid bool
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
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "sitemap":
			u, err := url.Parse(v)
			if err != nil || !webURL(u) || pathOf(u) != s.prefix+"/sitemap.xml" || s.origin != "" && !strings.EqualFold(u.Scheme+"://"+u.Host, s.origin) {
				return false
			}
		case "user-agent":
			if v == "" {
				return false
			}
			if directives {
				wildcard = false
				directives = false
			}
			hasAgent = true
			wildcard = wildcard || v == "*"
		case "allow", "disallow":
			if !hasAgent || v != "" && !strings.HasPrefix(v, "/") {
				return false
			}
			directives, valid = true, true
			if !wildcard || v == "" {
				continue
			}
			pattern := strings.ReplaceAll(regexp.QuoteMeta(strings.TrimSuffix(v, "$")), `\*`, ".*")
			if strings.HasSuffix(v, "$") {
				pattern += "$"
			}
			re, err := regexp.Compile("^" + pattern)
			if err != nil {
				return false
			}
			s.rules = append(s.rules, crawlRule{re, len(v), strings.EqualFold(strings.TrimSpace(key), "allow")})
		}
	}
	return valid
}

func (s *site) allowed(path string) bool {
	best, allowed := 0, true
	for _, r := range s.rules {
		if (r.length > best || r.length == best && r.allow) && r.re.MatchString(s.prefix+path) {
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
		for _, word := range strings.Fields(strings.ReplaceAll(strings.ToLower(v), ",", " ")) {
			if word == "noindex" || word == "none" {
				return true
			}
		}
	}
	return false
}
