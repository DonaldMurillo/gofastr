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

var socialHeads = []string{
	``,
	`<meta name="description" content="Ship: now"><link rel="canonical" href="https://x.test/a">`,
	`<meta property="og:title" content="T">`,
	`<META NAME = "TWITTER:CARD" content=x>`,
	`<meta property=" og:image ">`,
	`<meta property="&#111;g:title">`,
	`<meta name="tw` + "\u0130" + `tter:card">`,
	`<meta property="art` + "\u0130" + `cle:published_time" content="2026-01-01">`,
	`<meta property="article:tag" content="go">`,
	`<!-- <meta property="og:type"> -->`,
	`<meta property="blog:title">`,
	`<meta property="og` + "\r\n" + `:title">`,
	`<meta property="OG:TITLE" content="T">`,
}

// The host reads every page's head for social tags. A head that holds
// none skips the tokenizer, and that shortcut must never miss a tag the
// tokenizer would have found.
func TestSocialKeyShortcutMissesNoTag(t *testing.T) {
	for _, head := range socialHeads {
		if keys := readSocialKeys(head); len(keys) > 0 && !mayHoldSocialKey(head) {
			t.Errorf("%q sets %v and the shortcut skipped it", head, keys)
		}
	}
	if n := testing.AllocsPerRun(10, func() { socialKeys(socialHeads[1]) }); n != 0 {
		t.Errorf("a head with a description and a canonical link still runs the tokenizer: %v allocations", n)
	}
}

func FuzzSocialKeyShortcut(f *testing.F) {
	for _, head := range socialHeads {
		f.Add(head)
	}
	f.Fuzz(func(t *testing.T, head string) {
		if keys := readSocialKeys(head); len(keys) > 0 && !mayHoldSocialKey(head) {
			t.Fatalf("%q sets %v and the shortcut skipped it", head, keys)
		}
	})
}

type ogExtendedScreen struct{ bundle SEO }

func (*ogExtendedScreen) Render() render.HTML             { return render.Raw("<p>post</p>") }
func (s *ogExtendedScreen) ScreenSEO(context.Context) SEO { return s.bundle }

