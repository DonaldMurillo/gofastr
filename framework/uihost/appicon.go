package uihost

import (
	"bytes"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sort"
)

var appIconSizes = []int{32, 180, 192, 512}

// AppIconSizes returns the standard PNG pixel sizes served by [WithAppIcons].
func AppIconSizes() []int {
	return slices.Clone(appIconSizes)
}

func appIconPath(size int) string {
	return fmt.Sprintf("/__gofastr/icons/icon-%d.png", size)
}

// WithAppIcons serves pre-rendered 32, 180, 192 and 512 px PNG icons,
// /favicon.ico and their head links. Derive the map from one source image
// with framework/image.AppIcons when needed, or pass pre-built PNG bytes to
// keep framework/image out of the binary. An empty or incomplete map logs a
// warning and leaves the host without icons.
func WithAppIcons(icons map[int][]byte) Option {
	return func(ds *UIHost) {
		if len(icons) == 0 {
			slog.Default().Warn("uihost: WithAppIcons received empty icon map; skipping icons")
			return
		}
		served := make(map[string][]byte, len(appIconSizes))
		for _, size := range appIconSizes {
			b := icons[size]
			if len(b) == 0 {
				slog.Default().Warn("uihost: WithAppIcons missing required icon size; skipping icons", "size", size)
				return
			}
			served[appIconPath(size)] = bytes.Clone(b)
		}
		ds.appIcons = served
		ds.mountAppIconsFn = ds.mountAppIcons
		ds.reconcileIconsFn = ds.reconcileAppIcons
		ds.headTags = append(ds.headTags,
			fmt.Sprintf(`<link rel="icon" type="image/png" sizes="32x32" href="%s">`, appIconPath(32)),
			fmt.Sprintf(`<link rel="icon" type="image/png" sizes="192x192" href="%s">`, appIconPath(192)),
			fmt.Sprintf(`<link rel="apple-touch-icon" sizes="180x180" href="%s">`, appIconPath(180)),
		)
	}
}

// AppIconAssets maps each configured icon path, and /favicon.ico, to its
// PNG bytes; nil without WithAppIcons.
func (ds *UIHost) AppIconAssets() map[string][]byte {
	if len(ds.appIcons) == 0 {
		return nil
	}
	out := make(map[string][]byte, len(ds.appIcons)+1)
	maps.Copy(out, ds.appIcons)
	out["/favicon.ico"] = ds.appIcons[appIconPath(32)]
	return out
}

func (ds *UIHost) reconcileAppIcons() {
	if len(ds.appIcons) == 0 || ds.pwaConfig == nil || len(ds.pwaConfig.Icons) > 0 {
		return
	}
	ds.pwaConfig.Icons = []PWAIcon{
		{Src: appIconPath(192), Sizes: "192x192", Type: "image/png"},
		{Src: appIconPath(512), Sizes: "512x512", Type: "image/png"},
	}
}

func (ds *UIHost) mountAppIcons(register func(path string, h http.HandlerFunc)) {
	if len(ds.appIcons) == 0 {
		return
	}
	paths := make([]string, 0, len(ds.appIcons))
	for p := range ds.appIcons {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		body := ds.appIcons[p]
		register(p, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			w.Write(body)
		})
	}
	favicon := ds.appIcons[appIconPath(32)]
	register("/favicon.ico", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Write(favicon)
	})
}
