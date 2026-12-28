package main

import (
	"path"

	"strings"

	"github.com/DonaldMurillo/gofastr/internal/lazyre"
)

// The docs corpus links the way GitHub and `gofastr docs` read it: a
// sibling doc as entity-declarations.md (a2a.md#tasks with an anchor),
// a repo file relative to framework/docs/content (../../../ROADMAP.md).
// On the site a sibling resolved to /docs/entity-declarations.md, the
// raw-markdown route, and on the static export, which has no .md paths,
// to a 404; a repo path resolved outside /docs entirely. siteDocLinks
// rewrites each relative href in a rendered doc: a sibling to its page
// (docPagePath: /docs/<slug>, or /philosophy and /get-started), and a repo
// file to its GitHub page. Every other href (a
// scheme, a root path, a bare anchor) is left as written.

// docHref matches an href attribute as core/markdown writes it.
var docHref = lazyre.Pattern{Expr: `href="([^"]*)"`}

// docSibling is a sibling doc's file name: the corpus's slug spelling.
var docSibling = lazyre.Pattern{Expr: `^[a-z0-9][a-z0-9-]*\.md$`}

const (
	docsContentDir = "framework/docs/content"
	repoBlobURL    = "https://github.com/DonaldMurillo/gofastr/blob/main/"
	repoTreeURL    = "https://github.com/DonaldMurillo/gofastr/tree/main/"
)

func siteDocLinks(html string) string { return siteLinksFrom(docsContentDir, html) }

// siteLinksFrom rewrites each relative href in html, read as relative to
// the repo directory base, to the site's spelling of it.
func siteLinksFrom(base, html string) string {
	return docHref.ReplaceAllStringFunc(html, func(attr string) string {
		href := docHref.FindStringSubmatch(attr)[1]
		if to, ok := siteHrefFrom(base, href); ok {
			return `href="` + to + `"`
		}
		return attr
	})
}

// siteDocHref is the site's spelling of a corpus href, and false for one
// the site serves as written.
func siteDocHref(href string) (string, bool) { return siteHrefFrom(docsContentDir, href) }

// siteHrefFrom is the site's spelling of an href written in a file under
// the repo directory base: a corpus doc is its page, a project document
// (ROADMAP.md, LICENSE) its page, and any other repo path its GitHub page.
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
