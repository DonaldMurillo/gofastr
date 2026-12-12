package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestClosedDBReturns500WithoutLeakingDiagnostics(t *testing.T) {
	store, err := OpenArticleDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("OpenArticleDB: %v", err)
	}
	h := newMux(store, true)

	// Verify /articles?page=999 clamps the displayed page number to totalPages.
	reqClamp := httptest.NewRequest(http.MethodGet, "/articles?page=999", nil)
	recClamp := httptest.NewRecorder()
	h.ServeHTTP(recClamp, reqClamp)
	if recClamp.Code != http.StatusOK {
		t.Fatalf("GET /articles?page=999 status = %d, want 200", recClamp.Code)
	}
	clampBody := recClamp.Body.String()
	if !strings.Contains(clampBody, "(page 25 of 25)") {
		t.Errorf("GET /articles?page=999 missing clamped page text '(page 25 of 25)' in response")
	}
	if strings.Contains(strings.ToLower(clampBody), "page 999") {
		t.Errorf("GET /articles?page=999 displayed unclamped page 999 in response")
	}

	if err := store.db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/"},
		{http.MethodGet, "/articles"},
		{http.MethodGet, "/articles/42"},
		{http.MethodPost, "/__bench/reset"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusInternalServerError {
				t.Errorf("%s %s status = %d, want 500", tc.method, tc.path, rec.Code)
			}
			body := strings.ToLower(rec.Body.String())
			if strings.Contains(body, "database is closed") || strings.Contains(body, "sql:") {
				t.Errorf("%s %s leaked raw SQLite error in body: %s", tc.method, tc.path, rec.Body.String())
			}
		})
	}
}
