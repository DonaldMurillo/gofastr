// Package bom drops the UTF-8 byte order mark from the start of a text
// file the developer wrote.
package bom

import "strings"

// UTF8 is the encoded byte order mark, U+FEFF.
const UTF8 = "\xEF\xBB\xBF"

// Trim drops one leading byte order mark from s.
func Trim(s string) string { return strings.TrimPrefix(s, UTF8) }

// TrimBytes drops one leading byte order mark from b.
func TrimBytes(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b[3:]
	}
	return b
}
