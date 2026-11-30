// Package jstest holds the comment-stripping scans the embedded-JS source
// pins share.
package jstest

import "strings"

// NonCommentJS returns js without its whole-line and trailing // comments.
func NonCommentJS(js string) string {
	var b strings.Builder
	for line := range strings.SplitSeq(js, "\n") {
		code := strings.TrimSpace(line)
		if strings.HasPrefix(code, "//") || strings.HasPrefix(code, "*") ||
			strings.HasPrefix(code, "/*") {
			continue
		}
		if idx := strings.Index(code, "//"); idx >= 0 {
			code = strings.TrimSpace(code[:idx])
		}
		b.WriteString(code)
		b.WriteString("\n")
	}
	return b.String()
}

// ExternalURLCodeLines returns the lines of js outside whole-line comments
// that carry an http:// or https:// URL.
func ExternalURLCodeLines(js string) []string {
	var hits []string
	for line := range strings.SplitSeq(js, "\n") {
		code := strings.TrimSpace(line)
		if strings.HasPrefix(code, "//") || strings.HasPrefix(code, "*") ||
			strings.HasPrefix(code, "/*") {
			continue
		}
		if strings.Contains(code, "http://") || strings.Contains(code, "https://") {
			hits = append(hits, strings.TrimSpace(line))
		}
	}
	return hits
}
