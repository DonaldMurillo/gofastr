package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

type paintPair struct {
	A string `json:"a"`
	B int    `json:"10"`
}

type paintFlag bool

// TestSignalPaintMatchesSSRStamp runs one table of values through Bind and
// BindAttr's SSR stamp and through the runtime's paint of the same value
// set client-side (text, a plain attribute, a boolean attribute), and
// requires each node to read the same before and after.
func TestSignalPaintMatchesSSRStamp(t *testing.T) {
	resetForTest()
	t.Cleanup(resetForTest)
	s := "say \"hi\" <b>"
	values := []any{
		"", "plain", "a<b & c>d", "false", "0", true, false, paintFlag(false),
		0, 7, -3, int32(0), uint(5), 0.0, math.Copysign(0, -1), 0.1, -2.5, 1e-7, 0.000001,
		1e21, 1.23e23, 123456.5, float32(0.1), float32(1e-7), json.Number("1e-400"),
		json.Number("1e400"), json.Number("-1e400"), json.Number("-0"), json.Number("1.50"),
		int64(1<<53 + 1), int64(-(1<<60 + 1)), uint64(math.MaxUint64),
		nil, []string{"a<b", "c"}, []string{}, []int(nil), map[string]int{"10": 1, "9": 2, "a": 3, "01": 4},
		map[string]any{}, paintPair{A: "&", B: 2}, (*paintPair)(nil), []any{map[string]any{"10": "x", "9": []int{1}}},
		[]byte("hi"), &s,
	}
	st := New("paint")
	var body strings.Builder
	seeds := make([]string, len(values))
	for i, v := range values {
		sl := JSON[any](st, fmt.Sprintf("v%d", i), v)
		ctx := context.Background()
		body.WriteString(string(sl.Bind(ctx, "span", map[string]string{"id": fmt.Sprintf("t%d", i)})))
		body.WriteString(string(sl.BindAttr(ctx, "span", "title", map[string]string{"id": fmt.Sprintf("a%d", i)})))
		body.WriteString(string(sl.BindAttr(ctx, "span", "hidden", map[string]string{"id": fmt.Sprintf("b%d", i)})))
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("value %d (%#v): %v", i, v, err)
		}
		seeds[i] = string(b)
	}
	js, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	read := `(n) => [...Array(n).keys()].map(i => [document.getElementById('t'+i).textContent,
		document.getElementById('a'+i).getAttribute('title'), String(document.getElementById('b'+i).hasAttribute('hidden'))])`
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head><title>paint</title></head><body>%s
<script>window.__ssr = (%s)(%d);</script>
<script src="/__gofastr/runtime.js"></script><p id="ready">ready</p></body></html>`, body.String(), read, len(values))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	seedJSON, _ := json.Marshal(seeds)
	paint := fmt.Sprintf(`(() => { const seeds = %s;
		seeds.forEach((s, i) => window.__gofastr.setSignal('paint.v' + i, JSON.parse(s)));
		return JSON.stringify({ssr: window.__ssr, client: (%s)(seeds.length)}); })()`, seedJSON, read)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var out string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr && typeof window.__gofastr.setSignal === 'function'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(paint, &out),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	var got struct{ SSR, Client [][3]*string }
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got.SSR) != len(values) || len(got.Client) != len(values) {
		t.Fatalf("browser answered %q: %v", out, err)
	}
	modes := [3]string{"text", "title", "hidden"}
	for i, v := range values {
		for m, name := range modes {
			ssr, client := deref(got.SSR[i][m]), deref(got.Client[i][m])
			if ssr != client {
				t.Errorf("%T %s: SSR %s stamps %s, runtime paints %s", v, seeds[i], name, ssr, client)
			}
		}
	}
}

func deref(s *string) string {
	if s == nil {
		return "(absent)"
	}
	return fmt.Sprintf("%q", *s)
}
