package mediatype

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	coremt "github.com/DonaldMurillo/gofastr/core/mediatype"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestBrowserChecksMatchFold(t *testing.T) {
	types := []string{
		"application/json", "Application/JSON; charset=utf-8", "APPLICATION/JSON",
		"application/problem+json", "text/plain", "",
		"text/html", "TEXT/HTML; charset=utf-8", "Text/Html", " text/html", "application/xhtml+xml",
	}
	enc, err := json.Marshal(types)
	if err != nil {
		t.Fatal(err)
	}
	script := "(() => {\n" + WithJSONResponseCheck(jsonResponseCheckMarker) + WithHTMLResponseCheck(htmlResponseCheckMarker) + `
const html = r => { try { htmlOnly(r); return true; } catch { return false; } };
return ` + string(enc) + `.map(ct => { const r = { status: 200, headers: { get: () => ct } }; return [isJSON(r), html(r)]; });
})()`
	var got [][2]bool
	if err := chromedp.Do(chromedptest.Context(t), chromedptest.EvalInto(script, &got)); err != nil {
		t.Fatal(err)
	}
	for i, ct := range types {
		folded := coremt.Fold(ct)
		want := [2]bool{strings.Contains(folded, "application/json"), strings.HasPrefix(folded, "text/html")}
		if got[i] != want {
			t.Errorf("Content-Type %q: browser [json html] = %v, Go with mediatype.Fold = %v", ct, got[i], want)
		}
	}
}
