package sqlite

import (
	"regexp"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/internal/secretpat"
)

var secretMemberName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*_(?:` + secretpat.SecretNameSuffixes + `)$`)

func redactSecretMember(key, value string) (string, bool) {
	if key == "" || len(value) < 6 || !secretMemberName.MatchString(key) {
		return value, false
	}
	return "«redacted:secret-assignment»", true
}
