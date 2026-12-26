package runtime

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestFallbackToastUsesRoleOnly(test *testing.T) {
	chromedptest.Parallel(test)
	for _, blocked := range []bool{true, false} {
		name := "missing-stack"
		if blocked {
			name = "missing-module"
		}
		test.Run(name, func(test *testing.T) { fallbackToastUsesRoleOnly(test, blocked) })
	}
}

func fallbackToastUsesRoleOnly(test *testing.T, blocked bool) {
	var moduleRequests atomic.Int32
	base := fallbackToastServer(test, blocked, &moduleRequests)
	ctx := chromedptest.Context(test, chromedptest.Reusable())
	var rows []struct {
		Title   string `json:"title"`
		Role    string `json:"role"`
		HasLive bool   `json:"hasLive"`
	}
	var loaded bool
	chromedptest.MustDo(test, ctx,
		chromedp.Navigate(base),
		chromedp.Click(chromedp.ID(`notify`)),
		chromedp.Poll[chromedp.Void](`document.querySelector('[data-cui-toast-fallback]')?.children.length === 6`),
		chromedptest.EvalInto(`Array.from(document.querySelector('[data-cui-toast-fallback]').children, row => ({
			title: row.querySelector('strong').textContent,
			role: row.getAttribute('role'), hasLive: row.hasAttribute('aria-live')
		}))`, &rows),
		chromedptest.EvalInto(`!!window.__gofastr.loadedModules['headless-feedback']`, &loaded),
	)
	if moduleRequests.Load() == 0 || loaded == blocked {
		test.Fatalf("feedback path not exercised: requests=%d loaded=%t blocked=%t", moduleRequests.Load(), loaded, blocked)
	}
	for _, row := range rows {
		wantRole := "status"
		if row.Title == "Warning" || row.Title == "Danger" {
			wantRole = "alert"
		}
		if row.Role != wantRole || row.HasLive {
			test.Errorf("%s fallback: role=%q aria-live present=%t, want role=%q only", row.Title, row.Role, row.HasLive, wantRole)
		}
	}
}

// fallbackToastServer serves a button whose RPC answers six toasts, with
// the feedback module missing when blocked; moduleRequests counts the
// requests for that module.
func fallbackToastServer(test *testing.T, blocked bool, moduleRequests *atomic.Int32) string {
	test.Helper()
	feedback, ok := Module("headless-feedback")
	if !ok {
		test.Fatal("headless-feedback module is not registered")
	}
	return startPollServer(test, `<!doctype html><html><head>
		<script type="application/json" id="gofastr-routes">[{"path":"/"}]</script>
		</head><body><main tabindex="-1">
		<button id="notify" data-cui-rpc="/notify" data-cui-rpc-method="POST">Notify</button>
		</main><script src="/__gofastr/runtime.js"></script></body></html>`, map[string]http.HandlerFunc{
		"/__gofastr/runtime/headless-feedback.js": func(writer http.ResponseWriter, request *http.Request) {
			moduleRequests.Add(1)
			if blocked {
				http.NotFound(writer, request)
				return
			}
			writer.Header().Set("Content-Type", "application/javascript")
			fmt.Fprint(writer, feedback)
		},
		"/notify": func(writer http.ResponseWriter, request *http.Request) {
			writer.Header().Set("Content-Type", "application/json")
			writer.Header().Set("X-Gofastr-Toast", `[{"title":"Default"},{"title":"Info","variant":"info"},{"title":"Success","variant":"success"},{"title":"Warning","variant":"warning"},{"title":"Danger","variant":"danger"},{"title":"Custom","variant":"brand"}]`)
			fmt.Fprint(writer, `{"success":true}`)
		},
	})
}

