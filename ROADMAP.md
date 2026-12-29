# GoFastr roadmap

This page lists work that is not built or finished yet. Each section ends with a status note. Smaller tracked work, such as desktop platform gaps, is in GitHub issues.

Read shipped feature docs in `framework/docs/content/<feature>.md`, or run `gofastr docs` to browse the copy embedded in the binary. Find architectural invariants and decisions in `primitives/` or with `go run ./cmd/primitives`. When something ships, delete it here and document it in `framework/docs/content/<feature>.md`. Full design sketches for deleted sections stay in git history.

---

## 1. API versioning

**Status:** EXPERIMENTAL (2026-05-22). Lives in
`framework/experimental/apiversions/` (`Version` route-group wrapper,
`Projection`/`ProjectionSet` per-version field shapes, deprecation
headers, version-namespaced MCP tools). Speculative without a real v1↔v2
in-tree case study to shape the projection machinery. Revisit, and
consider promoting out of experimental, when a real consumer surfaces
the shape.

---

## 2. Validation & adoption: proving the thesis

**Status:** in progress. The declaration→surfaces proof shipped;
external adoption is open.

GoFastr makes a falsifiable bet: *one developer working with coding agents
can build, verify, operate, and maintain a full-stack web application in one
plain-Go binary—with server-rendered UI, progressive hydration, SQLite or
Postgres, auth, and MCP—without needing a separate frontend build or losing
control of the code.* (An optional `gofastr.yml` app spec also scaffolds a
complete CRUD app into the same plain Go.)

1. **Framework stability → the `v1.0.0` gate.** The API may change until
   v1.0. Drop `v0.x` only when the gate below is green. Every package
   already carries a support tier (`docs/public-api.md`), and none is
   Stable yet.
2. **Declaration-first proof.** ✓ Shipped: `internal/testapps/ecommerce`, a
   five-entity app spec generated, built, and surface-tested end-to-end
   (`flagship_test.go`, zero hand-written app code).
3. **Dogfooding.** ✓ Kiln, `examples/site`, and the `examples/meridian`
   flagship are built on the framework, and Meridian is the design
   system's completeness check. Deepen by porting more internal tooling
   onto app specs.
4. **External adoption, the genuinely open item.** No outside
   production users yet. Recruit and evaluate one through the
   [external pilot program](docs/pilot-program.md); this is the part the code
   cannot prove for itself.
5. **Gradual adoption.** Keep [the existing-service example](examples/adoption)
   green and collect evidence from a team adding one route to a running
   service. Record what the team had to change and how it rolled back.

**`v1.0.0` gate** (what must be true to drop `v0.x`)

- The public `framework.X` + battery interfaces are frozen. The documented
  [upgrade policy](framework/docs/content/stability.md) is already in
  force; the remaining work is completing the freeze.
- The declaration→surfaces proof (#2) stays green in CI, and the
  remaining roadmap items are closed or consciously scoped out.
- At least one non-author app runs on GoFastr in a real setting (#4).
- An existing service adds a route while keeping its own server, login,
  writes and migrations, and demonstrates rollback (#5). The same
  [external pilot](docs/pilot-program.md) can satisfy both requirements.
