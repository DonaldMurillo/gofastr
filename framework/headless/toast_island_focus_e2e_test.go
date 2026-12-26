package headless

import (
	"net/http"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

// islandToastCase is an Island toast's TTL and what happens while its
// dismissal is in flight: focus moves away, or the server refuses it.
type islandToastCase struct {
	name      string
	ttl       int
	moveFocus bool
	refuse    bool
}

func TestIslandToastReturnsFocus(t *testing.T) {
	t.Parallel()
	for _, test := range []islandToastCase{
		{name: "persistent"},
		{name: "timed", ttl: 60000},
		{name: "focus moved", moveFocus: true},
		{name: "refused dismissal", refuse: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			islandToastReturnsFocus(t, test)
		})
	}
}

func islandToastReturnsFocus(t *testing.T, test islandToastCase) {
	requested, release := make(chan struct{}, 1), make(chan struct{}, 1)
	toast := Toast(ToastProps{ID: "server-toast", Title: "Saved", TTLMS: test.ttl,
		DismissHref: "/dismiss", Island: Island{Endpoint: "/island/dismiss", Signal: "notices"}}, nil)
	region := render.HTML(`<div data-cui-signal="notices" data-cui-signal-mode="html">` + string(toast) + `</div>`)
	body := `<button id="origin">Origin</button><button id="other">Other</button>` +
		string(ToastStack(ToastStackProps{Label: "News", Toasts: []render.HTML{region}}, nil))
	server := startBehaviorServer(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/island/dismiss", islandDismissal(requested, release, test.refuse))
	})
	t.Cleanup(func() { close(release) })
	ctx := behaviorPage(t, server)
	chromedptest.MustDo(t, ctx, chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}))
	if !pollTrue(ctx, controlsLoadedExpr(FeedbackBehaviorName)) {
		t.Fatal("feedback did not load")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('origin').focus(); document.querySelector('#server-toast [data-hui-toast-dismiss]').focus()`),
		chromedptest.PressEnter(),
	)
	waitSignal(t, requested, 5*time.Second, "dismiss did not reach its Island endpoint")
	want := "origin"
	if test.moveFocus {
		want = "other"
		chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('other').focus()`))
	}
	release <- struct{}{}
	if test.refuse {
		if !pollTrue(ctx, `window.__gofastr.getSignal('notices')?.ok === false`) {
			t.Fatal("refused dismissal did not reach its signal")
		}
		if !pollTrue(ctx, `document.activeElement === document.querySelector('#server-toast [data-hui-toast-dismiss]')`) {
			t.Fatal("refused dismissal moved focus or removed its row")
		}
		return
	}
	if !pollTrue(ctx, `!document.getElementById('server-toast')`) {
		t.Fatal("Island response did not remove the toast")
	}
	if !pollTrue(ctx, `document.activeElement.id === '`+want+`'`) {
		t.Fatalf("Island dismissal focus = %s, want %s", evalString(t, ctx, `document.activeElement.tagName + '#' + document.activeElement.id`), want)
	}
}

// islandDismissal answers a toast's Island dismissal once release
// lets it, after telling requested; it refuses it with a 409 when
// refuse.
func islandDismissal(requested chan<- struct{}, release <-chan struct{}, refuse bool) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		requested <- struct{}{}
		<-release
		writer.Header().Set("Content-Type", "text/html")
		if refuse {
			http.Error(writer, "dismissal refused", http.StatusConflict)
			return
		}
		writer.WriteHeader(http.StatusOK)
	}
}
