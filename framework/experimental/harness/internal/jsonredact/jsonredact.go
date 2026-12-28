// Package jsonredact runs a text redactor over the decoded string values of a JSON document.
package jsonredact

import "encoding/json"

// Strings applies redact to every string in doc, object keys included; ok is false when doc is not valid JSON.
func Strings(doc []byte, redact func(string) string) ([]byte, bool) {
	return Members(doc, func(_, s string) string { return redact(s) })
}

// Members is Strings that also passes the member name as key for a member's string value, and "" for every other string.
func Members(doc []byte, redact func(key, s string) string) ([]byte, bool) {
	if !json.Valid(doc) {
		return nil, false
	}
	out := make([]byte, 0, len(doc))
	var valueKey string
	expectValue := false
	for i := 0; i < len(doc); {
		if doc[i] != '"' {
			if expectValue && !isJSONSpace(doc[i]) && doc[i] != ':' {
				expectValue, valueKey = false, ""
			}
			out, i = append(out, doc[i]), i+1
			continue
		}
		repl, next, ok := rewriteString(doc, i, &expectValue, &valueKey, redact)
		if !ok {
			return nil, false
		}
		out, i = append(out, repl...), next
	}
	return out, true
}
func rewriteString(doc []byte, i int, expectValue *bool, valueKey *string, redact func(key, s string) string) ([]byte, int, bool) {
	j := i + 1
	for ; doc[j] != '"'; j++ {
		if doc[j] == '\\' {
			j++
		}
	}
	lit, next := doc[i:j+1], j+1
	var s string
	if json.Unmarshal(lit, &s) != nil {
		return nil, 0, false
	}
	key := ""
	if *expectValue {
		key, *expectValue, *valueKey = *valueKey, false, ""
	} else if isMemberName(doc, next) {
		*expectValue, *valueKey = true, s
	}
	if r := redact(key, s); r != s {
		enc, err := json.Marshal(r)
		return enc, next, err == nil
	}
	return lit, next, true
}
func isMemberName(doc []byte, i int) bool {
	for ; i < len(doc); i++ {
		if !isJSONSpace(doc[i]) {
			return doc[i] == ':'
		}
	}
	return false
}
func isJSONSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
