package uihost

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
)

type manifestEntry struct {
	body, hash string
}

func (ds *UIHost) manifestJS(ctx context.Context) (body, hash string) {
	m := ds.manifestFor(ds.renderLocale(ctx))
	return m.body, m.hash
}

func appendManifestGlobal(b []byte, name string, data []byte) []byte {
	b = append(b, name...)
	if data != nil {
		b = append(b, data...)
	} else {
		b = append(b, "{}"...)
	}
	return append(b, ";\n"...)
}

func (ds *UIHost) manifestFor(lr localeRender) manifestEntry {
	return ds.manifests.get(lr.key, func() manifestEntry {
		ds.markServingBegun()
		ds.mu.RLock()
		acts, err := json.Marshal(ds.actionHash)
		ds.mu.RUnlock()
		if err != nil {
			acts = nil
		}
		var b []byte
		b = appendManifestGlobal(b, "window.__gofastr_catalog=", catalogJSON(ds, ds.activeTheme(), ""))
		b = appendManifestGlobal(b, "window.__gofastr_runtime_modules=", widget.RuntimeModuleManifestJSON())
		b = appendManifestGlobal(b, "window.__gofastr_behaviors=", runtime.BehaviorsJSON())
		b = appendManifestGlobal(b, "window.__gofastr_actions=", acts)
		if rs := strings.TrimSpace(ds.routeScriptFor(lr)); rs != "" {
			b = append(append(b, rs...), '\n')
		}
		if loc := ds.localesJSON(""); loc != nil {
			b = appendManifestGlobal(b, "window.__gofastr_locales=", loc)
		}
		body := string(b)
		return manifestEntry{body: body, hash: hashStrings(body)}
	})
}

func (ds *UIHost) manifestByHash(ctx context.Context, v string) (manifestEntry, bool) {
	for _, lr := range ds.renderLocales(ctx) {
		if m := ds.manifestFor(lr); m.hash == v {
			return m, true
		}
	}
	return manifestEntry{}, false
}

func (ds *UIHost) handleManifestJS(w http.ResponseWriter, r *http.Request) {
	m := ds.manifestFor(ds.renderLocale(r.Context()))
	if v := r.URL.Query().Get("v"); v != "" && v != m.hash {
		if hit, ok := ds.manifestByHash(r.Context(), v); ok {
			m = hit
		}
	}
	serveVersionedText(w, r, "application/javascript; charset=utf-8", m.body, m.hash, false)
}
