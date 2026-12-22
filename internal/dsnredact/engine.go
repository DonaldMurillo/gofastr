package dsnredact

import (
	"regexp"
	"strings"
)

var (
	reKeywordStart = regexp.MustCompile(`^\s*[a-z_]+\s*=`)
	reKeywordPair  = regexp.MustCompile(`(?:^|\s)(?:host|dbname|user)\s*=\s*(?:'[^']*'|/\S*|[^\s/']+)(?:\s|$)`)
)

// IsKeyword reports whether dsn is a Postgres keyword string
// ("host=... dbname=..."), which names no engine by itself.
func IsKeyword(dsn string) bool {
	return reKeywordStart.MatchString(dsn) && reKeywordPair.MatchString(dsn)
}

// IsPostgresURL reports whether dsn is a postgres:// or postgresql:// URL.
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
