package main

import (
	"net/http"
	"path/filepath"

	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

const filesURL = "/uploads/"

// uploadDir keeps uploads next to the database, outside the release folder.
func uploadDir() string { return filepath.Join(getEnv("DATA_DIR", "."), "uploads") }

// serveFile streams a stored file to a caller who may read the attachment
// that owns it. Everyone else gets the 404 a missing file gets.
func serveFile(fw *framework.App, store upload.Storage) http.HandlerFunc {
	serve := upload.ServeHandler(store)
	return func(w http.ResponseWriter, r *http.Request) {
		attachments, err := fw.Reader(r.Context(), "attachments")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		owned, err := attachments.Exists(crud.ListOptions{
			Where: &filter.Predicate{Field: "file", Op: filter.OpEq, Value: r.PathValue("key")},
		})
		if err != nil || !owned {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		serve(w, r)
	}
}
