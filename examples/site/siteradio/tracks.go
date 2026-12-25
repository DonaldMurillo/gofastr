package siteradio

import (
	"context"
	"embed"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)

//go:embed tracks/*.mp3
var embeddedTracks embed.FS

type Track struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Vibe     string `json:"vibe"`
	Duration string `json:"duration"`
	File     string `json:"-"`
}

func Catalog() []Track {
	return []Track{
		{ID: "one-binary-blues", Title: "One Binary Blues", Vibe: "synth-lo-fi", Duration: "0:12", File: "01-one-binary-blues.mp3"},
		{ID: "hydrate-in-place", Title: "Hydrate In Place", Vibe: "retrowave", Duration: "0:12", File: "02-hydrate-in-place.mp3"},
		{ID: "zero-build-midnight", Title: "Zero Build Midnight", Vibe: "chillhop", Duration: "0:12", File: "03-zero-build-midnight.mp3"},
	}
}

func isHTTPURL(s string) bool {
	return strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://")
}

func TrackURL(t Track) string {
	if isHTTPURL(t.File) {
		return t.File
	}
	return "/radio/" + path.Clean("/" + t.File)[1:]
}

var radioIconKeys = [][2]string{
	{"radio", icons.Radio}, {"play", icons.Play}, {"pause", icons.Pause},
	{"prev", icons.SkipBack}, {"next", icons.SkipForward}, {"vol", icons.Volume2},
	{"mute", icons.VolumeX}, {"list", icons.List}, {"min", icons.Minimize2},
	{"max", icons.Maximize2}, {"close", icons.X},
}

type manifestTrack struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Vibe     string `json:"vibe"`
	Duration string `json:"duration"`
	Src      string `json:"src"`
}

type svgShape struct {
	Tag   string            `json:"t"`
	Attrs map[string]string `json:"a"`
}

type radioManifest struct {
	Station string                `json:"station"`
	Scope   string                `json:"scope"`
	Icons   map[string][]svgShape `json:"icons"`
	Tracks  []manifestTrack       `json:"tracks"`
}

func parseIconShapes(body string) []svgShape {
	dec := xml.NewDecoder(strings.NewReader("<root>" + body + "</root>"))
	var shapes []svgShape
	for {
		tok, err := dec.Token()
		if err != nil {
			return shapes
		}
		start, ok := tok.(xml.StartElement)
		if !ok || start.Name.Local == "root" {
			continue
		}
		attrs := make(map[string]string, len(start.Attr))
		for _, a := range start.Attr {
			attrs[a.Name.Local] = a.Value
		}
		shapes = append(shapes, svgShape{Tag: start.Name.Local, Attrs: attrs})
	}
}

func ManifestJSON() []byte { return manifestJSON(Catalog()) }

func manifestJSON(tracks []Track) []byte {
	items := make([]manifestTrack, len(tracks))
	for i, t := range tracks {
		src := t.File
		if !isHTTPURL(src) {
			src = path.Clean("/" + src)[1:]
		}
		items[i] = manifestTrack{ID: t.ID, Title: t.Title, Vibe: t.Vibe, Duration: t.Duration, Src: src}
	}
	iconShapes := make(map[string][]svgShape, len(radioIconKeys))
	for _, item := range radioIconKeys {
		if body, ok := icons.Lookup(item[1]); ok {
			iconShapes[item[0]] = parseIconShapes(body)
		}
	}
	raw, err := json.Marshal(radioManifest{Station: "GoFastr FM", Scope: Style.Name(), Icons: iconShapes, Tracks: items})
	if err != nil {
		panic("siteradio: marshal manifest: " + err.Error())
	}
	return raw
}

func mustEnvCache() *Cache {
	cache, err := NewCache(ConfigFromEnv())
	if err != nil {
		panic(fmt.Sprintf("siteradio: radio cache config: %v", err))
	}
	return cache
}

func mountManifest(r *router.Router, manifest []byte) {
	r.Get("/radio/manifest.json", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(manifest)
	}))
}

func Mount(r *router.Router) { MountWithCache(r, mustEnvCache()) }

func MountWithCache(r *router.Router, cache *Cache) {
	mountManifest(r, ManifestJSON())
	mountTracks(r, cache)
}

func mountTracks(r *router.Router, cache *Cache) {
	sub, err := fs.Sub(embeddedTracks, "tracks")
	if err != nil {
		panic(fmt.Sprintf("siteradio: tracks fs: %v", err))
	}
	r.Get("/radio/{file}", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		name := req.PathValue("file")
		if !isAllowedCatalogFile(name) {
			http.NotFound(w, req)
			return
		}
		source := sub
		if cache != nil {
			if err := cache.Ensure(req.Context(), name); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					http.NotFound(w, req)
				} else {
					http.Error(w, "radio track unavailable", http.StatusBadGateway)
				}
				return
			}
			source = cache.FS()
		} else if _, err := fs.Stat(sub, name); err != nil {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		http.ServeFileFS(w, req, source, name)
	}))
}

func StaticExport() *ExportContributor                  { return StaticExportWithCache(mustEnvCache()) }
func StaticExportWithCache(c *Cache) *ExportContributor { return &ExportContributor{cache: c} }

type ExportContributor struct{ cache *Cache }

func (*ExportContributor) Name() string                      { return "site-radio-export" }
func (*ExportContributor) Init(*framework.App) error         { return nil }
func (*ExportContributor) ExportStart(context.Context) error { return nil }
func (*ExportContributor) ExportPage(string, string) error   { return nil }

func (e *ExportContributor) ExportFiles(ctx context.Context) (map[string][]byte, error) {
	tracks := Catalog()
	files := make(map[string][]byte, len(tracks)+1)
	files["/radio/manifest.json"] = ManifestJSON()
	for _, tr := range tracks {
		if isHTTPURL(tr.File) {
			continue
		}
		var (
			data []byte
			err  error
		)
		if e.cache != nil {
			data, err = e.cache.ReadFile(ctx, tr.File)
		} else {
			data, err = fs.ReadFile(embeddedTracks, "tracks/"+tr.File)
		}
		if err != nil {
			return nil, fmt.Errorf("siteradio: export %s: %w", tr.File, err)
		}
		files["/radio/"+tr.File] = data
	}
	return files, nil
}
