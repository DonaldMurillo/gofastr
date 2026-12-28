package main

import (
	"path"

	"strings"

	"github.com/DonaldMurillo/gofastr/core/lazyre"
)

var (
	docHref    = lazyre.Pattern{Expr: `href="([^"]*)"`}
	docSibling = lazyre.Pattern{Expr: `^[a-z0-9][a-z0-9-]*\.md$`}
)

const (
	docsContentDir = "framework/docs/content"
	repoBlobURL    = "https://github.com/DonaldMurillo/gofastr/blob/main/"
	repoTreeURL    = "https://github.com/DonaldMurillo/gofastr/tree/main/"
)

func siteDocLinks(html string) string        { return siteLinksFrom(docsContentDir, html) }
func siteDocHref(href string) (string, bool) { return siteHrefFrom(docsContentDir, href) }

func siteLinksFrom(base, html string) string {
	return docHref.ReplaceAllStringFunc(html, func(attr string) string {
		if to, ok := siteHrefFrom(base, docHref.FindStringSubmatch(attr)[1]); ok {
			return `href="` + to + `"`
		}
		return attr
	})
}

func siteHrefFrom(base, href string) (string, bool) {
	if href == "" || strings.HasPrefix(href, "/") || strings.HasPrefix(href, "#") || strings.Contains(href, ":") {
		return "", false
	}
	p, frag, _ := strings.Cut(href, "#")
	if frag != "" {
		frag = "#" + frag
	}
	file := path.Join(base, p)
	if file == ".." || strings.HasPrefix(file, "../") {
		return "", false
	}
	if dir, name := path.Split(file); dir == docsContentDir+"/" && docSibling.MatchString(name) {
		return docPagePath(strings.TrimSuffix(name, ".md")) + frag, true
	}
	if page, ok := projectPagePath(file); ok {
		return page + frag, true
	}
	if strings.HasSuffix(p, "/") {
		return repoTreeURL + file + frag, true
	}
	return repoBlobURL + file + frag, true
}
