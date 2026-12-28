package main

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

//gofastr:test-reads examples/spa/static/
func TestSPAPublicPages(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	db := openSpaTestDB(t)
	app := buildApp(db)
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatal(err)
	}
	if err := seed(db); err != nil {
		t.Fatal(err)
	}
	mountSPA(app, db)
	server := httptest.NewServer(app.Router())
	defer server.Close()
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
	for _, path := range []string{"/", "/about", "/projects", "/articles", "/articles/a1"} {
		var title, canonical string
		if err := chromedp.Run(ctx,
			chromedp.Navigate(server.URL+path),
			chromedp.Text("main h1", &title, chromedp.ByQuery),
			chromedp.Evaluate(`document.querySelector('link[rel="canonical"]').href`, &canonical),
		); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if title == "" || canonical != "https://spa.example"+path {
			t.Errorf("%s: heading %q, canonical %q", path, title, canonical)
		}
	}
}
