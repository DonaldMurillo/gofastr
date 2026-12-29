package adoption

import (
	"context"
	"database/sql"
	"net/http"

	_ "modernc.org/sqlite"
)

type sessionKey struct{}

// withAccount carries the account ID from a verified session. An empty ID clears the login.
func withAccount(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, sessionKey{}, id)
}

func accountID(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(sessionKey{}).(string)
	return id, ok && id != ""
}

func openStore(ctx context.Context, dsn string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS notes (
        id INTEGER PRIMARY KEY,
        title TEXT NOT NULL,
        user_id TEXT NOT NULL
    )`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func existingService(db *sql.DB) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /notes", func(w http.ResponseWriter, r *http.Request) {
		id, ok := accountID(r.Context())
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, err := db.ExecContext(r.Context(),
			"INSERT INTO notes(title, user_id) VALUES ('Draft', ?)", id)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
	return mux
}
