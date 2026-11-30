package n

import "net/http"

// A kept result is checked or carried: quiet.
func keptResult(w http.ResponseWriter, store *sessionStore) {
	if err := store.Delete("x"); err != nil {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
