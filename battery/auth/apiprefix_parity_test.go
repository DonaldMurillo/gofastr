package auth

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/mountpath"
)

func TestCleanAPIPrefixMatchesMountpath(t *testing.T) {
	for _, in := range []string{
		"", "/", "//", ".", "./", "api", "/api", "api/", "/api/", "v1/api", "v1//api",
		"./v1/api", "v1/api/.", "v1/x/../api", "/../api", `v1\api`, `\v1\\api\`,
		"v1/\x00api", "v1/\tapi", "v1/\u0085api", "a/b/c/", "..", "/a/../..",
	} {
		if got, want := cleanAPIPrefix(in), mountpath.NormalizePrefix(in); got != want {
			t.Errorf("cleanAPIPrefix(%q) = %q, mountpath.NormalizePrefix = %q", in, got, want)
		}
	}
}
