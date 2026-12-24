package appspec

import (
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/dsnredact"
)

const KeywordDSNRefusal = "is a Postgres keyword string (host=... dbname=...), and with no driver named it would be opened as a SQLite file of that name"

// DatabaseDriver is the driver app.db names or its URL implies, or "" when neither does.
func (a AppSpecApp) DatabaseDriver() (string, error) {
	driver, url := strings.TrimSpace(a.DBDriver), strings.TrimSpace(a.DBURL)
	switch {
	case driver != "":
		return driver, nil
	case dsnredact.IsPostgresURL(url):
		return "postgres", nil
	case dsnredact.IsKeyword(url):
		return "", fmt.Errorf("has an app.db.url that %s; set app.db.driver to postgres or sqlite", KeywordDSNRefusal)
	}
	return "", nil
}
