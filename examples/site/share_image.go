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
// into a static export, so an exported copy unfurls the same way.
func mountShareImage(fwApp *framework.App) {
	fwApp.Router().Get(shareImagePath, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Write(brand.SharePNG())
	}))
	if err := fwApp.Batteries.Register(exportedFiles{"site-share-image", func() map[string][]byte {
		return map[string][]byte{shareImagePath: brand.SharePNG()}
	}}); err != nil {
		panic(err)
	}
}

// exportedFiles is a battery that writes what files returns into a static export.
type exportedFiles struct {
	name  string
	files func() map[string][]byte
}

func (e exportedFiles) Name() string                    { return e.name }
func (exportedFiles) Init(*framework.App) error         { return nil }
func (exportedFiles) ExportStart(context.Context) error { return nil }
func (exportedFiles) ExportPage(string, string) error   { return nil }

func (e exportedFiles) ExportFiles(context.Context) (map[string][]byte, error) {
	return e.files(), nil
}
