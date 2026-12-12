package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestClosedDBReturns500WithoutLeakingErrorText(t *testing.T) {
	store, err := OpenArticleDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("OpenArticleDB: %v", err)
	}
	h := newApp(store, true).Router()
	if err := store.db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/"},
		{http.MethodGet, "/articles"},
		{http.MethodGet, "/articles/42"},
		{http.MethodPost, "/__bench/reset"},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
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
