package appgen

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/file"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// TestJSSDKUploadGuards runs the generated client.js in Chrome against a
// stub that records what arrives. A write the server would refuse throws
// before it is sent; a good one goes as multipart with parts by column.
func TestJSSDKUploadGuards(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("boots Chrome")
	}
	clientJS := uploadClientJS(t)
	stub := &uploadStub{parts: map[string]string{}}
	base := serveUploadStub(t, clientJS, stub)

	scenario := fmt.Sprintf(`(async () => {
  const { Client } = await import('/client.js');
  const api = new Client({ baseURL: location.origin });
  const max = %d;
  const body = %d;
  const blob = (n) => new File([new Uint8Array(n)], 'logo.png');
  const refused = (p) => p.then(() => 'sent', (e) => String(e.message));
  const r = {
    tooBig: await refused(api.customers.create({ name: 'a', logo: blob(max + 1) })),
    // The files alone fit by 100 bytes; the part framing does not.
    bodyTooBig: await refused(api.customers.create({ name: 'a', logo: blob(max), contract: blob(body - max - 100) })),
    nullValue: await refused(api.customers.create({ name: null, logo: blob(3) })),
    unknown: await refused(api.customers.create({ nope: 1, logo: blob(3) })),
    batch: await refused(api.customers.batchCreate([{ name: 'a', logo: blob(3) }])),
  };
  const created = await api.customers.create({ name: 'Acme', planTier: 'pro', logo: new File(['PNG'], 'a.png') });
  r.createdID = created.id;
  window.__result = r;
})().catch((e) => { window.__result = { fatal: String((e && e.stack) || e) }; });
true`, file.MaxProcessFileSize, crud.MaxMultipartBodyBytes)

	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	var r map[string]any
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/harness"),
		chromedp.WaitReady(chromedp.CSS("body")),
		chromedp.Evaluate[chromedp.Void](scenario),
		chromedptest.PollInto(`window.__result`, &r, chromedp.WithPollingTimeout(60*time.Second)),
	); err != nil {
		t.Fatalf("browser: %v", err)
	}
	if fatal, ok := r["fatal"]; ok {
		t.Fatalf("scenario failed in the browser: %v", fatal)
	}
	for key, want := range map[string]string{
		"tooBig":     "over the server's limit of 32 MiB per file",
		"bodyTooBig": "request is over the server's limit of 64 MiB",
		"nullValue":  "is null",
		"unknown":    "has no column",
		"batch":      "a batch sends JSON",
	} {
		if got, _ := r[key].(string); !strings.Contains(got, want) {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	stub.check(t, r)
}

// uploadClientJS renders the JS SDK for the upload entity and checks
// its batch types take no Blob.
func uploadClientJS(t *testing.T) string {
	spec, err := buildSDKSpec([]framework.EntityDeclaration{uploadDecl()}, &SdkOptions{name: "uploads", sdkVersion: "0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	files, err := renderSDKFiles(spec, []string{"js"}, false)
	if err != nil {
		t.Fatal(err)
	}
	var clientJS, clientDTS string
	for _, f := range files {
		switch f.Name {
		case "js/client.js":
			clientJS = f.Content
		case "js/client.d.ts":
			clientDTS = f.Content
		}
	}
	// A batch goes as JSON, so its item types take no Blob.
	for _, want := range []string{
		"batchCreate(items: Array<NoBlob<TInput>>)",
		"batchUpdate(items: Array<NoBlob<TPatch> & TItemKey>)",
	} {
		if !strings.Contains(clientDTS, want) {
			t.Errorf("client.d.ts missing %q", want)
		}
	}
	return clientJS
}

// uploadStub records the multipart writes that reach the server.
type uploadStub struct {
	mu    sync.Mutex
	hits  int
	parts map[string]string
}

func (s *uploadStub) customers(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hits++
	mr, err := r.MultipartReader()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	for {
		p, err := mr.NextPart()
		if err != nil {
			break
		}
		body, _ := io.ReadAll(p)
		s.parts[p.FormName()] = string(body)
		if len(body) > 64 {
			s.parts[p.FormName()] = fmt.Sprintf("<%d bytes>", len(body))
		}
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"data":{"id":"c1","name":"Acme"}}`)
}

// check holds the server to one write, the good one, with its parts by
// column, and the scenario's result r to its id.
func (s *uploadStub) check(t *testing.T, r map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hits != 1 {
		t.Errorf("the server saw %d writes, want only the good one", s.hits)
	}
	if r["createdID"] != "c1" {
		t.Errorf("create returned %v", r["createdID"])
	}
	want := map[string]string{"name": "Acme", "plan_tier": "pro", "logo": "PNG"}
	if len(s.parts) != len(want) {
		t.Errorf("parts = %v, want %v", s.parts, want)
	}
	for k, v := range want {
		if s.parts[k] != v {
			t.Errorf("part %s = %q, want %q", k, s.parts[k], v)
		}
	}
}

// serveUploadStub serves client.js, a harness page and the stub's
// customers endpoint until the test ends.
func serveUploadStub(t *testing.T, clientJS string, stub *uploadStub) string {
	mux := http.NewServeMux()
	mux.HandleFunc("/client.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		fmt.Fprint(w, clientJS)
	})
	mux.HandleFunc("/harness", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "<!doctype html><html><body>harness</body></html>")
	})
	mux.HandleFunc("/customers", stub.customers)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return "http://" + ln.Addr().String()
}
