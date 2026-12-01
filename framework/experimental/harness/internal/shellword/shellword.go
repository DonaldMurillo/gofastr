// Package shellword reduces a shell word to the text a gate checks it as.
package shellword

import "strings"

var quoting = strings.NewReplacer(`'`, "", `"`, "", `\`, "")

// Strip drops every quote and backslash from word, so any spelling the shell would run as a name reads as that name.
func Strip(word string) string { return quoting.Replace(word) }
