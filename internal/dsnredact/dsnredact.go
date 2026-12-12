// Package dsnredact strips credentials from database DSNs so the rest can
// be logged or committed.
package dsnredact

import (
	"net/url"
	"strings"
)

// Redact returns dsn with its password removed for safe logging.
func Redact(dsn string) string {
	// Strip keyword credentials before URL parsing can encode the spaces
	// separating them from a network path.
	stripped := withoutKeywordPasswords(dsn)
	removedAt := stripped != dsn && strings.Count(stripped, "@") < strings.Count(dsn, "@")
	if hasEmbeddedURLSecret(stripped, removedAt) {
		return "[REDACTED]"
	}
	if start := authorityStart(stripped); removedAt && start >= 0 {
		// Keyword removal can consume the userinfo terminator. The
		// remaining authority may still contain part of the password.
		return stripped[:start]
	}
	dsn = stripped
	if !hasURLSecret(dsn) {
		return dsn
	}
	if ambiguousURLUserinfo(dsn) {
		return dsn[:authorityStart(dsn)]
	}
	if u, err := url.Parse(dsn); err == nil && (u.Scheme != "" || u.Host != "" || u.User != nil) {
		if u.User != nil {
			u.User = url.User(u.User.Username())
		}
		u.RawQuery, _ = redactQuery(u.RawQuery)
		return u.String()
	}
	if i := authorityStart(dsn); i >= 0 {
		return redactMalformedURL(dsn, i)
	}
	return dsn
}

func withoutKeywordPasswords(dsn string) string {
	fields := splitFields(dsn)
	kept := fields[:0]
	for _, field := range fields {
		key, _, found := strings.Cut(field, "=")
		if found && passwordKey(strings.TrimSpace(key)) {
			continue
		}
		kept = append(kept, field)
	}
	if len(kept) == len(fields) {
		return dsn
	}
	return strings.Join(kept, " ")
}

// HasSecret reports whether dsn carries a credential, failing closed on a
// URL url.Parse rejects that has a userinfo section or a query.
func HasSecret(dsn string) bool {
	return withoutKeywordPasswords(dsn) != dsn || hasURLSecret(dsn) || hasEmbeddedURLSecret(dsn, false)
}

// Pasted assignments and mixed DSNs can contain a URI after a keyword.
func hasEmbeddedURLSecret(dsn string, removedAt bool) bool {
	if authorityStart(dsn) >= 0 {
		return false
	}
	for {
		before, after, found := strings.Cut(dsn, "://")
		if !found {
			return false
		}
		start := strings.LastIndexAny(before, "= \t\n\r\v\f'\"") + 1
		if start > 0 && (removedAt || hasURLSecret(dsn[start:])) {
			return true
		}
		dsn = after
	}
}

func hasURLSecret(dsn string) bool {
	if ambiguousURLUserinfo(dsn) {
		return true
	}
	u, err := url.Parse(dsn)
	if err != nil {
		i := authorityStart(dsn)
		return i >= 0 && strings.ContainsAny(dsn[i:], "@?")
	}
	if u.User != nil {
		if _, has := u.User.Password(); has {
			return true
		}
	}
	if u.Scheme == "" && u.Host == "" {
		return false
	}
	_, secret := redactQuery(u.RawQuery)
	return secret
}

func passwordKey(key string) bool {
	return strings.EqualFold(key, "password") || strings.EqualFold(key, "sslpassword")
}

func redactQuery(raw string) (string, bool) {
	query, err := url.ParseQuery(raw)
	if err != nil {
		return "", true
	}
	original := len(query)
	for key := range query {
		if passwordKey(key) {
			query.Del(key)
		}
	}
	if len(query) == original {
		return raw, false
	}
	return query.Encode(), true
}

func redactMalformedURL(dsn string, i int) string {
	rest := dsn[i:]
	if at := strings.LastIndexByte(rest, '@'); at >= 0 {
		user := rest[:at]
		if colon := strings.IndexByte(user, ':'); colon >= 0 {
			user = user[:colon]
		}
		rest = user + "@" + rest[at+1:]
	}
	if query := strings.IndexAny(rest, "?#"); query >= 0 {
		rest = rest[:query]
	}
	return dsn[:i] + rest
}

// A quoted keyword value may itself contain a URL.
func authorityStart(dsn string) int {
	if strings.HasPrefix(dsn, "//") {
		return 2
	}
	i := strings.Index(dsn, "://")
	if i < 0 || strings.Contains(dsn[:i], "=") {
		return -1
	}
	return i + 3
}

func ambiguousURLUserinfo(dsn string) bool {
	start := authorityStart(dsn)
	if start < 0 {
		return false
	}
	remainder := dsn[start:]
	separator := strings.IndexAny(remainder, "/?#")
	return separator >= 0 && strings.LastIndexByte(remainder, '@') > separator
}

func splitFields(dsn string) []string {
	var fields []string
	for offset := 0; offset < len(dsn); {
		for offset < len(dsn) && dsnSpace(dsn[offset]) {
			offset++
		}
		start := offset
		for offset < len(dsn) && !dsnSpace(dsn[offset]) && dsn[offset] != '=' {
			offset++
		}
		keyEnd := offset
		for offset < len(dsn) && dsnSpace(dsn[offset]) {
			offset++
		}
		if offset >= len(dsn) || dsn[offset] != '=' {
			if keyEnd > start {
				fields = append(fields, dsn[start:keyEnd])
			}
			continue
		}
		offset++
		for offset < len(dsn) && dsnSpace(dsn[offset]) {
			offset++
		}
		inQuote := offset < len(dsn) && dsn[offset] == '\''
		if inQuote {
			offset++
		}
		for offset < len(dsn) {
			char := dsn[offset]
			if char == '\\' && offset+1 < len(dsn) {
				offset += 2
				continue
			}
			if inQuote && char == '\'' {
				offset++
				break
			}
			if dsnSpace(char) && !inQuote {
				break
			}
			offset++
		}
		fields = append(fields, dsn[start:offset])
	}
	return fields
}

func dsnSpace(char byte) bool {
	return char == ' ' || char == '\t' || char == '\n' || char == '\r' || char == '\v' || char == '\f'
}
