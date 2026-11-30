package upgrade

import (
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/semver"
)

// ReleasesInRange returns the releases a project crosses moving from
// current to target: (current, target], everything up to target when
// current is empty, and a prerelease target's own release.
func ReleasesInRange(reg *Registry, current, target string) []Release {
	var out []Release
	for _, r := range reg.Releases {
		if current != "" && !semver.Less(current, r.Version) {
			continue
		}
		if semver.Less(target, lowestPrerelease(r.Version)) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func lowestPrerelease(v string) string {
	v, _, _ = strings.Cut(v, "+")
	if strings.Contains(v, "-") {
		return v
	}
	return v + "-0"
}
