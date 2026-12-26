package main

import (
	"net/url"
	"strings"
	"testing"
)

// Building an app resolves isolation settings: framework/isolation looks
// for gofastr.settings.yml from the package directory up to the repo
// root, so these tests read the root file.
//
//gofastr:test-reads /gofastr.settings.yml

// The site declares one public origin that drives og:image, the sitemap,
// robots.txt's Sitemap line, the per-page canonicals, and every agent-ready
// discovery URL. gofastr.dev serves the site at its root, so the origin is a
// bare https domain.
func TestSiteOriginIsTheBareDomain(t *testing.T) {
	t.Parallel()
	u, err := url.Parse(publicURL())
	if err != nil {
		t.Fatalf("publicURL() %q is not a URL: %v", publicURL(), err)
	}
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		t.Errorf("publicURL() %q has a path, query or fragment; callers append their own path", publicURL())
	}
}

func TestSiteOriginHostMatchesTheDeployment(t *testing.T) {
	t.Parallel()
	u, err := url.Parse(publicURL())
	if err != nil {
		t.Fatalf("publicURL() %q is not a URL: %v", publicURL(), err)
	}
	if u.Scheme != "https" {
		t.Errorf("publicURL() scheme = %q, want https", u.Scheme)
	}
	// A move to another host changes this expectation in the same commit,
	// so the two cannot drift silently.
	const wantHost = "gofastr.dev"
	if u.Host != wantHost {
		t.Errorf("publicURL() host = %q, want %q — if the deployment moved, update this test and the repolint front-door constant together", u.Host, wantHost)
	}
}

// And it is never left as a placeholder nobody resolved.
func TestSiteOriginIsNotAPlaceholder(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"example.com", "localhost", "127.0.0.1", "TODO", "changeme"} {
		if strings.Contains(strings.ToLower(publicURL()), bad) {
			t.Errorf("publicURL() %q contains placeholder %q", publicURL(), bad)
		}
	}
}
