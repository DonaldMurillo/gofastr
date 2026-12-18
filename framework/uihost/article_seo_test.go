package uihost

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/seo"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// screenArticleComp declares itself an article via ScreenArticle only; the
// framework supplies the <article> wrapper + Article JSON-LD + og:type.
type screenArticleComp struct{}

func (*screenArticleComp) Render() render.HTML {
	return render.Raw("<h1>Hello</h1><p>The body.</p>")
}
func (*screenArticleComp) ScreenArticle() app.ArticleMeta {
	return app.ArticleMeta{
		Headline:      "Hello World",
		Author:        "Ada Lovelace",
		DatePublished: "2026-08-01T00:00:00Z",
		Description:   "A post.",
	}
}

func TestScreenArticleSynthesizesMetadata(t *testing.T) {
	a := app.NewApp("art")
	a.Register("/post", &screenArticleComp{}, nil)
	ds := New(a)

	req := httptest.NewRequest("GET", "/post", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)
	body := withoutPageMetadataMarkers(w.Body.String())

	for name, want := range map[string]string{
		"<article> wrapper":      "<article>",
		"Article JSON-LD @type":  `"@type":"Article"`,
		"headline":               `"headline":"Hello World"`,
		"author as Person":       `"@type":"Person"`,
		"author name":            `"name":"Ada Lovelace"`,
		"datePublished":          `"datePublished":"2026-08-01T00:00:00Z"`,
		"description":            `"description":"A post."`,
		"og:type article":        `<meta property="og:type" content="article">`,
		"og:title from headline": `<meta property="og:title" content="Hello World">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("%s: missing %q in body", name, want)
		}
	}
}

// An explicit ScreenSchema Article wins; the synthesized one is NOT added
// on top (no duplicate JSON-LD block).
type articleWithSchemaComp struct{}

func (*articleWithSchemaComp) Render() render.HTML { return render.Raw("<p>x</p>") }
func (*articleWithSchemaComp) ScreenArticle() app.ArticleMeta {
	return app.ArticleMeta{Headline: "From Meta"}
}
func (*articleWithSchemaComp) ScreenSchema(ctx context.Context) []seo.Thing {
	a := seo.NewArticle()
	a.Headline = "From Schema"
	return []seo.Thing{a}
}

func TestScreenArticleDoesNotDuplicateSchema(t *testing.T) {
	a := app.NewApp("dup")
	a.Register("/p", &articleWithSchemaComp{}, nil)
	ds := New(a)

	req := httptest.NewRequest("GET", "/p", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)
	body := withoutPageMetadataMarkers(w.Body.String())

	if c := strings.Count(body, `"@type":"Article"`); c != 1 {
		t.Errorf("expected exactly 1 Article JSON-LD (explicit ScreenSchema wins), got %d", c)
	}
	if !strings.Contains(body, `"headline":"From Schema"`) {
		t.Errorf("expected the explicit Schema headline to win")
	}
	if strings.Contains(body, `"headline":"From Meta"`) {
		t.Errorf("synthesized Article should NOT duplicate the explicit one")
	}
}

type articleWithPointerSchemaComp struct {
	article *seo.Article
}

func (*articleWithPointerSchemaComp) Render() render.HTML { return render.Raw("<p>x</p>") }
func (*articleWithPointerSchemaComp) ScreenArticle() app.ArticleMeta {
	return app.ArticleMeta{Headline: "From Meta"}
}
func (c *articleWithPointerSchemaComp) ScreenSchema(ctx context.Context) []seo.Thing {
	return []seo.Thing{c.article}
}

type asArticleWithPointerBundleComp struct {
	article *seo.Article
}

func (*asArticleWithPointerBundleComp) Render() render.HTML { return render.Raw("<p>x</p>") }
func (*asArticleWithPointerBundleComp) ScreenTitle(ctx context.Context) string {
	return "From Title"
}
func (c *asArticleWithPointerBundleComp) ScreenSEO(ctx context.Context) SEO {
	return SEO{Schema: []seo.Thing{c.article}}
}

func TestScreenArticleDoesNotDuplicatePointerSchema(t *testing.T) {
	explicit := seo.NewArticle()
	explicit.Headline = "From Pointer Schema"

	t.Run("ScreenArticle with ScreenSchema pointer", func(t *testing.T) {
		a := app.NewApp("ptr-dup")
		a.Register("/p", &articleWithPointerSchemaComp{article: &explicit}, nil)
		ds := New(a)

		req := httptest.NewRequest("GET", "/p", nil)
		w := httptest.NewRecorder()
		ds.ServeHTTP(w, req)
		body := withoutPageMetadataMarkers(w.Body.String())

		if c := strings.Count(body, `"@type":"Article"`); c != 1 {
			t.Errorf("expected exactly 1 Article JSON-LD (explicit *seo.Article wins), got %d", c)
		}
		if !strings.Contains(body, `"headline":"From Pointer Schema"`) {
			t.Errorf("expected the explicit *seo.Article headline to win")
		}
		if strings.Contains(body, `"headline":"From Meta"`) {
			t.Errorf("synthesized Article should NOT duplicate the explicit *seo.Article")
		}
	})

	t.Run("AsArticle with ScreenSEO pointer", func(t *testing.T) {
		a := app.NewApp("ptr-bundle-dup")
		a.Register("/p", &asArticleWithPointerBundleComp{article: &explicit}, nil, app.AsArticle())
		ds := New(a)

		req := httptest.NewRequest("GET", "/p", nil)
		w := httptest.NewRecorder()
		ds.ServeHTTP(w, req)
		body := withoutPageMetadataMarkers(w.Body.String())

		if c := strings.Count(body, `"@type":"Article"`); c != 1 {
			t.Errorf("expected exactly 1 Article JSON-LD (explicit *seo.Article wins), got %d", c)
		}
		if !strings.Contains(body, `"headline":"From Pointer Schema"`) {
			t.Errorf("expected the explicit *seo.Article headline to win")
		}
		if strings.Contains(body, `"headline":"From Title"`) {
			t.Errorf("synthesized Article should NOT duplicate the explicit *seo.Article")
		}
	})

	t.Run("typed nil *seo.Article still synthesizes", func(t *testing.T) {
		a := app.NewApp("ptr-nil")
		a.Register("/p", &articleWithPointerSchemaComp{article: nil}, nil)
		ds := New(a)

		req := httptest.NewRequest("GET", "/p", nil)
		w := httptest.NewRecorder()
		ds.ServeHTTP(w, req)
		body := withoutPageMetadataMarkers(w.Body.String())

		if c := strings.Count(body, `"@type":"Article"`); c != 1 {
			t.Errorf("expected 1 synthesized Article JSON-LD for typed-nil *seo.Article, got %d", c)
		}
		if !strings.Contains(body, `"headline":"From Meta"`) {
			t.Errorf("expected synthesized Article headline for typed-nil *seo.Article")
		}
	})
}

// Explicit ScreenSEO OG values are preserved. The article synthesis only
// fills empty fields (Type stays "website", Title stays custom).
type articleWithOGComp struct{}

func (*articleWithOGComp) Render() render.HTML { return render.Raw("<p>x</p>") }
func (*articleWithOGComp) ScreenArticle() app.ArticleMeta {
	return app.ArticleMeta{Headline: "From Meta", Description: "From Meta Desc"}
}
func (*articleWithOGComp) ScreenSEO(ctx context.Context) SEO {
	return SEO{OG: &OG{Type: "website", Title: "Custom Title"}}
}

func TestScreenArticlePreservesExplicitOG(t *testing.T) {
	a := app.NewApp("og")
	a.Register("/p", &articleWithOGComp{}, nil)
	ds := New(a)

	req := httptest.NewRequest("GET", "/p", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)
	body := withoutPageMetadataMarkers(w.Body.String())

	if !strings.Contains(body, `<meta property="og:type" content="website">`) {
		t.Errorf("explicit og:type=website must be preserved, got:\n%s", body)
	}
	if strings.Contains(body, `og:type" content="article"`) {
		t.Errorf("og:type must NOT be overridden to article")
	}
	if !strings.Contains(body, `<meta property="og:title" content="Custom Title">`) {
		t.Errorf("explicit og:title must be preserved, got:\n%s", body)
	}
}

