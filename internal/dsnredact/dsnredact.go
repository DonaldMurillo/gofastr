// Package dsnredact strips credentials from database DSNs so the rest can
// be logged or committed.
package dsnredact

import (
	"net/url"
	"strings"
)

// Redact returns dsn with its password removed for safe logging.
func Redact(dsn string) string {
	if !HasSecret(dsn) {
		return dsn
	}
	if ambiguousURLUserinfo(dsn) {
		return dsn[:strings.Index(dsn, "://")+3]
	}
	if u, err := url.Parse(dsn); err == nil && (u.Scheme != "" || u.User != nil) {
		if u.User != nil {
			u.User = url.User(u.User.Username())
		}
		query, err := url.ParseQuery(u.RawQuery)
		if err != nil {
			u.RawQuery = ""
		} else if query.Has("password") || query.Has("sslpassword") {
			query.Del("password")
			query.Del("sslpassword")
			u.RawQuery = query.Encode()
		}
		return u.String()
	}
	if i := strings.Index(dsn, "://"); i >= 0 {
		rest := dsn[i+3:]
		if at := strings.LastIndexByte(rest, '@'); at >= 0 {
			if separator := strings.IndexAny(rest, "/?#"); separator >= 0 && strings.IndexByte(rest, '@') < separator && separator < at {
				return dsn[:i+3]
			}
			user := rest[:at]
			if colon := strings.IndexByte(user, ':'); colon >= 0 {
				user = user[:colon]
			}
			rest = user + "@" + rest[at+1:]
		}
		if query := strings.IndexAny(rest, "?#"); query >= 0 {
			rest = rest[:query]
		}
		return dsn[:i+3] + rest
	}
	fields := splitFields(dsn)
	kept := fields[:0]
	for _, f := range fields {
		key, _, _ := strings.Cut(f, "=")
		key = strings.TrimSpace(key)
		if key == "password" || key == "sslpassword" {
			continue
		}
		kept = append(kept, f)
	}
	return strings.Join(kept, " ")
}

// HasSecret reports whether dsn carries a credential, failing closed on a
// URL url.Parse rejects that has a userinfo section or a query.
func HasSecret(dsn string) bool {
	if dsn == "" {
		return false
	}
	if ambiguousURLUserinfo(dsn) {
		return true
	}
	for _, field := range splitFields(dsn) {
		key, _, found := strings.Cut(field, "=")
		key = strings.TrimSpace(key)
		if found && (key == "password" || key == "sslpassword") {
			return true
		}
	}
	if u, err := url.Parse(dsn); err == nil {
		if u.Scheme != "" {
			query, err := url.ParseQuery(u.RawQuery)
			if err != nil || query.Has("password") || query.Has("sslpassword") {
				return true
			}
		}
		if u.User != nil {
			if _, has := u.User.Password(); has {
				return true
			}
		}
	} else if i := strings.Index(dsn, "://"); i >= 0 && strings.ContainsAny(dsn[i+3:], "@?") {
		return true
	}
	return false
}

func ambiguousURLUserinfo(dsn string) bool {
	scheme := strings.Index(dsn, "://")
	if scheme < 0 {
		return false
	}
	remainder := dsn[scheme+3:]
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
