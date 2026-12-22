// Command app is what jshost_test.go serves in Node.
package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/internal/jshost"
)

func main() {
	ln, err := jshost.Listen()
	if err != nil {
		panic(err)
	}
	if _, err := jshost.Listen(); err == nil {
		panic("a second Listen in one app succeeded")
	}
	ended := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Add("Set-Cookie", "a=1; Path=/")
		w.Header().Add("Set-Cookie", "b=2; Expires=Wed, 23 Dec 2026 00:00:00 GMT")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"method": r.Method, "uri": r.URL.RequestURI(), "host": r.Host, "x": r.Header["X-Test"], "body": string(body),
			"remote": r.RemoteAddr, "tls": r.TLS != nil, "encoding": r.Header.Get("Accept-Encoding"), "page": r.Header.Get("X-Gofastr-Page"), "answered": r.Header.Get("X-Gofastr-Answered"), "length": r.ContentLength,
			"cookie": r.Header.Get("Cookie"), "origins": r.Header["Origin"],
			"site": r.Header.Get("Sec-Fetch-Site"), //gofastr:allow(GOFASTR1411) shows the tests the header as it came, and decides nothing by it
		})
	})
	mux.HandleFunc("/set", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", r.URL.Query().Get("cookie"))
	})
	mux.HandleFunc("/members", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if !strings.Contains(r.Header.Get("Cookie"), "strict=1") && handler.IsCrossSiteRequest(r) {
			w.Header().Set("Refresh", "0;url="+r.URL.RequestURI())
			_, _ = io.WriteString(w, `<meta name="referrer" content="no-referrer">once more`)
			return
		}
		_, _ = fmt.Fprintf(w, "members %s", r.Header.Get("Cookie"))
	})
	mux.HandleFunc("/passed", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Gofastr-Answer", "network")
		w.Header().Set("X-Gofastr-Tell", "https://elsewhere.example/told?"+r.URL.RawQuery)
		if r.URL.RawQuery == "token" {
			w.Header().Set("X-Gofastr-Csrf", "of the server")
		}
		w.Header().Set("Set-Cookie", "app=1; Path=/")
		_, _ = fmt.Fprintf(w, "the app's own answer to %q", body)
	})
	var told []string
	var telling sync.Mutex
	mux.HandleFunc("/told", func(w http.ResponseWriter, r *http.Request) {
		telling.Lock()
		defer telling.Unlock()
		if r.Method == http.MethodPost {
			told = append(told, r.URL.RawQuery+" "+r.Header.Get("X-Gofastr-Answered"))
		}
		_ = json.NewEncoder(w).Encode(told)
	})
	mux.HandleFunc("/sum", func(w http.ResponseWriter, r *http.Request) {
		h := sha256.New()
		n, err := io.Copy(h, r.Body)
		_, _ = fmt.Fprintf(w, "%d %x %v", n, h.Sum(nil), err)
	})
	mux.HandleFunc("/large", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("0123456789abcdef", 1<<17))
	})
	mux.HandleFunc("/stream", func(w http.ResponseWriter, r *http.Request) {
		for i := 0; ; i++ {
			_, _ = fmt.Fprintf(w, "tick %d\n", i)
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				ended <- r.Context().Err().Error()
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	})
	mux.HandleFunc("/ended", func(w http.ResponseWriter, _ *http.Request) {
		select {
		case why := <-ended:
			_, _ = io.WriteString(w, why)
		case <-time.After(5 * time.Second):
			http.Error(w, "the stream still runs", http.StatusGatewayTimeout)
		}
	})
	mux.HandleFunc("/slow", func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		ended <- r.Context().Err().Error()
	})
	mux.HandleFunc("/empty", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("/save", func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if err := os.WriteFile("/kept.txt", data, 0o600); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
	mux.HandleFunc("/load", func(w http.ResponseWriter, _ *http.Request) {
		data, err := os.ReadFile("/kept.txt")
		_, _ = fmt.Fprintf(w, "%s %v", data, err)
	})
	mux.HandleFunc("/env", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, os.Getenv(r.URL.Query().Get("name")))
	})
	mux.HandleFunc("/fetch", func(w http.ResponseWriter, r *http.Request) {
		resp, err := http.Post(r.URL.Query().Get("url"), "text/plain", strings.NewReader("out"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		_, _ = fmt.Fprintf(w, "%d %s %v", resp.StatusCode, body, err)
	})
	mux.HandleFunc("/background", func(http.ResponseWriter, *http.Request) {
		go func() {
			for range time.Tick(5 * time.Millisecond) {
				fmt.Println("still running")
			}
		}()
	})
	mux.HandleFunc("/later", func(http.ResponseWriter, *http.Request) { time.AfterFunc(time.Hour, func() {}) })
	mux.HandleFunc("/exit", func(http.ResponseWriter, *http.Request) {
		fmt.Fprintln(os.Stderr, "the last words")
		os.Exit(3)
	})
	panic(http.Serve(ln, mux))
}