func TestOGSiteNameLocaleAndArticleTags(t *testing.T) {
	a := app.NewApp("blog")
	a.Register("/post", &ogExtendedScreen{bundle: SEO{
		OG: &OG{
			Title:    "Post Title",
			Type:     "article",
			SiteName: `Acme & "Friends"`,
			Locale:   "en_US",
			Article: &OGArticle{
				PublishedTime: "2026-12-23T00:00:00Z",
				ModifiedTime:  "2026-12-24T00:00:00Z",
				Author:        `Ada <script>alert(1)</script>`,
				Tags:          []string{"go", "", `web&"ssr"`},
			},
		},
	}}, nil)
	ds := New(a, WithHeadHTML(
		`<meta property="og:site_name" content="Site Default">`+
			`<meta property="og:locale" content="fr_FR">`+
			`<meta property="article:published_time" content="2020-01-01">`+
			`<meta property="article:author" content="Site Author">`,
	))

	w := httptest.NewRecorder()
	ds.ServeHTTP(w, httptest.NewRequest("GET", "/post", nil))
	body := withoutPageMetadataMarkers(w.Body.String())

	for _, want := range []string{
		`<meta property="og:site_name" content="Acme &amp; &#34;Friends&#34;">`,
		`<meta property="og:locale" content="en_US">`,
		`<meta property="article:published_time" content="2026-12-23T00:00:00Z">`,
		`<meta property="article:modified_time" content="2026-12-24T00:00:00Z">`,
		`<meta property="article:author" content="Ada &lt;script&gt;alert(1)&lt;/script&gt;">`,
		`<meta property="article:tag" content="go">`,
		`<meta property="article:tag" content="web&amp;&#34;ssr&#34;">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in rendered head", want)
		}
	}
	for _, overridden := range []string{"Site Default", "fr_FR", "2020-01-01", "Site Author"} {
		if strings.Contains(body, overridden) {
			t.Errorf("site default %q was not overridden by page OG", overridden)
		}
	}
	if got := strings.Count(body, `property="article:tag"`); got != 2 {
		t.Errorf("expected 2 non-empty article:tag metas, got %d", got)
	}
}

type blogPostingArticleScreen struct{}

func (*blogPostingArticleScreen) Render() render.HTML { return render.Raw("<p>blog</p>") }
func (*blogPostingArticleScreen) ScreenArticle() app.ArticleMeta {
	return app.ArticleMeta{Headline: "From Meta"}
}
func (*blogPostingArticleScreen) ScreenSchema(context.Context) []seo.Thing {
	bp := seo.NewBlogPosting()
	bp.Headline = "From BlogPosting"
	return []seo.Thing{bp}
}

type blogPostingPtrArticleScreen struct{}

func (*blogPostingPtrArticleScreen) Render() render.HTML { return render.Raw("<p>blog</p>") }
func (*blogPostingPtrArticleScreen) ScreenArticle() app.ArticleMeta {
	return app.ArticleMeta{Headline: "From Meta"}
}
func (*blogPostingPtrArticleScreen) ScreenSchema(context.Context) []seo.Thing {
	bp := seo.NewBlogPosting()
	bp.Headline = "From Pointer BlogPosting"
	return []seo.Thing{&bp}
}

func TestScreenArticleDoesNotDuplicateBlogPosting(t *testing.T) {
	for _, tc := range []struct {
		name   string
		screen interface{ Render() render.HTML }
	}{
		{"value", &blogPostingArticleScreen{}},
		{"pointer", &blogPostingPtrArticleScreen{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := app.NewApp("blog")
			a.Register("/post", tc.screen, nil)
			ds := New(a)

			w := httptest.NewRecorder()
			ds.ServeHTTP(w, httptest.NewRequest("GET", "/post", nil))
			body := withoutPageMetadataMarkers(w.Body.String())

			if !strings.Contains(body, `"@type":"BlogPosting"`) {
				t.Errorf("expected BlogPosting JSON-LD")
			}
			if strings.Contains(body, `"@type":"Article"`) {
				t.Errorf("should not emit a duplicate Article JSON-LD alongside BlogPosting")
			}
		})
	}
}

func TestWithOpenGraphSiteNameLocaleAndArticle(t *testing.T) {
	t.Run("escapes site_name, locale, modified_time, author, and tags", func(t *testing.T) {
		a := app.NewApp("blog")
		a.Register("/", &ogExtendedScreen{}, nil)
		ds := New(a, WithOpenGraph(OG{
			Title:    "Home",
			SiteName: `Acme & "Co"`,
			Locale:   `en_US"&<>`,
			Article: &OGArticle{
				PublishedTime: "2026-12-23T00:00:00Z",
				ModifiedTime:  `2026-12-24"&<>`,
				Author:        "Ada",
				Tags:          []string{`go&"1"`, "ssr"},
			},
		}))

		w := httptest.NewRecorder()
		ds.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		body := withoutPageMetadataMarkers(w.Body.String())

		for _, want := range []string{
			`<meta property="og:site_name" content="Acme &amp; &#34;Co&#34;">`,
			`<meta property="og:locale" content="en_US&#34;&amp;&lt;&gt;">`,
			`<meta property="article:published_time" content="2026-12-23T00:00:00Z">`,
			`<meta property="article:modified_time" content="2026-12-24&#34;&amp;&lt;&gt;">`,
			`<meta property="article:author" content="Ada">`,
			`<meta property="article:tag" content="go&amp;&#34;1&#34;">`,
			`<meta property="article:tag" content="ssr">`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("WithOpenGraph missing %q in head", want)
			}
		}
	})

	t.Run("keeps repeated article:author and article:tag in one markup", func(t *testing.T) {
		a := app.NewApp("blog")
		a.Register("/", &ogExtendedScreen{}, nil)
		ds := New(a, WithHeadHTML(
			`<meta property="article:author" content="Ada">`+
				`<meta property="article:author" content="Grace">`+
				`<meta property="article:tag" content="go">`+
				`<meta property="article:tag" content="ssr">`,
		))

		w := httptest.NewRecorder()
		ds.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		body := withoutPageMetadataMarkers(w.Body.String())

		for _, want := range []string{
			`<meta property="article:author" content="Ada">`,
			`<meta property="article:author" content="Grace">`,
			`<meta property="article:tag" content="go">`,
			`<meta property="article:tag" content="ssr">`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("head missing repeated tag %q", want)
			}
		}
	})
}
