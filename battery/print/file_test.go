package print

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
)

func fileApp(t *testing.T, refuse func(http.ResponseWriter, *http.Request, int)) (*Battery, *framework.App) {
	t.Helper()
	app := framework.NewApp()
	app.Router().Get("/app.css", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(":root{--from-the-app:1}"))
	}))
	b := New(Config{AppCSSURL: "/app.css", Refuse: refuse, DefaultAccess: RequireOwner(func(_ *http.Request, user any) bool { return user == "ruth" })})
	b.Document(Document{Name: "invoice", Path: "/invoice/{id}", Title: "Invoice", AutoPrint: true, Stylesheet: ".sum{color:red}", Build: func(r *http.Request) (component.Component, error) {
		if router.Param(r, "id") != "a 7" {
			return nil, ErrNotFound
		}
		return stubDoc{html: render.HTML("<p>Seven</p>")}, nil
	}})
	if err := b.Init(app); err != nil {
		t.Fatal(err)
	}
	return b, app
}

func TestFileOpensWithoutTheApp(t *testing.T) {
	b, app := fileApp(t, nil)
	ruth := handler.SetUser(context.Background(), "ruth")
	page, err := b.File(ruth, "invoice", map[string]string{"id": "a 7"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<p>Seven</p>", "--from-the-app:1", ".sum{color:red}", "@page", "<title>Invoice</title>"} {
		if !strings.Contains(page, want) {
			t.Errorf("the file lacks %q", want)
		}
	}
	for _, not := range []string{"<script", "<link", "/app.css"} {
		if strings.Contains(page, not) {
			t.Errorf("the file needs the app: %q", not)
		}
	}
	// The page itself still links the stylesheet and opens the dialog.
	r, err := http.NewRequestWithContext(ruth, http.MethodGet, "/print/invoice/a%207", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	if rec := serve(app.Router(), r); !strings.Contains(rec, `href="/app.css"`) || !strings.Contains(rec, autoPrintSuffix) {
		t.Errorf("the page changed: %s", rec)
	}
}

func TestFileAsksTheAccessPolicy(t *testing.T) {
	// The app's own page for a dead link is never taken for the document.
	for name, refuse := range map[string]func(http.ResponseWriter, *http.Request, int){
		"no page of its own": nil,
		"a page of its own":  func(w http.ResponseWriter, _ *http.Request, _ int) { _, _ = w.Write([]byte("Sorry, not found")) },
		"a redirect":         func(w http.ResponseWriter, r *http.Request, _ int) { http.Redirect(w, r, "/", http.StatusSeeOther) },
	} {
		t.Run(name, func(t *testing.T) { fileRefuses(t, refuse) })
	}
}

func fileRefuses(t *testing.T, refuse func(http.ResponseWriter, *http.Request, int)) {
	b, _ := fileApp(t, refuse)
	ruth, sam := handler.SetUser(context.Background(), "ruth"), handler.SetUser(context.Background(), "sam")
	for name, c := range map[string]struct {
		ctx     context.Context
		doc, id string
		want    error
	}{
		"nobody":           {context.Background(), "invoice", "a 7", ErrForbidden},
		"somebody else":    {sam, "invoice", "a 7", ErrForbidden},
		"no such record":   {ruth, "invoice", "8", ErrNotFound},
		"no such document": {ruth, "receipt", "a 7", ErrNotFound},
	} {
		if page, err := b.File(c.ctx, c.doc, map[string]string{"id": c.id}); !errors.Is(err, c.want) || page != "" {
			t.Errorf("%s: %q, %v", name, page, err)
		}
	}
}

func serve(h http.Handler, r *http.Request) string {
	w := &page{head: http.Header{}}
	h.ServeHTTP(w, r)
	return w.String()
}
