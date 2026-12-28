package static

import (
	"context"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func (b *Builder) writeLLMMD(locale exportLocale, res *Result, docs map[string]bool) error {
	ctx := coreapp.WithLinkBase(locale.ctx, b.BasePath)
	if locale.rule.Locales != nil {
		ctx = coreapp.WithLinkKeep(ctx, b.keepUnprefixed)
	}
	exported := map[string][]string{}
	for _, route := range b.Host.App.Routes() {
		if b.routeExcluded(route.Path) || route.RedirectTo != "" {
			continue
		}
		screen, ok := b.Host.App.Router.ScreenByPattern(route.Path)
		if !ok || screen.NoLLMMD {
			continue
		}
		written, err := b.writeRouteLLMMD(ctx, locale, route.Path, screen, res, docs)
		if err != nil {
			return err
		}
		if len(written) > 0 {
			exported[route.Path] = written
		}
	}
	indexMD := coreapp.AppLLMMDCtx(coreapp.WithExportedDocs(ctx, exported), b.Host.App)
	index := locale.path("/llm-pages.md")
	if err := b.writeGenerated(filepath.Join(b.OutDir, filepath.FromSlash(strings.TrimPrefix(index, "/"))), []byte(indexMD)); err != nil {
		return err
	}
	res.Assets = append(res.Assets, index)
	docs[strings.TrimPrefix(index, "/")] = true
	b.log("wrote %s index", index)
	return nil
}

func (b *Builder) writeRouteLLMMD(ctx context.Context, locale exportLocale, routePath string, screen *coreapp.Screen, res *Result, docs map[string]bool) ([]string, error) {
	var written []string
	for _, p := range locale.paths[routePath] {
		if _, redirected := b.Host.App.ResolveRedirect(p); redirected {
			continue
		}
		md, ok := b.renderLLMMDPath(ctx, routePath, screen, p)
		if !ok {
			continue
		}
		file := pathToLLMFile(locale.path(p))
		dst := filepath.Join(b.OutDir, file)
		if err := b.writeGenerated(dst, []byte(md)); err != nil {
			return nil, err
		}
		res.Assets = append(res.Assets, "/"+filepath.ToSlash(file))
		docs[filepath.ToSlash(file)] = true
		written = append(written, p)
		b.log("wrote llm.md for %s -> %s", p, dst)
	}
	return written, nil
}

func (b *Builder) renderLLMMDPath(ctx context.Context, routePath string, screen *coreapp.Screen, p string) (string, bool) {
	sctx, recorded := coreapp.TrackStatus(withPageRequest(ctx, p))
	doc, ok := coreapp.ScreenLLMMDForPath(sctx, b.Host.App, p)
	if doc.Err != nil {
		slog.Warn("static: skipped llm.md after a screen failure", "path", p)
		return "", false
	}
	if !ok {
		if _, _, resolves := b.Host.App.Router.Resolve(p); resolves {
			slog.Warn("static: skipped llm.md for a page that answers a status other than 200",
				"path", p, "status", http.StatusNotFound)
			return "", false
		}
		slog.Warn("static: expanded llm.md path does not resolve: writing withheld doc; check StaticPaths values against the route's constraints",
			"route", routePath, "path", p)
		return coreapp.ScreenLLMMDWithheld(screen), true
	}
	if !doc.Allowed && doc.Decision.Kind != coreapp.DecisionRenderAlt {
		slog.Warn("static: skipped llm.md for gated screen", "path", p)
		return "", false
	}
	if st := uihost.DocStatus(doc.Component, recorded()); st != 0 {
		slog.Warn("static: skipped llm.md for a page that answers a status other than 200",
			"path", p, "status", st)
		return "", false
	}
	return b.Host.LLMMDWithSEO(sctx, p, screen, doc), true
}

func withPageRequest(ctx context.Context, p string) context.Context {
	if coreapp.RequestFromContext(ctx) != nil {
		return ctx
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, coreapp.EscapeRoutePath(p), nil)
	if err != nil {
		return ctx
	}
	return coreapp.WithRequest(ctx, req)
}

func pathToLLMFile(p string) string {
	clean := strings.Trim(hostPath(p), "/")
	if clean == "" {
		return "llm.md"
	}
	return filepath.Join(clean, "llm.md")
}
