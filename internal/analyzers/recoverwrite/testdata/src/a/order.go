package a

import (
	"log/slog"
	"net/http"
)

// A state read after the write does not guard it.
func GuardAfterWrite(next http.Handler, started *bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recover() != nil {
				http.Error(w, "internal", http.StatusInternalServerError) // want `recoverwrite: a deferred recover writes a response`
				slog.Info("recovered", "started", *started)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// A write before the recover call is not the recover's answer.
func WriteBeforeRecover(w http.ResponseWriter) {
	defer func() {
		w.WriteHeader(http.StatusNoContent)
		_ = recover()
	}()
}
