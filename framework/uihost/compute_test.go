package uihost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/compute"
	"github.com/DonaldMurillo/gofastr/core/render"
	_ "github.com/DonaldMurillo/gofastr/framework/ui"
)

func TestUIHostServesComputeAssets(t *testing.T) {
	const worker = "self.onmessage=function(){}"
	compute.RegisterWorker("uihost-worker", []byte(worker))
	asset, _ := compute.LookupWorker("uihost-worker")
	ds := newTestUIHost()

	page := httptest.NewRecorder()
	ds.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("page status=%d", page.Code)
	}
	if body := page.Body.String(); !strings.Contains(body, `id="gofastr-compute-assets"`) ||
		!strings.Contains(body, `"uihost-worker":{"js":"`+asset.Hash()+`"}`) {
		t.Fatalf("page missing compute manifest: %s", body)
	}

	rec := httptest.NewRecorder()
	path := "/__gofastr/compute/uihost-worker.js?v=" + asset.Hash()
	ds.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("asset status=%d body=%q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/javascript; charset=utf-8" {
		t.Fatalf("Content-Type=%q", got)
	}
	if rec.Body.String() != worker {
		t.Fatalf("body=%q", rec.Body.String())
	}
}

type dictateMarkupScreen struct{}

func (dictateMarkupScreen) Render() render.HTML {
	return render.HTML(`<main><textarea id="note" data-cui-dictate=""></textarea></main>`)
}

type dictateAsideFill struct{}

func (dictateAsideFill) Render() render.HTML {
	return render.HTML(`<aside><textarea id="aside-note" data-cui-dictate=""></textarea></aside>`)
}

func TestDictateTemplateInPartialsPartsAndStatic(t *testing.T) {
	a := app.NewApp("dictate-host")
	aside := app.NewOutlet("aside", app.OutletOptions{
		Deferred: true,
		Loading:  &app.Loading{Show: app.LoadingComponent(render.Text("LOADING"))},
	})
	shell := app.NewLayout("shell", app.LayoutSpec{
		Outlets: []*app.Outlet{aside},
	}, func(_ context.Context, l *app.LayoutTree) render.HTML {
		return render.Join(l.Primary(), l.Place(aside))
	})
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/", &partsPage{html: "HOME"}), nil)
	a.RegisterScreen(app.NewScreen("/write", dictateMarkupScreen{}).Fill(aside, dictateAsideFill{}), nil)
	ds := New(a)

	// Partial navigation envelope includes dictate template BEFORE the partial head carrier.
	req := httptest.NewRequest(http.MethodGet, "http://localhost/write", nil)
	req.Header.Set("X-Gofastr-Navigate", "1")
	req.Header.Set("X-Gofastr-Fills", "2")
	req.Header.Set("X-Gofastr-From", "/")
	rec := httptest.NewRecorder()
	ds.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("partial status=%d", rec.Code)
	}
	body := rec.Body.String()
	tplAt := strings.Index(body, `<template data-cui-dictate-button="">`)
	headAt := strings.Index(body, "data-cui-page-head=")
	if tplAt < 0 || headAt < 0 || tplAt > headAt {
		t.Fatalf("envelope dictate template ordering invalid (tplAt=%d headAt=%d):\n%s", tplAt, headAt, body)
	}

	// Plain (non-envelope) partial also emits dictate template BEFORE the partial head carrier.
	plainApp := app.NewApp("dictate-plain")
	plainApp.Register("/", &partsPage{html: "HOME"}, nil)
	plainApp.Register("/write", dictateMarkupScreen{}, nil)
	plainHost := New(plainApp)
	plainReq := httptest.NewRequest(http.MethodGet, "http://localhost/write", nil)
	plainReq.Header.Set("X-Gofastr-Navigate", "1")
	plainReq.Header.Set("X-Gofastr-From", "/")
	plainRec := httptest.NewRecorder()
	plainHost.ServeHTTP(plainRec, plainReq)
	if plainRec.Code != http.StatusOK {
		t.Fatalf("plain partial status=%d", plainRec.Code)
	}
	plainBody := plainRec.Body.String()
	plainTplAt := strings.Index(plainBody, `<template data-cui-dictate-button="">`)
	plainHeadAt := strings.Index(plainBody, "data-cui-page-head=")
	if plainTplAt < 0 || plainHeadAt < 0 || plainTplAt > plainHeadAt {
		t.Fatalf("plain partial dictate template ordering invalid (tplAt=%d headAt=%d):\n%s", plainTplAt, plainHeadAt, plainBody)
	}

	// Deferred part request includes dictate template when part emits data-cui-dictate.
	partReq := httptest.NewRequest(http.MethodGet, "http://localhost/write", nil)
	partReq.Header.Set("X-Gofastr-Navigate", "1")
	partReq.Header.Set("X-Gofastr-Part", "l:shell#aside")
	for _, c := range rec.Result().Cookies() {
		partReq.AddCookie(c)
	}
	partRec := httptest.NewRecorder()
	ds.ServeHTTP(partRec, partReq)
	if partRec.Code != http.StatusOK {
		t.Fatalf("part status=%d body=%q", partRec.Code, partRec.Body.String())
	}
	if !strings.Contains(partRec.Body.String(), `<template data-cui-dictate-button="">`) {
		t.Fatalf("part missing dictate template:\n%s", partRec.Body.String())
	}

	// Static page render includes dictate template INSIDE </body> (never after </html>).
	htmlOut, _, err := ds.RenderStaticPageResult(context.Background(), "/write")
	if err != nil {
		t.Fatalf("RenderStaticPageResult: %v", err)
	}
	staticTplAt := strings.Index(htmlOut, `<template data-cui-dictate-button="">`)
	bodyEnd := strings.Index(htmlOut, "</body>")
	if staticTplAt < 0 || bodyEnd < 0 || staticTplAt > bodyEnd {
		t.Fatalf("static page dictate template not before </body> (tplAt=%d bodyEnd=%d):\n%s", staticTplAt, bodyEnd, htmlOut)
	}
}
