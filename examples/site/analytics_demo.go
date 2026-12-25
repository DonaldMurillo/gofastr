package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"

	"github.com/DonaldMurillo/gofastr/battery/relay"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

const fakeAnalyticsBootstrapJS = `(function () {
  'use strict';
  var EVENTS_URL = '/__gofastr/t/e/batch';
  window.__fakeVendorCfg = { eventsURL: EVENTS_URL };
  function vendor() { return window.__fakeVendor; }
  function pageview(path) {
    var v = vendor();
    if (v && v.capture) v.capture('$pageview', { path: path });
  }
  window.addEventListener('gofastr:navigate', function (e) {
    pageview((e.detail && e.detail.path) || location.pathname);
  });
  document.addEventListener('DOMContentLoaded', function () {
    fetch('/__site/analytics/whoami', { headers: { 'Accept': 'application/json' } })
      .then(function (r) { return r.json(); })
      .then(function (me) {
        var v = vendor();
        if (v && v.identify && me && me.id) v.identify(me.id);
        pageview(location.pathname);
      })
      .catch(function () {});
  });
})();
`

func wireFakeAnalytics(host *uihost.UIHost, app *framework.App) {
	if os.Getenv("SITE_ANALYTICS_FAKE") != "1" {
		return
	}
	upstream := os.Getenv("SITE_ANALYTICS_FAKE_UPSTREAM")
	if upstream == "" {
		panic("analytics_demo: SITE_ANALYTICS_FAKE=1 requires SITE_ANALYTICS_FAKE_UPSTREAM (a loopback http:// origin)")
	}
	app.RegisterPlugin(relay.New(relay.Config{
		Routes: []relay.Route{
			{Prefix: "js/", Upstream: upstream + "/js", Methods: []string{http.MethodGet}, CacheOK: true},
			{Prefix: "e/", Upstream: upstream + "/e", Methods: []string{http.MethodPost}},
		},
	}))
	js := []byte(fakeAnalyticsBootstrapJS)
	app.Router().Get("/__site/analytics/bootstrap.js", uihost.ScriptHandler(js))
	for _, script := range []string{uihost.ScriptURL("/__site/analytics/bootstrap.js", js), "/__gofastr/t/js/sdk.js"} {
		if err := host.RegisterExternalScript(script); err != nil {
			panic("analytics_demo: RegisterExternalScript: " + err.Error())
		}
	}
	app.Router().Get("/__site/analytics/whoami", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		var id any
		if u, ok := handler.GetUser(r.Context()); ok && u != nil {
			switch v := u.(type) {
			case string:
				id = v
			case interface{ GetID() string }:
				id = v.GetID()
			case fmt.Stringer:
				id = v.String()
			}
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"id": id}); err != nil {
			slog.Debug("site: encode whoami", "error", err)
		}
	}))
	if err := app.InitPlugins(); err != nil {
		panic("analytics_demo: InitPlugins: " + err.Error())
	}
}
