# Security policy

GoFastr's pitch is secure-by-default. That only means something if reporting
a hole is easy and the track record is public. Here is both.

## Reporting a vulnerability

**Please do not open a public issue for a security bug.**

Report it privately via GitHub's private vulnerability reporting:
[Security → Report a vulnerability](https://github.com/DonaldMurillo/gofastr/security/advisories/new)
on `DonaldMurillo/gofastr`.

If the report form is unavailable for any reason, open a regular issue that
says only "security report — need a private channel" with **no details**, and
a private channel will be arranged.

## What to expect

This project has a single maintainer. There is no security team and no SLA.
Honest expectations:

- Reports are acknowledged on a best-effort basis, usually within days.
- Confirmed vulnerabilities in supported code are prioritized over feature work.
- You'll be credited in the fix/advisory unless you ask otherwise.

## Supported versions

GoFastr is pre-1.0. Only the **latest minor release** (currently `0.102.x`)
receives security fixes. Older `0.x` lines are not patched. Upgrade to
the latest release to stay supported.

## Audit trail

The codebase has been through repeated adversarial audit campaigns. The
largest one logged 103 verified findings, each of which survived a refute
pass: 102 were fixed with a named test, and one was accepted as intended
behavior (`data:image/svg+xml` in an `<img src>`, where SVG scripts do not
run). The full finding-by-finding ledger lives in git history
(`SECURITY_FINDINGS.md`, removed 2026-07-15). Tests that pin security
behavior are named `*_security_test.go`.

A release publishes only when these CI checks passed on its commit: gofmt,
vet, secret scan, `govulncheck`, module verification and the race detector
on the packages that coordinate goroutines. `make security-full` runs
those checks on your change locally.
