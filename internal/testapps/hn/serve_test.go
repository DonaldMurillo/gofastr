package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestAgesAreMeasuredFromTheDatasetsNow(t *testing.T) {
	code, page := get(t, "/newest")
	if code != http.StatusOK || !strings.Contains(page, " ago") || strings.Contains(page, ", 2026") {
		t.Fatalf("GET /newest = %d; its stories should be hours old, measured from refTime, not dated from the wall clock", code)
	}
}

func TestEntitiesServeNoCRUDRoutes(t *testing.T) {
	for _, path := range []string{"/users", "/stories", "/comments"} {
		if _, body := get(t, path); strings.HasPrefix(strings.TrimSpace(body), "{") {
			t.Errorf("GET %s answered from a CRUD route", path)
		}
	}
}

func TestPagesOpenNoLiveChannel(t *testing.T) {
	if _, page := get(t, "/"); strings.Contains(page, "gofastr-sse") {
		t.Fatal("the page asks for the server-push channel")
	}
}

func TestPagesAreCompressed(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	handler(t).ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding %q, want gzip", rec.Header().Get("Content-Encoding"))
	}
}

func TestPageBelowOneIs404(t *testing.T) {
	for _, page := range []string{"0", "-1", "x"} {
		if code, _ := get(t, "/?page="+page); code != http.StatusNotFound {
			t.Errorf("?page=%s = %d, want 404", page, code)
		}
	}
}

func TestStoredTextIsEscapedAndItsURLsLinked(t *testing.T) {
	got := string(render.Join(paragraphList("a <b>tag</b> and https://x.example/y. then <i>tail</i>\n\n<u>no url</u>")...))
	for _, tag := range []string{"b", "i", "u"} {
		if strings.Contains(got, "<"+tag+">") || !strings.Contains(got, "&lt;"+tag+"&gt;") {
			t.Errorf("stored <%s> was not escaped: %s", tag, got)
		}
	}
	if !strings.Contains(got, `href="https://x.example/y"`) || strings.Count(got, "<p") != 2 {
		t.Errorf("want a link without the trailing dot and two paragraphs: %s", got)
	}
}
