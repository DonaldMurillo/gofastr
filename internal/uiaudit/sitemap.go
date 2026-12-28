package uiaudit

import (
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// Sitemap is one parsed sitemap document: a URL set or an index of parts.
type Sitemap struct {
	XMLName xml.Name
	Pages   []string `xml:"url>loc"`
	Parts   []string `xml:"sitemap>loc"`
}

// ErrSitemapMissing is what a reader returns for a sitemap the app does not serve.
var ErrSitemapMissing = errors.New("sitemap not found")

// DiscoverSitemapPages returns the escaped path of every page /sitemap.xml
// lists, following an index into its parts. An app with no sitemap has one
// known page, "/"; any other failure is an error, never a shorter list.
func DiscoverSitemapPages(readSitemap func(path string) (Sitemap, error)) ([]string, error) {
	root, err := readSitemap("/sitemap.xml")
	if errors.Is(err, ErrSitemapMissing) {
		return []string{"/"}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sitemap /sitemap.xml: %w", err)
	}
	locations := root.Pages
	switch root.XMLName.Local {
	case "urlset":
	case "sitemapindex":
		if locations, err = sitemapPartPages(readSitemap, root.Parts); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("sitemap /sitemap.xml: expected a URL set or sitemap index, got %q", root.XMLName.Local)
	}
	var pages []string
	for _, loc := range locations {
		if p, ok := sitemapPagePath(loc); ok {
			pages = append(pages, p)
		}
	}
	if len(pages) == 0 {
		return nil, fmt.Errorf("sitemap /sitemap.xml: no page URLs found")
	}
	return dedupe(pages), nil
}

// sitemapPartPages reads each part of an index once and returns the locations they list.
func sitemapPartPages(readSitemap func(path string) (Sitemap, error), parts []string) ([]string, error) {
	var paths, locations []string
	for _, loc := range parts {
		part, err := url.Parse(strings.TrimSpace(loc))
		if err != nil || !strings.HasPrefix(part.Path, "/") {
			return nil, fmt.Errorf("invalid sitemap part location %q", loc)
		}
		paths = append(paths, part.RequestURI())
	}
	for _, path := range dedupe(paths) {
		doc, err := readSitemap(path)
		if err != nil {
			return nil, fmt.Errorf("sitemap part %s: %w", path, err)
		}
		if doc.XMLName.Local != "urlset" {
			return nil, fmt.Errorf("sitemap part %s: expected a URL set, got %s", path, doc.XMLName.Local)
		}
		locations = append(locations, doc.Pages...)
	}
	return locations, nil
}

// sitemapPagePath returns the escaped path of a page location with its query, since a page's own state lives
// there, or false for one that names no page.
func sitemapPagePath(loc string) (string, bool) {
	loc = strings.TrimSpace(loc)
	u, err := url.Parse(loc)
	if err != nil {
		return "", false
	}
	absolute := (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != ""
	local := u.Scheme == "" && strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//")
	page := cmp.Or(u.EscapedPath(), "/")
	if u.RawQuery != "" {
		page += "?" + u.RawQuery
	}
	return page, absolute || local
}

// dedupe keeps the first of each value, in order.
func dedupe(values []string) []string {
	seen := map[string]bool{}
	return slices.DeleteFunc(values, func(v string) bool {
		again := seen[v]
		seen[v] = true
		return again
	})
}

// ParseSitemap decodes one sitemap document.
func ParseSitemap(source []byte) (Sitemap, error) {
	var doc Sitemap
	err := xml.Unmarshal(source, &doc)
	return doc, err
}

// maxSitemapBytes is the sitemap protocol's limit for one file.
const maxSitemapBytes = 50 << 20

// httpSitemapReader reads sitemap documents from baseURL with client.
func httpSitemapReader(ctx context.Context, client *http.Client, baseURL string) func(path string) (Sitemap, error) {
	return func(path string) (Sitemap, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
		if err != nil {
			return Sitemap{}, err
		}
		want := req.URL.RequestURI()
		resp, err := client.Do(req)
		if err != nil {
			return Sitemap{}, err
		}
		defer resp.Body.Close()
		if got := resp.Request.URL.RequestURI(); got != want {
			return Sitemap{}, fmt.Errorf("redirected to %s", got)
		}
		switch resp.StatusCode {
		case http.StatusOK:
		case http.StatusNotFound, http.StatusGone:
			return Sitemap{}, fmt.Errorf("HTTP %d: %w", resp.StatusCode, ErrSitemapMissing)
		default:
			return Sitemap{}, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxSitemapBytes+1))
		if err != nil {
			return Sitemap{}, err
		}
		if len(body) > maxSitemapBytes {
			return Sitemap{}, fmt.Errorf("larger than %d MiB, the sitemap protocol's limit", maxSitemapBytes>>20)
		}
		return ParseSitemap(body)
	}
}
