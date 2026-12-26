// Package appid is the desktop app id and display name grammar.
package appid

import (
	"fmt"

	"github.com/DonaldMurillo/gofastr/internal/lazyre"
	"strings"
	"unicode"
)

var pattern = lazyre.Pattern{Expr: `^[A-Za-z0-9.-]+$`}

// Check refuses an id off the grammar. The error starts with the quoted id.
func Check(id string) error {
	if !pattern.MatchString(id) || !strings.Contains(id, ".") {
		return fmt.Errorf("%q must be reverse-DNS: [A-Za-z0-9.-]+ with at least one dot", id)
	}
	if strings.Trim(id, ".-") == "" {
		return fmt.Errorf("%q must not be a bare dot/dash sequence: it names the bundle identifier and a directory under the OS user config dir", id)
	}
	if len(id) > 253 {
		return fmt.Errorf("%q is longer than 253 characters", id)
	}
	return nil
}

// CheckName refuses a display name off the grammar. The error starts with
// the rule broken.
func CheckName(name string) error {
	if name == "" {
		return fmt.Errorf("must not be empty")
	}
	if len(name) > 64 {
		return fmt.Errorf("is longer than 64 characters")
	}
	if strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("must not contain a path separator")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return fmt.Errorf("must be printable (control character at %q)", r)
		}
	}
	return nil
}
