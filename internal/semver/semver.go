// Package semver holds the release-version rules the gofastr CLI and the
// migration registry share.
package semver

import (
	"fmt"
	"strings"

	modsemver "golang.org/x/mod/semver"
)

// Validate accepts vMAJOR.MINOR.PATCH with an optional prerelease or build
// suffix, and refuses the short forms v1 and v1.2.
func Validate(v string) error {
	if !modsemver.IsValid(v) || !hasThreeNumbers(v) {
		return fmt.Errorf("version %q must look like vX.Y.Z", v)
	}
	return nil
}

func hasThreeNumbers(v string) bool {
	core := v
	if i := strings.IndexAny(core, "-+"); i >= 0 {
		core = core[:i]
	}
	return strings.Count(core, ".") == 2
}

// Less reports a < b by semver precedence; a malformed version sorts
// lowest.
func Less(a, b string) bool {
	if Validate(a) != nil {
		return Validate(b) == nil
	}
	if Validate(b) != nil {
		return false
	}
	return modsemver.Compare(a, b) < 0
}
