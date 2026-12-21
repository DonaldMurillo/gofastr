// Package gofastr holds the project's top-level documents, so the docs site
// serves the same CHANGELOG.md, ROADMAP.md, SECURITY.md, CONTRIBUTING.md and
// LICENSE that GitHub shows, with no copy to drift.
package gofastr

import "embed"

// ProjectDocs is the repository's top-level documents, at their repo paths.
//
//go:embed CHANGELOG.md ROADMAP.md SECURITY.md CONTRIBUTING.md LICENSE
var ProjectDocs embed.FS
