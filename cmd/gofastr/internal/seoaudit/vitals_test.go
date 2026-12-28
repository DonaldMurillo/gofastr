package seoaudit

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

// This signed-out page intentionally opts out of search indexing. Its
// users still experience the delayed response, jumping hero and slow key.
func TestBrowserVitals(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		time.Sleep(2600 * time.Millisecond)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><title>Demo</title>
<meta name="robots" content="noindex">
<style>body{margin:0} main{height:45vh;background:navy;color:white}</style></head>
<body><main><button>Example</button></main>
<script>
requestAnimationFrame(()=>requestAnimationFrame(()=>{
  document.querySelector('main').style.marginTop='40vh';
}));
document.addEventListener('keydown',e=>{
  if (e.key==='Tab') {
    const end=performance.now()+275;
    while(performance.now()<end){}
    document.body.style.background='silver';
  }
});
</script></body></html>`)
	}))
	defer server.Close()
	pass, err := contracts.NewPass(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	audit, err := Audit(pass, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(audit.Pages) != 1 || !audit.Pages[0].Excluded {
		t.Fatalf("unexpected pages: %+v", audit.Pages)
	}
	v := audit.Pages[0].Vitals
	if v == nil || v.LCPMillis == nil || v.CLS == nil || v.INPMillis == nil {
		t.Fatalf("missing measurements: %+v", v)
	}
	t.Logf("LCP %.1f ms, CLS %.4f, INP %.1f ms", *v.LCPMillis, *v.CLS, *v.INPMillis)
	if *v.LCPMillis <= 2500 || *v.CLS <= 0.1 || *v.INPMillis <= 200 {
		t.Fatal("missed a deliberately slow or unstable interaction")
	}
	report, err := contracts.Run(pass, contracts.RunOptions{Analyzers: []string{"seo"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{contracts.RuleSEOLCP, contracts.RuleSEOCLS, contracts.RuleSEOINP} {
		only := report.Only(id)
		if only.Passed() || len(only.Diagnostics) != 1 || only.Diagnostics[0].Evidence["value"] == "" {
			t.Errorf("expected %s error with measurement, got %+v", id, only)
		}
	}
}
