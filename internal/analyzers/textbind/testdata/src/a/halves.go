package a

import (
	"errors"
	"net/http"
	"strconv"
	"unicode/utf8"
)

var errNotText = errors.New("not text")

// A helper that checks UTF-8 alone is no storable check.
func onlyValid(s string) error {
	if !utf8.ValidString(s) {
		return errNotText
	}
	return nil
}

func usesOnlyValid(w http.ResponseWriter, r *http.Request) {
	name := r.FormValue("name")
	if err := onlyValid(name); err != nil {
		return
	}
	db.QueryRowContext(r.Context(), "SELECT id FROM users WHERE name = $1", name) // want `request text reaches a SQL bind`
}

// A number parsed from the request carries no text.
func parsedNumber(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.FormValue("n"))
	if err != nil {
		return
	}
	db.QueryRowContext(r.Context(), "SELECT id FROM t WHERE n = $1", n)
}
