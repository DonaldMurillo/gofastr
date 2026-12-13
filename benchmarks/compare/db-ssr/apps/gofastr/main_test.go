package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommentValidationAndMissingArticleNotFound(t *testing.T) {
	store, err := OpenArticleDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("OpenArticleDB: %v", err)
	}
	defer store.db.Close()
	h := newApp(store, true).Router()

	for _, badID := range []string{"01", "+1", "0", "-1", "42abc"} {
		req := httptest.NewRequest(http.MethodPost, "/api/articles/"+badID+"/comments", strings.NewReader(`{"author_name":"Ada","body":"Note"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST /api/articles/%s/comments status = %d, want 400", badID, rec.Code)
		}
	}

	reqMissing := httptest.NewRequest(http.MethodPost, "/api/articles/501/comments", strings.NewReader(`{"author_name":"Ada","body":"Note"}`))
	reqMissing.Header.Set("Content-Type", "application/json")
	recMissing := httptest.NewRecorder()
	h.ServeHTTP(recMissing, reqMissing)
	if recMissing.Code != http.StatusNotFound {
		t.Fatalf("POST /api/articles/501/comments status = %d, want 404", recMissing.Code)
	}
	var count int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM comments`).Scan(&count); err != nil {
		t.Fatalf("count comments: %v", err)
	}
	if count != 1500 {
		t.Errorf("comment count after rejected 404 POST = %d, want 1500", count)
	}
}

func TestCommentBodyRefusalContracts(t *testing.T) {
	store, err := OpenArticleDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("OpenArticleDB: %v", err)
	}
	defer store.db.Close()
	h := newApp(store, true).Router()

	oversized := `{"author_name":"Ada","body":"` + strings.Repeat("x", (1<<20)+16) + `"}`
	cases := []struct {
		name string
		ct   string
		body string
		want int
	}{
		{"text/plain rejected", "text/plain", `{"author_name":"Ada","body":"Note"}`, http.StatusUnsupportedMediaType},
		{"trailing object rejected", "application/json", `{"author_name":"Ada","body":"Note"}{}`, http.StatusBadRequest},
		{"oversized json returns 413", "application/json", oversized, http.StatusRequestEntityTooLarge},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost, "/api/articles/42/comments", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", tc.ct)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
	var count int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM comments`).Scan(&count); err != nil {
		t.Fatalf("count comments: %v", err)
	}
	if count != 1500 {
		t.Errorf("comment count after refused POSTs = %d, want 1500", count)
	}
}

func TestClosedDBReturns500WithoutLeakingErrorText(t *testing.T) {
	store, err := OpenArticleDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("OpenArticleDB: %v", err)
	}
	defer store.db.Close()
	h := newApp(store, true).Router()
	if err := store.db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	cases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/", ""},
		{http.MethodGet, "/articles", ""},
		{http.MethodGet, "/articles/42", ""},
		{http.MethodPost, "/api/articles/42/comments", `{"author_name":"Ada","body":"Note"}`},
		{http.MethodPost, "/__bench/reset", ""},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusInternalServerError {
				t.Errorf("%s %s status = %d, want 500", tc.method, tc.path, rec.Code)
			}
			if strings.Contains(strings.ToLower(rec.Body.String()), "database is closed") {
				t.Errorf("%s %s leaked raw SQLite error in body: %s", tc.method, tc.path, rec.Body.String())
			}
		})
	}
}
