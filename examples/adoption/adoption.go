// Package adoption adds reads to an existing notes service in three steps.
package adoption

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/owner"
)

func addCount(mux *http.ServeMux, db *sql.DB) {
	type summary struct {
		Count int `json:"count"`
	}
	count := handler.HandlerAdapter(func(ctx context.Context, _ struct{}) (summary, error) {
		var out summary
		id, ok := accountID(ctx)
		if !ok {
			return out, handler.Fail(http.StatusUnauthorized, handler.ReasonAuthenticationRequired)
		}
		err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM notes WHERE user_id = ?", id).Scan(&out.Count)
		return out, err
	})
	mux.HandleFunc("GET /notes/count", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		count(w, r)
	})
}

func noteOwner(ctx context.Context) (any, bool) {
	return accountID(ctx)
}

func notes() entity.EntityConfig {
	return entity.EntityConfig{
		Unmanaged: true,
		Fields: []schema.Field{
			{Name: "id", Type: schema.Int, ReadOnly: true},
			{Name: "title", Type: schema.String},
		},
		Scope: &entity.ScopeConfig{OwnerField: "user_id"},
		Exposure: &entity.ExposureConfig{
			Access: entity.AccessControl{Read: entity.Anyone},
		},
	}.WithTimestamps(false)
}

func addNote(mux *http.ServeMux, db *sql.DB) {
	get := crud.NewCrudHandler(entity.Define("notes", notes()), db).Get()
	mux.HandleFunc("GET /notes/{id}", func(w http.ResponseWriter, r *http.Request) {
		get(w, r.WithContext(owner.WithExtractor(r.Context(), noteOwner)))
	})
}

func signedInUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var user any
		if id, ok := accountID(r.Context()); ok {
			user = id
		}
		ctx := handler.SetUser(r.Context(), user)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func addReadAPI(ctx context.Context, mux *http.ServeMux, db *sql.DB) (func() error, error) {
	app := framework.NewApp(
		framework.WithRole(framework.RoleServe),
		framework.WithDB(db),
		framework.WithoutAutoMigrate(),
		framework.WithoutModules(),
		framework.WithOwnerExtractor(noteOwner),
		framework.WithAPIPrefix("/v2"),
	)
	app.Entity("notes", notes())
	h, err := app.Prepare(ctx)
	if err != nil {
		return nil, err
	}
	reads := signedInUser(h)
	mux.Handle("GET /v2/notes", reads)
	mux.Handle("GET /v2/notes/", reads)
	mux.Handle("GET /openapi.json", reads)
	return func() error {
		drain, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return app.Shutdown(drain)
	}, nil
}