// asArticlePlainComp is a NORMAL screen, just a title and a description,
// no article interface. Registered with app.AsArticle(), it becomes an
// article whose JSON-LD headline + og:title come from ScreenTitle and whose
// description comes from ScreenDescription. This path needs no
// article-specific data anywhere.
type asArticlePlainComp struct{}

func (*asArticlePlainComp) Render() render.HTML {
	return render.Raw("<h1>My Post</h1><p>The prose.</p>")
}
func (*asArticlePlainComp) ScreenTitle(ctx context.Context) string { return "My Post" }
func (*asArticlePlainComp) ScreenDescription(ctx context.Context) string {
	return "A normal screen turned article."
}

func TestAsArticleDerivesFromScreenTitle(t *testing.T) {
	a := app.NewApp("plain")
	a.Register("/p", &asArticlePlainComp{}, nil, app.AsArticle())
	ds := New(a)

	req := httptest.NewRequest("GET", "/p", nil)
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, req)
	body := withoutPageMetadataMarkers(w.Body.String())

	for name, want := range map[string]string{
		"<article> wrapper":       "<article>",
		"headline from title":     `"headline":"My Post"`,
		"description from screen": `"description":"A normal screen turned article."`,
		"og:type article":         `<meta property="og:type" content="article">`,
		"og:title from title":     `<meta property="og:title" content="My Post">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("%s: missing %q in body", name, want)
		}
	}
}

// articleTitleBoom is an AsArticle screen whose ScreenTitle works for
// registration's read and panics on every request-time read.
type articleTitleBoom struct{ calls int }

func (*articleTitleBoom) Render() render.HTML { return render.Raw("<p>The prose.</p>") }
func (c *articleTitleBoom) ScreenTitle(context.Context) string {
	c.calls++
	if c.calls >= 2 {
		panic("test: article title boom")
	}
	return "Boom Post"
}

// The article headline falls back to ScreenTitle through the same
// recover guard as the page title: a panicking title still serves the
// page.
func TestArticleHeadlineTitlePanicServes(t *testing.T) {
	a := app.NewApp("art-boom")
	a.SetDefaultLayout(bareLayout("art-boom"))
	a.Register("/p", &articleTitleBoom{}, nil, app.AsArticle())
	rec := ssrGetNoPanic(t, "article-headline-title", New(a), "/p", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "The prose.") {
		t.Fatalf("GET /p = %d, want 200 with the body; got %q", rec.Code, rec.Body.String())
	}
}

// A site-wide og:type website and og:url sat beside an article's own
// og:type article and its page og:url, two conflicting values each.
func TestArticleOGTypeReplacesSiteOGType(t *testing.T) {
	a := app.NewApp("art")
	a.Register("/post", &screenArticleComp{}, nil)
	ds := New(a, WithOpenGraph(OG{Type: "website", Title: "Site", Image: "https://x.test/i.png"}),
		WithTwitterCard(TwitterCard{Card: "summary"}))
	w := httptest.NewRecorder()
	ds.ServeHTTP(w, httptest.NewRequest("GET", "/post", nil))
	body := withoutPageMetadataMarkers(w.Body.String())
	for prop, want := range map[string]int{"og:type": 1, "og:title": 1, "og:image": 1} {
		if n := strings.Count(body, `property="`+prop+`"`); n != want {
			t.Errorf("%s: %d tags; want %d", prop, n, want)
		}
	}
	if strings.Contains(body, `content="website"`) || strings.Contains(body, `content="Site"`) {
		t.Error("a site-wide og value the article overrides is still emitted")
	}
	if !strings.Contains(body, `name="twitter:card" content="summary"`) {
		t.Error("a site-wide twitter tag the page does not set was dropped")
	}
}
