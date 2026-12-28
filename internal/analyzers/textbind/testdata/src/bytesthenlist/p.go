package bytesthenlist

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
)

var reserved = []string{"admin"}

func checkName(v string) error { // want checkName:`check=1`
	for i := 0; i < len(v); i++ {
		if c := v[i]; c < 0x21 || c > 0x7e {
			return errors.New("bad")
		}
	}
	for _, w := range reserved {
		if strings.EqualFold(w, v) {
			return errors.New("reserved")
		}
	}
	return nil
}

func B(db *sql.DB, r *http.Request) {
	name := r.FormValue("name")
	if err := checkName(name); err != nil {
		return
	}
	db.Exec("INSERT INTO t(name) VALUES (?)", name)
}
