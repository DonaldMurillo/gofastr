package runeround

import (
	"database/sql"
	"net/http"
	"strings"
	"unicode/utf8"
)

func A(db *sql.DB, w http.ResponseWriter, r *http.Request) {
	name := r.FormValue("name")
	if !utf8.ValidString(string([]rune(name))) || strings.IndexByte(name, 0) >= 0 {
		http.Error(w, "bad", 400)
		return
	}
	db.Exec("INSERT INTO t(name) VALUES (?)", name) // want `request text reaches a SQL bind`
}
