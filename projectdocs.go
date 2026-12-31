// Package gofastr holds the project's top-level documents and the gofastr-host
// agent skill, so the docs site serves the files GitHub shows, with no copy to
// drift.
package gofastr

import "embed"

// ProjectDocs is the repository's top-level documents and gofastr-host skill, at their repo paths.
//
//go:embed CHANGELOG.md ROADMAP.md SECURITY.md CONTRIBUTING.md LICENSE .claude/skills/gofastr-host/SKILL.md
var ProjectDocs embed.FS
