package dsnredact

import (
	"regexp"
	"strings"
	"sync"
)

var (
	reKeywordStart = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^\s*[a-z_]+\s*=`)
	})
	reKeywordPair = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?:^|\s)(?:host|dbname|user)\s*=\s*(?:'[^']*'|/\S*|[^\s/']+)(?:\s|$)`)
	})
)

// IsKeyword reports whether dsn is a Postgres keyword string, "host=... dbname=...".
func IsKeyword(dsn string) bool {
	return reKeywordStart().MatchString(dsn) && reKeywordPair().MatchString(dsn)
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
