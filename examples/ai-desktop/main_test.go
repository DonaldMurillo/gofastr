package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/desktoptest"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

//gofastr:test-reads /gofastr.settings.yml
func harness(t *testing.T) *desktoptest.Harness {
	t.Helper()
	t.Setenv(desktop.DataDirEnv, t.TempDir())
	t.Setenv("GOFASTR_ISOLATION", "off")
	d := desktop.New(desktop.Config{ID: appID, Shell: desktoptest.NewShell()})
	return desktoptest.Run(t, setup(d), d)
}

func TestAssistantBridge(t *testing.T) {
	h := harness(t)
	h.Get("/").AssertStatus(t, 200).AssertContains(t, "Ticket desk").AssertContains(t, "panel.js")
	h.Get("/panel.js").AssertStatus(t, 200)
	res, err := h.Stranger().Post(h.URL("/__gofastr/desktop/call/tickets/connect"), "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Fatalf("stranger: %d", res.StatusCode)
	}
	h.Answer(desktop.DecisionDeny)
	h.Call("tickets", "connect", map[string]string{"provider": "demo"}).AssertCode(t, "denied")
}
func TestConnection(t *testing.T) {
	h := harness(t)
	h.Answer(desktop.DecisionAllow)
	h.Call("tickets", "connect", map[string]string{"provider": "demo"}).AssertOK(t)
	if h.Call("tickets", "summarize", selection{Provider: "demo", Model: "other", Tickets: []int{1}}).OK {
		t.Fatal("unknown model")
	}
	input := selection{Provider: "demo", Model: "demo", Tickets: []int{1, 2}}
	var summary string
	h.Call("tickets", "summarize", input).MustResult(t, &summary)
	if !strings.Contains(summary, "duplicates") {
		t.Fatal(summary)
	}
	h.Call("tickets", "disconnect", map[string]string{"provider": "demo"}).AssertOK(t)
	if h.Call("tickets", "summarize", input).OK {
		t.Fatal("disconnected")
	}
}

func TestCancel(t *testing.T) {
	first := make(chan struct{}, 1)
	a := &assistant{options: options{project: testProject(t)}, emit: func(string) error {
		select {
		case first <- struct{}{}:
		default:
		}
		return nil
	}}
	if _, err := a.connect(t.Context(), "demo"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := a.call(t.Context(), "summarize", []byte(`{"operation":"current","provider":"demo","model":"demo","tickets":[1]}`))
		done <- err
	}()
	select {
	case <-first:
	case <-time.After(3 * time.Second):
		t.Fatal("no progress")
	}
	if _, err := a.call(context.Background(), "cancel", []byte(`{"operation":"current"}`)); err != nil {
		t.Fatal(err)
	}
	if <-done == nil {
		t.Fatal("partial response accepted")
	}
}

func TestPanel(t *testing.T) {
	h := harness(t)
	h.Answer(desktop.DecisionAllow)
	ctx := chromedptest.Context(t, chromedptest.Timeout(15*time.Second))
	cookie := h.SessionCookie()
	if err := chromedp.Do(ctx,
		chromedptest.Send(network.SetCookie, network.SetCookieParams{Name: cookie.Name, Value: cookie.Value, URL: h.URL("/"), HTTPOnly: new(true)}),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: desktop.BootstrapJS("main", false)})
			return err
		}),
		chromedp.Navigate(h.URL("/")),
		chromedp.Poll[chromedp.Void](`!!document.getElementById('connect')?.onclick`),
		chromedp.Poll[chromedp.Void](`(window.__gofastr.desktop._dispatch('ticket_delta', {operation:'',text:'idle'}), document.getElementById('answer').textContent === '')`),
		chromedp.Click("#connect"),
		chromedp.WaitEnabled("#run"),
		chromedp.Click("#run"),
	); err != nil {
		t.Fatal(err)
	}
	event := h.WaitEvent("ticket_delta")
	if err := chromedp.Do(ctx,
		chromedp.Poll[chromedp.Void](`(window.__gofastr.desktop._dispatch('ticket_delta', `+string(event.Payload)+`),document.getElementById('answer').textContent.includes('Map pins'))`),
		chromedp.Poll[chromedp.Void](`(window.__gofastr.desktop._dispatch('ticket_delta', {operation:'previous',text:'stale'}), !document.getElementById('answer').textContent.includes('stale'))`),
		chromedp.WaitEnabled("#cancel"),
		chromedp.Click("#cancel"),
		chromedp.Poll[chromedp.Void](`document.getElementById('status').textContent === 'Cancelled' && document.getElementById('answer').textContent === ''`),
		chromedp.WaitEnabled("#run"),
		chromedp.Click("#run"),
		chromedp.Poll[chromedp.Void](`document.getElementById('answer').textContent.includes('duplicates')`),
		chromedp.Click("#draft"),
		chromedp.WaitEnabled("#confirm"),
		chromedp.Poll[chromedp.Void](`document.getElementById('answer').textContent.includes('Test pin persistence')`),
		chromedp.Click("#disconnect"),
		chromedp.WaitEnabled("#connect"),
	); err != nil {
		t.Fatal(err)
	}
}
