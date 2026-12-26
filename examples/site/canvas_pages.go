package main

import (
	"bytes"
	"cmp"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/docs"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas/canvaspng"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"golang.org/x/image/font/gofont/goregular"
)

// docPage is one page of the docs. Row is where it stands in the current
// order.
type docPage struct {
	Title, Href string
	Words, Row  int
}

// longestDocs are the eight docs pages with the most words.
var longestDocs = sync.OnceValue(func() []docPage {
	var pages []docPage
	for _, d := range flatDocs() {
		text, err := docs.Get(d.Slug)
		if err != nil {
			panic(err)
		}
		pages = append(pages, docPage{Title: d.Title, Href: docPagePath(d.Slug), Words: len(strings.Fields(string(text)))})
	}
	slices.SortStableFunc(pages, func(a, b docPage) int { return cmp.Compare(b.Words, a.Words) })
	return pages[:8]
})

// docsInOrder gives each page its row. The pages stay where they are in the
// list, so a drawing in another order makes the same calls.
func docsInOrder(order string) []docPage {
	pages := slices.Clone(longestDocs())
	sorted := slices.Clone(pages)
	if order == "name" {
		sort.Slice(sorted, func(i, j int) bool {
			return (func(a, b docPage) int { return cmp.Compare(a.Title, b.Title) })(sorted[i], sorted[j]) < 0
		})
	}
	for i := range pages {
		pages[i].Row = slices.IndexFunc(sorted, func(p docPage) bool { return p.Href == pages[i].Href })
	}
	return pages
}

func docsChart(order string) canvas.Config {
	return canvas.Config{
		ID: "docs-pages", Width: 520, Height: 448,
		Label:      "Words in the eight longest docs pages",
		Transition: 600 * time.Millisecond,
		Draw:       drawDocs(docsInOrder(order)),
	}
}

func drawDocs(pages []docPage) func(*canvas.Context) {
	return func(c *canvas.Context) {
		words := canvas.Scale{Max: float64(pages[0].Words), To: c.Width()}
		c.SetFillStyle(canvas.Accent)
		for _, p := range pages {
			top := float64(p.Row) * 56
			c.Label(p.Title, 0, top+30, canvas.AlignLeft, canvas.BottomBaseline)
			c.Label(strconv.Itoa(p.Words)+" words", c.Width(), top+30, canvas.AlignRight, canvas.BottomBaseline)
			c.FillRect(0, top+32, words.At(float64(p.Words)), 14)
			c.Link(p.Href, "Read "+p.Title, 0, top, c.Width(), 50)
		}
	}
}

func docsRegion(order string) render.HTML {
	return canvas.Render(docsChart(order))
}

// docsPNG draws the chart as a picture, once for each address.
var docsPNG = map[string]func() []byte{
	"/__site/canvas/pages.png":      sync.OnceValue(func() []byte { return docsPicture(false) }),
	"/__site/canvas/pages-dark.png": sync.OnceValue(func() []byte { return docsPicture(true) }),
}

func docsPicture(dark bool) []byte {
	var png bytes.Buffer
	if err := canvaspng.Encode(&png, docsChart(""), canvaspng.Options{
		Scale: 2, Dark: dark, Theme: createTheme(), Fonts: []canvaspng.Font{{Data: goregular.TTF}},
	}); err != nil {
		panic(err)
	}
	return png.Bytes()
}

func docsPictures() map[string][]byte {
	files := map[string][]byte{}
	for path, draw := range docsPNG {
		files[path] = draw()
	}
	return files
}

func serveDocsRegion(w http.ResponseWriter, r *http.Request) {
	writeFragment(w, docsRegion(r.URL.Query().Get("order")))
}

func serveDocsPNG(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(docsPNG[r.URL.Path]())
}

func docsControls() render.HTML {
	order := func(label, query string) render.HTML {
		return ui.Button(ui.ButtonConfig{
			Label: label, Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall,
			ExtraAttrs: interactive.Get("/__site/canvas/pages" + query).OnSuccess(interactive.SetSignal("canvas-pages")).Attrs(),
		})
	}
	picture := func(label, path string) render.HTML {
		return ui.LinkButton(ui.LinkButtonConfig{Label: label, Href: path, External: true, Variant: ui.ButtonGhost, Size: ui.ButtonSizeSmall})
	}
	return ui.Cluster(ui.ClusterConfig{},
		order("Longest first", ""), order("By name", "?order=name"),
		picture("PNG, light", "/__site/canvas/pages.png"), picture("PNG, dark", "/__site/canvas/pages-dark.png"))
}
