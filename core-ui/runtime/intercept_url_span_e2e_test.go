package runtime

import (
	"fmt"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestPaneURLWritesKeepQueryInPane(t *testing.T) {
	chromedptest.Parallel(t)
	for _, write := range []struct {
		name string
		url  string
	}{
		{name: "query", url: `'?p=2'`},
		{name: "hash", url: `'#details'`},
		{name: "absolute", url: `location.origin+'/rec/a?p=2#details'`},
	} {
		for _, replace := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/replace=%t", write.name, replace), func(t *testing.T) { paneURLWriteKeepsQuery(t, write.url, replace) })
		}
	}
}

// paneURLWriteKeepsQuery writes url from an open record pane, replacing
// the entry when replace, then follows a query link and closes the pane.
func paneURLWriteKeepsQuery(t *testing.T, url string, replace bool) {
	site := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(site.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	stackStep(t, ctx, 0)
	if !interceptWait(ctx, `!!document.getElementById('a-sort')`) {
		t.Fatal("record pane did not open")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`window.__gofastr._pushURL(%s,{replace:%t})`, url, replace)),
		chromedp.Click(chromedp.ID("a-sort")),
		chromedp.Poll[chromedp.Void](`location.search==='?sort=name'`),
	)
	snapshot := readStack(ctx)
	if len(snapshot.Layers) != 1 || snapshot.Main != "list-main" || !idListHas(snapshot.Layers[0].IDs, "rec-a-sorted") {
		t.Fatalf("resolved pane URL lost its query navigation: %+v", snapshot)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true}))`))
	if !interceptWait(ctx, `location.pathname==='/list' && !document.getElementById('cui-intercept')`) {
		t.Fatalf("closing the pane did not consume its URL writes: %+v", readStack(ctx))
	}
}

func TestPaneURLWritesCloseToBase(t *testing.T) {
	chromedptest.Parallel(t)
	for _, nested := range []bool{false, true} {
		t.Run(map[bool]string{false: "single", true: "nested"}[nested], func(t *testing.T) { paneURLWritesCloseToBase(t, nested) })
	}
}

// paneURLWritesCloseToBase writes three URLs from an open pane, nested
// over a second pane when nested, and closes it.
func paneURLWritesCloseToBase(t *testing.T, nested bool) {
	site := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(site.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	stackStep(t, ctx, 0)
	if !interceptWait(ctx, `!!document.getElementById('rec-a')`) {
		t.Fatal("record pane did not open")
	}
	if nested {
		stackStep(t, ctx, 1)
		if !interceptWait(ctx, `!!document.getElementById('rel-r1')`) {
			t.Fatal("nested pane did not open")
		}
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr._pushURL(location.pathname+'?page=2');window.__gofastr._pushURL(location.pathname+'?page=3');window.__gofastr._pushURL(location.pathname+'?page=4',{replace:true});document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true}));true`))
	want := `location.pathname==='/list' && !document.getElementById('rec-a')`
	if nested {
		want = `location.pathname==='/rec/a' && !location.search && !!document.getElementById('rec-a') && !document.getElementById('rel-r1')`
	}
	if !interceptWait(ctx, want) {
		t.Fatalf("pane URL writes escaped its history span: %+v", readStack(ctx))
	}
}

func TestPaneURLWriteOutsideRouteNavigatesPage(t *testing.T) {
	chromedptest.Parallel(t)
	site := startInterceptStackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	if err := chromedp.Do(ctx, chromedp.Navigate(site.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID("ready"))); err != nil {
		t.Fatal(err)
	}
	stackStep(t, ctx, 0)
	if err := chromedp.Do(ctx,
		chromedp.WaitVisible(chromedp.ID("a-sort")),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._pushURL(location.origin+'/plain?p=2')`),
		chromedp.Click(chromedp.ID("a-sort")),
		chromedp.Poll[chromedp.Void](`document.getElementById('plain-screen')?.textContent==='plain /rec/a?sort=name' && !document.getElementById('cui-intercept')`),
	); err != nil {
		t.Fatal(err)
	}
}
