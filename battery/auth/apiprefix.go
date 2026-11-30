package auth

import (
	"path"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// cleanAPIPrefix canonicalizes an API prefix the way framework.WithAPIPrefix
// does, with the root as "".
func cleanAPIPrefix(prefix string) string {
	if prefix == "" {
		return ""
	}
	prefix = textsafe.SanitizeControlBytes(prefix)
	prefix = strings.ReplaceAll(prefix, "\\", "/")
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	prefix = path.Clean(prefix)
	if prefix == "/" {
		return ""
	}
	return prefix
}
