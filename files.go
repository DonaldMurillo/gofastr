package main

import (
	"net/http"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

const filesURL = "/files/"

// registerFiles serves an uploaded file only to callers who can read its job_files row.
func registerFiles(fwApp *framework.App, store upload.Storage) {
	serve := upload.ServeHandler(store)
	files := fwApp.Router().Group("/files", auth.RequireSession(auth.WithRedirectOnFail("/login")))
	files.GetFunc("/{key...}", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("key")
		rows, err := fwApp.Reader(r.Context(), "job_files")
		if err != nil {
			serverError(w, r, "read job files", err)
			return
		}
		found := false
		if textsafe.Storable(key) {
			found, err = rows.Exists(crud.ListOptions{Filters: []filter.ParsedFilter{{Field: "file", Op: filter.OpEq, Value: key}}})
		}
		if err != nil || !found {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		serve(w, r)
	})
}
