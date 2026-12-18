package project

import (
	"strings"

	"golang.org/x/mod/module"

	"github.com/DonaldMurillo/gofastr/internal/semver"
)

// InstalledFrameworkVersion is the gofastr version init pins in a new
// go.mod, or "" when this CLI has none go mod tidy can fetch: a local build,
// a "+dirty" checkout, or a pseudo-version stamped from a checkout.
func InstalledFrameworkVersion() string {
	v := normalizeFrameworkVersion(CliVersion())
	if strings.Contains(v, "+") || module.IsPseudoVersion(v) && builtFromCheckout() {
		return ""
	}
	return v
}

// builtFromCheckout reports whether the go command stamped VCS settings,
// which it does only for a build inside a repository, never for go install
// module@version from the module cache.
func builtFromCheckout() bool {
	info, ok := ReadBuildInfo()
	if !ok {
		return false
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return true
		}
	}
	return false
}

func normalizeFrameworkVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || v == "dev" || v == "(devel)" {
		return ""
	}
	if !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	if err := semver.Validate(v); err != nil {
		return ""
	}
	return v
}
