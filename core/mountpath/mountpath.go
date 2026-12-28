// Package mountpath validates literal mount paths and canonicalizes path prefixes.
package mountpath

import (
	"fmt"
	"path"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// NormalizePrefix canonicalizes a path-only prefix and represents the root as empty.
func NormalizePrefix(prefix string) string {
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

var reservedGoFastrSegments = map[string]bool{
	"sse": true, "session": true, "action": true, "widgets": true,
	"widget": true, "embed": true, "embed.js": true, "embed-runtime.js": true,
	"runtime.js": true, "runtime": true, "app.css": true, "comp": true,
	"color-scheme.js": true, "compute": true, "pwa": true, "icons": true,
}

// Validate enforces the mount contract for what (e.g. "Config.Path"): a
// literal absolute path, clean, and clear of the reserved /__gofastr
// namespace.
func Validate(what, p string) error {
	if p == "/" {
		return fmt.Errorf("%s %q would capture the whole app", what, p)
	}
	if strings.HasSuffix(p, "/") && strings.HasPrefix(p, "/") {
		return fmt.Errorf("%s %q must not end with a slash", what, p)
	}
	if err := ValidateSegments(what, p); err != nil {
		return err
	}
	if p == "/__gofastr" {
		return fmt.Errorf("%s %q is the framework's reserved namespace root; mount under a subpath like %q or a custom path", what, p, "/__gofastr/t")
	}
	if rest, ok := strings.CutPrefix(p, "/__gofastr/"); ok && rest != "" {
		seg, _, _ := strings.Cut(rest, "/")
		if reservedGoFastrSegments[seg] {
			return fmt.Errorf("%s %q collides with the reserved framework route /__gofastr/%s", what, p, seg)
		}
	}
	return nil
}

// ValidateSegments applies Validate's per-character and per-segment rules
// to an absolute path p.
func ValidateSegments(what, p string) error {
	rest, ok := strings.CutPrefix(p, "/")
	if !ok {
		return fmt.Errorf("%s %q must be absolute (start with /)", what, p)
	}
	for i := range len(p) {
		if err := validatePathByte(what, p, p[i]); err != nil {
			return err
		}
	}
	for seg := range strings.SplitSeq(rest, "/") {
		if seg == "" {
			return fmt.Errorf("%s %q contains an empty path segment", what, p)
		}
		if seg == "." || seg == ".." {
			return fmt.Errorf("%s %q contains a traversal segment", what, p)
		}
	}
	return nil
}

func validatePathByte(what, p string, c byte) error {
	if c <= 0x20 || c == 0x7f {
		return fmt.Errorf("%s %q contains a control character or space", what, p)
	}
	if c == '{' || c == '}' || c == '$' {
		return fmt.Errorf("%s %q must be a literal path without ServeMux metacharacters", what, p)
	}
	if c == '%' || c == '#' || c == '?' || c == '\\' {
		return fmt.Errorf("%s %q contains %q; percent-encoding and fragments are not valid here", what, p, string(c))
	}
	return nil
}
