package uihost

import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/seo"
)

func ensureArticleSchema(schema []seo.Thing, meta app.ArticleMeta) []seo.Thing {
	for _, s := range schema {
		switch a := s.(type) {
		case seo.Article, seo.BlogPosting:
			return schema
		case *seo.Article:
			if a != nil {
				return schema
			}
		case *seo.BlogPosting:
			if a != nil {
				return schema
			}
		}
	}
	a := seo.NewArticle()
	a.Headline = meta.Headline
	a.Description = meta.Description
	a.Image = meta.Image
	a.DatePublished = meta.DatePublished
	a.DateModified = meta.DateModified
	if meta.Author != "" {
		p := seo.NewPerson()
		p.Name = meta.Author
		a.Author = &p
	}
	return append(schema, a)
}

// mergeArticleOG fills og's empty fields from the article, leaving out the
// ones the screen's own HeadHTML sets (own). It never writes to the
// screen's value, which requests may share.
func mergeArticleOG(og *OG, meta app.ArticleMeta, own map[string]bool) *OG {
	out := OG{}
	if og != nil {
		out = *og
	}
	og = &out
	if og.Type == "" && !own["og:type"] {
		og.Type = "article"
	}
	if og.Title == "" && !own["og:title"] && meta.Headline != "" {
		og.Title = meta.Headline
	}
	if og.Description == "" && !own["og:description"] && meta.Description != "" {
		og.Description = meta.Description
	}
	if og.Image == "" && !own["og:image"] && meta.Image != "" {
		og.Image = meta.Image
	}
	return og
}
