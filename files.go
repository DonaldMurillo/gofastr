package main

import (
	"context"
	"fmt"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

const filesURL = "/files/"

// serveFiles streams a stored file to a caller who can read the job_files row
// that holds it. A key of another company, or of another technician's job, is
// the same 404 as a key that does not exist.
func serveFiles(fw *framework.App, store upload.Storage) http.Handler {
	serve := upload.ServeHandler(store)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		files, err := fw.Reader(r.Context(), "job_files")
		if err != nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		ok, err := files.Exists(crud.ListOptions{
			Where: &filter.Predicate{Field: "file", Op: filter.OpEq, Value: r.PathValue("key")},
		})
		if err != nil || !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		serve(w, r)
	})
}

// deleteFilesWithJob removes a job's files through their own handler, which
// also deletes the stored objects. A database cascade would leave them behind.
func deleteFilesWithJob(fw *framework.App) {
	framework.OnBeforeDelete(fw, "jobs", func(ctx context.Context, id string) error {
		files := fw.MustCrudHandler("job_files")
		rows, err := files.ListAll(ctx, crud.ListOptions{
			Where: &filter.Predicate{Field: "job_id", Op: filter.OpEq, Value: id}, Limit: 1000,
		})
		if err != nil {
			return err
		}
		for _, row := range rows {
			if err := files.DeleteOne(ctx, fmt.Sprint(row["id"])); err != nil {
				return err
			}
		}
		return nil
	})
}
