package static

import (
	"context"
	"errors"
	"fmt"
	stdhtml "html"
	"io/fs"
	"log/slog"
	"path"
	"path/filepath"
	"strings"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/i18n"
)

type exportRedirect struct{ from, target string }

type redirectDirs map[string]string

func planRedirectDirs(locales []exportLocale, redirects []exportRedirect) redirectDirs {
	dirs := make(redirectDirs)
	for _, redirect := range redirects {
		for _, locale := range locales {
			from := locale.path(redirect.from)
			for dir := path.Dir(redirectFile(from)); dir != "."; dir = path.Dir(dir) {
				key := foldPath(dir)
				if _, exists := dirs[key]; exists {
					break
				}
				dirs[key] = from
			}
		}
	}
	return dirs
}

func redirectFile(from string) string {
	return filepath.ToSlash(pathToFile(coreapp.RoutePath(from)))
}

func (dirs redirectDirs) checkFile(rel, kind string) error {
	if len(dirs) == 0 {
		return nil
	}
	if from, ok := dirs[foldPath(rel)]; ok {
		return fmt.Errorf("static: redirect source %q conflicts with %s file %q; move the file or change the redirect source", from, kind, "/"+rel)
	}
	return nil
}

func (b *Builder) exportRedirects() []exportRedirect {
	var redirects []exportRedirect
	for _, route := range b.Host.App.Routes() {
		if route.RedirectTo == "" {
			continue
		}
		if b.routeExcluded(route.Path) {
			b.log("skipped excluded redirect %s", route.Path)
			continue
		}
		if strings.Contains(route.Path, ":") {
			slog.Warn("static: skipped pattern redirect: a static host cannot match a pattern, so its URLs answer the export's 404 page; the live server keeps redirecting them",
				"from", route.Path, "to", route.RedirectTo)
			continue
		}
		target, ok := b.Host.App.ResolveRedirect(route.Path)
		if !ok {
			slog.Warn("static: skipped redirect whose chain does not end", "from", route.Path)
			continue
		}
		redirects = append(redirects, exportRedirect{from: route.Path, target: target})
	}
	return redirects
}

func (b *Builder) writeRedirects(locales []exportLocale, redirects []exportRedirect, pages map[string]bool, rendered *fileSet, owner map[string]string) error {
	var rules strings.Builder
	for _, redirect := range redirects {
		for _, locale := range locales {
			from, to := locale.path(redirect.from), redirect.target
			if locale.rule.Prefix != "" {
				to = b.localeTarget(locale.set, locale.tag, to)
			}
			href := b.redirectHref(to, pages)
			rel := redirectFile(from)
			if prev, dup := owner[foldPath(rel)]; dup {
				return fmt.Errorf("static: pages %q and %q both export to %s; give one of them another path", prev, from, rel)
			}
			owner[foldPath(rel)] = from
			dst := filepath.Join(b.OutDir, filepath.FromSlash(rel))
			if err := b.writeGenerated(dst, []byte(redirectPage(locale.ctx, href, b.policy()))); err != nil {
				return err
			}
			rendered.add(rel)
			fmt.Fprintf(&rules, "%s %s 308\n", urlBytesEscaper(b.BasePath+from), href)
			b.log("redirect %s -> %s", from, href)
		}
	}
	dst := filepath.Join(b.OutDir, "_redirects")
	if rules.Len() == 0 {
		if err := removeUnder(b.OutDir, dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("static: remove stale _redirects: %w", err)
		}
		return nil
	}
	if err := b.writeGenerated(dst, []byte(rules.String())); err != nil {
		return err
	}
	rendered.add("_redirects")
	return nil
}

func (b *Builder) localeTarget(locales i18n.PathLocales, tag, target string) string {
	p := target
	if i := strings.IndexAny(target, "?#"); i >= 0 {
		p = target[:i]
	}
	if t, _ := locales.Split(p); t != "" || b.keepUnprefixed(p) {
		return target
	}
	return locales.Path(tag, target)
}

func (b *Builder) redirectHref(target string, pages map[string]bool) string {
	p, rest := target, ""
	if i := strings.IndexAny(target, "?#"); i >= 0 {
		p, rest = target[:i], target[i:]
	}
	if pages[p] || (!strings.HasSuffix(p, "/") && pages[p+"/"]) {
		p = slashed(p)
	}
	return urlBytesEscaper(b.BasePath + p + rest)
}

func urlBytesEscaper(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if c := s[i]; c <= 0x20 || c == 0x7f {
			fmt.Fprintf(&out, "%%%02X", c)
			continue
		}
		out.WriteByte(s[i])
	}
	return out.String()
}

func redirectPage(ctx context.Context, href, policy string) string {
	lang := i18n.FromContext(ctx).Tag
	if lang == "" {
		lang = "en"
	}
	safe := urlsafe.CleanAnchor(href)
	if safe == "" {
		safe = "#"
	}
	h := stdhtml.EscapeString(safe)
	page := "<!doctype html>\n" +
		"<html lang=\"" + stdhtml.EscapeString(lang) + "\">\n" +
		"<head>\n" +
		"<meta charset=\"utf-8\">\n" +
		"<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n" +
		"<meta http-equiv=\"refresh\" content=\"0; url=" + h + "\">\n" +
		"<meta name=\"robots\" content=\"noindex\">\n" +
		"<link rel=\"canonical\" href=\"" + h + "\">\n" +
		"<title>" + stdhtml.EscapeString(pageRedirectTitle.Text(ctx)) + "</title>\n" +
		"</head>\n" +
		"<body>\n" +
		"<p><a href=\"" + h + "\">" + stdhtml.EscapeString(pageRedirectLink.Text(ctx)) + "</a></p>\n" +
		"</body>\n" +
		"</html>\n"
	return applyStaticCSP(page, policy)
}
