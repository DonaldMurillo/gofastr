package wasmhost_test

import (
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/wasmhost"
	"github.com/DonaldMurillo/gofastr/internal/wasmhost/wasmtest"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// TestASecondCopyOfTheAppStopsTheFirst takes the epoch the way a newer worker
// does when it starts, and expects the older one to save nothing more.
//
//gofastr:test-reads framework/internal/jshost/
func TestASecondCopyOfTheAppStopsTheFirst(t *testing.T) {
	files, err := wasmhost.Browser(wasmtest.Build(t, "../../framework/internal/jshost/testdata/app"), nil)
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(wasmtest.StaticHost(files))
	defer host.Close()
	ctx := chromedptest.Context(t, chromedptest.Timeout(2*time.Minute))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(host.URL+"/env"))
	if err := chromedptest.Poll(ctx, `!document.getElementById("status")`, time.Minute); err != nil {
		t.Fatalf("the app did not start: %v", err)
	}
	var got []string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(async () => {
		const save = async (body) => String((await fetch("/save", {method: "POST", body})).status);
		const load = async () => (await fetch("/load")).text();
		const out = [await save("mine"), await load()];
		const db = await new Promise((resolve) => {
			indexedDB.open("gofastr").onsuccess = ({target}) => resolve(target.result);
		});
		const tx = db.transaction("meta", "readwrite");
		tx.objectStore("meta").put(1000, "epoch");
		await new Promise((resolve) => (tx.oncomplete = resolve));
		db.close();
		return [...out, await save("from the old copy"), await load()];
	})()`, &got, func(p *runtime.EvaluateParams) { p.AwaitPromise = new(true) }))
	want := []string{"200", "mine <nil>", "500", "mine <nil>"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
