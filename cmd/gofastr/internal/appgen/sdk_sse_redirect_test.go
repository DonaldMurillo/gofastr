package appgen

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
)

// The entity client's watch() opens its stream through _send, so a
// redirect answering the event stream is refused like any other call's,
// never followed with the token on it.
func TestJSWatchRefusesRedirects(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/_events") {
			http.Redirect(w, r, "/followed", http.StatusTemporaryRedirect)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
	}))
	t.Cleanup(srv.Close)

	decl := framework.EntityDeclaration{
		Name:   "posts",
		Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}},
	}
	spec := sdkSpec{
		App: "app", SDKVersion: "0.0.0", GofastrVersion: "dev", Module: "local/app-sdk",
		Decls:    []framework.EntityDeclaration{decl},
		Entities: []cliEntity{buildEntityModel(decl, cliVerbs)},
	}
	dir := t.TempDir()
	for _, f := range renderSDKJSFiles(spec) {
		if err := os.WriteFile(filepath.Join(dir, f.Name), []byte(f.Content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := `
import { Client, ApiError } from "./client.js";
const api = new Client({ baseURL: process.argv[2], token: "tok-1" });
try {
  await api.posts.watch(() => {});
  console.log("resolved");
} catch (err) {
  console.log(err instanceof ApiError ? "ApiError " + err.status : "other " + err);
}
`
	if err := os.WriteFile(filepath.Join(dir, "watch.mjs"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, "watch.mjs", srv.URL)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "ApiError 307" {
		t.Errorf("watch() over a redirect = %q, want ApiError 307", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || !strings.HasSuffix(seen[0], "/_events Bearer tok-1") {
		t.Errorf("requests = %q, want only the event stream, carrying the token", seen)
	}
}
