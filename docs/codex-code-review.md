# GoFastr Codex pull request review guide

Use these checks on automatic reviews and reviews requested with `@codex review`.
Read the changed code and its callers. Use the [primitives registry](../primitives/README.md)
for the governing invariants. For each finding, identify the changed behavior,
the caller or input that reaches it, and the resulting failure.

## Check every entry point that exposes the data

Trace changed authorization through the affected HTTP, MCP, and related-row
paths. Check owner and tenant requirements independently and verify read and
write decisions with distinct policies. [Related-row scope](https://github.com/DonaldMurillo/gofastr/pull/206#discussion_r3814902040)
and [MCP read and write gates](https://github.com/DonaldMurillo/gofastr/pull/1036#discussion_r4818470059)
both needed this distinction.

## Follow state through failures and concurrent updates

Check what happens when a write fails, a context expires at a handoff, or two
callers act on the same state. Trace retries, stale writes, and callbacks that
retain mutable inputs. Side effects that depend on a transition should follow
the successful commit of that transition. See [webhook delivery accounting](https://github.com/DonaldMurillo/gofastr/pull/985#discussion_r4742113376),
[SQLite lock cancellation](https://github.com/DonaldMurillo/gofastr/pull/1015#discussion_r4817309450),
and [MCP continuation state](https://github.com/DonaldMurillo/gofastr/pull/1038#discussion_r4820522845).

## Check the contract as callers see it

Trace changes to parsing, wrappers, and generated clients through their public
entry points. Check meaningful alternate inputs and response paths, such as
repeated header lines, an interim response before the final status, and
generated methods that use a different decoding path. See [split Accept headers](https://github.com/DonaldMurillo/gofastr/pull/1013),
[Kiln fallback after Early Hints](https://github.com/DonaldMurillo/gofastr/pull/1010#discussion_r4817236937),
and [generated SDK return values](https://github.com/DonaldMurillo/gofastr/pull/1007#discussion_r4812671141).

## Check that the regression test can catch the regression

For a changed or added guard, look for a test that fails when that guard is
removed. Follow the normal entry point and check that fixtures reach the
intended branch, including an allowed control where another refusal could
mask the result. Verify the returned rows, response, or side effect the
change promises. See [the empty CRUD filter fixture](https://github.com/DonaldMurillo/gofastr/pull/700#discussion_r4534252137)
and [the missing map key that read as a zero value](https://github.com/DonaldMurillo/gofastr/pull/760#discussion_r4594322606).

## Follow browser state across DOM replacement and event batches

For changes to runtime interaction, trace what happens when nodes are kept,
replaced, or removed during navigation and when callbacks receive several
transitions at once. Check that focus, listeners, and visible state are
correct after the transition. See [kept and freshly fetched widget triggers](https://github.com/DonaldMurillo/gofastr/pull/988)
and [batched popover visibility changes](https://github.com/DonaldMurillo/gofastr/pull/989#discussion_r4747788807).

## Compare documentation with the supported paths

When a PR changes a public contract or claims a regression is fixed, check
its docs, examples, and release notes against the actual entry points and
configuration branches. Flag instructions that send callers down an
unsupported path or omit an exception that changes the outcome. See
[inline-only migrations](https://github.com/DonaldMurillo/gofastr/pull/1041#discussion_r4825977505)
and [generated versus supplied PWA offline pages](https://github.com/DonaldMurillo/gofastr/pull/979#discussion_r4739059590).

## Keep tests in existing suites instead of spawning drive-by files

Flag a PR that adds a new small `*_test.go` file for a bug fix, regression, or
small feature when an existing same-package test file already has room, or that
copies server/fixture setup instead of reusing the package's existing test
helpers and table-driven tests. Separate files are warranted only for distinct
build tags, OS/arch suffixes, external `_test` package isolation, or suites
that are genuinely too large to hold together.

