package dsnredact

import (
	"github.com/DonaldMurillo/gofastr/internal/lazyre"
	"strings"
)

var (
	reKeywordStart = lazyre.Pattern{Expr: `^\s*[a-z_]+\s*=`}
	reKeywordPair  = lazyre.Pattern{Expr: `(?:^|\s)(?:host|dbname|user)\s*=\s*(?:'[^']*'|/\S*|[^\s/']+)(?:\s|$)`}
)

// IsKeyword reports whether dsn is a Postgres keyword string, "host=... dbname=...".
func IsKeyword(dsn string) bool {
	return reKeywordStart.MatchString(dsn) && reKeywordPair.MatchString(dsn)
}

func IsPostgresURL(dsn string) bool {
	scheme, _, ok := strings.Cut(dsn, "://")
	if !ok {
		return false
	}
	switch strings.ToLower(scheme) {
	case "postgres", "postgresql":
		return true
	}
	return false
}
