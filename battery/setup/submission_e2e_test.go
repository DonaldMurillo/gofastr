package setup

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestWizardRetryKeepsPublicInput(t *testing.T) {
	browser := chromedptest.BrowserPath(t)
	r := New(Config{DisableToken: true, Complete: func(context.Context) (bool, error) { return false, nil }, Steps: []Step{{
		Name: "admin", Title: pageContinue, Fields: []Field{
			{Name: "email", Label: pageContinue},
			{Name: "password", Label: pageContinue, Secret: true, Validate: func(string) error { return i18n.NewError(pageStepFailed) }},
		},
	}}})
	srv := httptest.NewServer(r.Handler(func() {}, nil, nil))
	defer srv.Close()
	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(browser)))
	var email, secret string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/setup"),
		chromedp.WaitVisible(chromedp.ID(`setup-field-email`)),
		chromedp.SetValue(chromedp.ID(`setup-field-email`), "operator@example.com"),
		chromedp.SetValue(chromedp.ID(`setup-field-password`), "weak"),
		chromedp.Click(chromedp.CSS(`button[type=submit]`)),
		chromedp.WaitVisible(chromedp.CSS(`[aria-invalid=true]`)),
		chromedptest.Into(&email, chromedp.Value(chromedp.ID(`setup-field-email`))),
		chromedptest.Into(&secret, chromedp.Value(chromedp.ID(`setup-field-password`))),
	); err != nil {
		t.Fatal(err)
	}
	if email != "operator@example.com" || secret != "" {
		t.Fatalf("retry email=%q password=%q", email, secret)
	}
	if dir := os.Getenv("GOFASTR_UI_PROOF_DIR"); dir != "" {
		var png []byte
		if err := chromedp.Do(ctx, chromedptest.Into(&png, chromedp.FullScreenshot(90))); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "setup-retry.png"), png, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
