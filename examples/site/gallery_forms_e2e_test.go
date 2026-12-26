package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework/gallery"
)

// Each form guide submits cleanly in the browser and updates server-rendered
// state, and the gallery demo-form fallback still answers 303 for each slug.
func TestGalleryFormPostsSucceed(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	cases := []struct {
		slug   string
		submit string
		check  string
	}{
		{
			slug:   "form",
			submit: `(()=>{const f=document.getElementById('guide-form-errors');if(!f)throw Error('demo form missing');f.querySelector('input[name="guide-slug"]').value='atlas';f.querySelector('input[name="guide-seat-limit"]').value='12';f.querySelector('button[type="submit"]').click()})()`,
			check:  `new URLSearchParams(location.search).get('guide-slug') === 'atlas'`,
		},
		{
			slug:   "formrepeater",
			submit: `(()=>{const btn=document.querySelector('#guide-fr-form .fui-form-repeater__add');if(!btn)throw Error('add button missing');btn.click()})()`,
			check:  `new URLSearchParams(location.search).get('guide-headers_add') === '1' && (document.querySelector('[data-guide-fr-payload]')?.textContent || '').includes('3 rows')`,
		},
		{
			slug:   "repeater",
			submit: `(()=>{const btn=document.querySelector('#guide-rep-template-form .fui-repeater__add');if(!btn)throw Error('add button missing');btn.click()})()`,
			check:  `new URLSearchParams(location.search).get('guide-reviewers_add') === '1' && (document.querySelector('[data-guide-rep-payload]')?.textContent || '').includes('3 reviewer rows')`,
		},
		{
			slug:   "conditionalfield",
			submit: `(()=>{const f=document.getElementById('guide-cf-form');if(!f)throw Error('demo form missing');f.querySelector('input[name="guide-target"][value="self"]').click();f.querySelector('button[type="submit"]').click()})()`,
			check:  `new URLSearchParams(location.search).get('guide-target') === 'self' && (document.querySelector('[data-guide-cf-payload]')?.textContent || '').includes('target=self')`,
		},
	}
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	for _, tc := range cases {
		t.Run(tc.slug, func(t *testing.T) {
			resp, err := client.Post(base+gallery.DemoFormPath+"?demo="+tc.slug, "application/x-www-form-urlencoded", strings.NewReader("ok=1"))
			if err != nil {
				t.Fatalf("POST demo-form: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("demo form answered %d, want 303 back to the demo", resp.StatusCode)
			}

			ctx := newE2EBrowserCtx(t)
			if err := chromedp.Do(ctx,
				chromedp.Navigate(base+"/components/"+tc.slug), pageReady(),
				chromedp.Evaluate[chromedp.Void](tc.submit),
				chromedp.Poll[chromedp.Void](tc.check, chromedp.WithPollingTimeout(5*time.Second)),
			); err != nil {
				t.Fatal(err)
			}
		})
	}
}