func TestSignalRolesAvoidDuplicateLive(test *testing.T) {
	chromedptest.Parallel(test)
	base := startPollServer(test, `<!doctype html><html><head>
		<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/next"}]</script>
		</head><body><main tabindex="-1">
		<span id="plain" data-cui-signal="plain">0</span>
		<span id="status" role="status" data-cui-signal="status">0</span>
		<span id="alert" role="alert" data-cui-signal="alert">0</span>
		<span id="group" role="group" data-cui-signal="group">0</span>
		<span id="padded" role=" alert " data-cui-signal="padded">0</span>
		<span id="tokens" role="alert group" data-cui-signal="tokens">0</span>
		<span id="fallback" role="unsupported alert" data-cui-signal="fallback">0</span>
		<span id="dialog" role="alertdialog" data-cui-signal="dialog">0</span>
		<span id="off" role="group" aria-live="off" data-cui-signal="off">0</span>
		<span id="override" role="status" aria-live="off" data-cui-signal="override">0</span>
		<span id="attr" data-cui-signal="attr" data-cui-signal-mode="attr" data-cui-signal-attr="title">0</span>
		<span id="html" data-cui-signal="html" data-cui-signal-mode="html">0</span>
		</main><script src="/__gofastr/runtime.js"></script></body></html>`, nil)
	ctx := chromedptest.Context(test, chromedptest.Reusable())
	chromedptest.MustDo(test, ctx, chromedp.Navigate(base))
	for _, path := range []string{"/", "/next"} {
		if path != "/" {
			chromedptest.MustDo(test, ctx,
				chromedp.Evaluate[chromedp.Void](`window.__signalBeforeNav = document.getElementById('plain')`),
				chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/next')`),
				chromedp.Poll[chromedp.Void](`location.pathname === '/next' && document.getElementById('plain') !== window.__signalBeforeNav`),
			)
		}
		var nodes []signalNode
		chromedptest.MustDo(test, ctx,
			chromedp.Poll[chromedp.Void](`document.getElementById('plain')?.getAttribute('aria-atomic') === 'true'`),
			chromedptest.EvalInto(`Array.from(document.querySelectorAll('[data-cui-signal]'), node => ({
				id: node.id, role: node.getAttribute('role') || '',
				live: node.getAttribute('aria-live'), atomic: node.getAttribute('aria-atomic')
			}))`, &nodes),
		)
		if len(nodes) != 12 {
			test.Fatalf("%s: got %d signal nodes, want 12", path, len(nodes))
		}
		for _, node := range nodes {
			checkSignalNode(test, path, node)
		}
	}
}

type signalNode struct {
	ID     string  `json:"id"`
	Role   string  `json:"role"`
	Live   *string `json:"live"`
	Atomic *string `json:"atomic"`
}

// signalNodeWant returns the role and aria-live the signal node id must
// carry; an empty live means no aria-live.
func signalNodeWant(id string) (wantRole, wantLive string) {
	wantRole = "status"
	switch id {
	case "alert":
		wantRole = "alert"
	case "group":
		wantRole, wantLive = "group", "polite"
	case "padded":
		wantRole = " alert "
	case "tokens":
		wantRole = "alert group"
	case "fallback":
		wantRole = "unsupported alert"
	case "dialog":
		wantRole, wantLive = "alertdialog", "polite"
	case "off":
		wantRole, wantLive = "group", "off"
	case "override":
		wantLive = "off"
	case "attr", "html":
		wantRole = ""
	}
	return wantRole, wantLive
}

// checkSignalNode checks node, read at path, carries its role and
// aria-live, and aria-atomic exactly when it binds text.
func checkSignalNode(test *testing.T, path string, node signalNode) {
	test.Helper()
	wantRole, wantLive := signalNodeWant(node.ID)
	if node.Role != wantRole || (node.Live != nil) != (wantLive != "") || node.Live != nil && *node.Live != wantLive {
		live := "<absent>"
		if node.Live != nil {
			live = *node.Live
		}
		test.Errorf("%s %s: role=%q aria-live=%q, want role=%q aria-live=%q", path, node.ID, node.Role, live, wantRole, wantLive)
	}
	if node.ID == "attr" || node.ID == "html" {
		if node.Atomic != nil {
			test.Errorf("%s %s: non-text binding gained aria-atomic", path, node.ID)
		}
	} else if node.Atomic == nil || *node.Atomic != "true" {
		test.Errorf("%s %s: text binding lost aria-atomic", path, node.ID)
	}
}
