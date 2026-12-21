package main

import (
	"context"
	"net/http"

	"github.com/DonaldMurillo/gofastr/assets/brand"
	"github.com/DonaldMurillo/gofastr/framework"
)

// shareImagePath is the og:image every page names: the 1200x630 brand card.
const shareImagePath = "/og.png"

// mountShareImage serves the card and registers the battery that writes it
// into a static export, so the GitHub Pages copy unfurls the same way.
func mountShareImage(fwApp *framework.App) {
	fwApp.Router().Get(shareImagePath, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Write(brand.SharePNG())
	}))
	if err := fwApp.Batteries.Register(shareImageExport{}); err != nil {
		panic(err)
	}
}

type shareImageExport struct{}

func (shareImageExport) Name() string                      { return "site-share-image" }
func (shareImageExport) Init(*framework.App) error         { return nil }
func (shareImageExport) ExportStart(context.Context) error { return nil }
func (shareImageExport) ExportPage(string, string) error   { return nil }

func (shareImageExport) ExportFiles(context.Context) (map[string][]byte, error) {
	return map[string][]byte{shareImagePath: brand.SharePNG()}, nil
}
