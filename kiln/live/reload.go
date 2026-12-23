package live

import (
	"fmt"
	"net/http"

	"github.com/DonaldMurillo/gofastr/internal/devmode"
)

var reloadJS = `// kiln build-mode reload (dev only)
(() => {
  'use strict';
` + devmode.FollowJS + `
  if (window.__kilnReloadWired) return;
  window.__kilnReloadWired = true;
  const SHELL_OPS = { set_app_config: 1, set_scaffold: 1 };
  const opOf = (ev) => { try { return (JSON.parse(ev.data) || {}).op || ''; } catch (_) { return ''; } };
  const reloadDocument = () => setTimeout(() => location.reload(), 200);
  const onEdit = (ev) => { if (SHELL_OPS[opOf(ev)]) reloadDocument(); else refresh(); };
  const refresh = () => setTimeout(() => {
    const path = location.pathname + location.search + location.hash;
    if (window.__gofastr && window.__gofastr.navigate) {
      window.__gofastr.navigate(path, { force: true });
    } else {
      location.reload();
    }
  }, 200);
  const mark = (up) => {
    document.body.classList.toggle('cui-sse-up', up);
    document.body.classList.toggle('cui-sse-down', !up);
  };
  let dirty = false;
  const rendered = (() => {
    try { return new URL(document.currentScript.src).searchParams.get('w') || ''; } catch (_) { return ''; }
  })();
  const worldOf = (ev) => { try { return (JSON.parse(ev.data) || {}).world || ''; } catch (_) { return ''; } };
  follow('/.kiln/events', (es) => {
    es.addEventListener('open', () => mark(true));
    es.addEventListener('ready', (ev) => {
      const now = worldOf(ev);
      if (dirty || (rendered && now && now !== rendered)) { dirty = false; reloadDocument(); }
    });
    es.addEventListener('world_edit', onEdit);
    es.addEventListener('` + EventUndo + `', onEdit);
    es.addEventListener('session_reset', reloadDocument);
  }, { insist: true, down: () => { mark(false); dirty = true; } });
})();
`

// ServeReloadJS serves the build-mode page-reload client script.
func ServeReloadJS(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, reloadJS)
}
