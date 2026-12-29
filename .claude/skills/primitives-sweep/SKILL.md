---
name: primitives-sweep
description: Move what a package's comments and prose claim into the registry (primitives/**/primitive.yml), then delete the comments. Load it when asked to sweep, strip or cut comments, to add a primitive, invariant or decision to the registry, to record why something was built a certain way, or to shrink AGENTS.md or an ARCHITECTURE.md into registry entries. Also load it before writing a comment longer than two lines in framework code, because the comment probably belongs in the registry instead.
---

# Primitives sweep

A comment that states a rule is not enforced and gets copied. The sweep
turns each such comment into a registry entry that names what fails when
the rule is broken, and only then deletes the comment. The format is
`primitives/README.md`. Read it first.

One sweep covers one package or one primitive. Keep it to one PR.

The evals behind this skill (`evals/primitives/results/`) found that
deleting a comment costs nothing where a test already enforces what it
says: agents found the rule in the test. So the sweep is fast for most
comments and slow only for the few that state a rule nothing enforces.
The order of work across packages is in `primitives/PLAN.md`.

## What a sweep never deletes

- Directives: `//go:`, `//gofastr:allow(...)` with its reason,
  `//gofastr:test-reads`, `//gofastr:generated`, build tags, `// Output:`
  in examples, licence headers. Leave these exactly as they are.
- Markers a tool reads, with their reason: `// best-effort:`,
  `// safe-sql:`, `// safe-html:`, `// reporting-query:`,
  `// not-a-secret:`, `// nosecret:`, `// allow-skip:`,
  `// csrf-exempt:` and `// check-csp:ignore-file`. `gofastr verify`,
  `make csp-check` and `make secret-scan` fail without them; run all three
  before calling a sweep done.
- Doc comments on exported identifiers. These are kept but may be
  trimmed: cut one down to the contract (what it does, what it returns,
  when it errors) and move the history out.
- Comments in `_test.go` files. A test says what it pins. Leave them.
  A new test gets at most one comment line unless it explains a
  non-obvious setup.
- Generated files. Leave them.

## Steps

1. **Find the owner.** Run `go run ./cmd/primitives for <files>`. If a file
   has no owner, add a primitive first. Split by job, not by package,
   and nest it under the parent it is a part of.

2. **Sort every remaining comment into one of five kinds.**

   | Kind | Example | What happens |
   |---|---|---|
   | Rule | "must match nothing, never everything" | invariant |
   | Choice | "position was the first attempt" | decision |
   | Workaround | "until X is fixed, do Y here" | fix X, or open an issue and record a decision with `revisit_if` |
   | Narration | "loop over the rows" | delete |
   | History | "caught 2026-06 in PR #198" | delete; the commit log has it |

3. **Write the invariant as a sentence that can be false.** "Handles
   scope carefully" cannot be false. "A read-scope operator the renderer
   does not know matches no row" can.

4. **Name the enforcer and prove it.** Find the test, analyzer, contract rule,
   or declarative `check:` enforcer (`forbid_call`, `require_call`,
   `forbid_type_assert`, `call_order`, `lock_order`, `no_call_under_lock`,
   `symbol_pin`, `forbid_pattern`, `file_parity`) that pins the invariant.
   Run `go run ./cmd/primitives compile-rule --primitive <id> "<english>"`
   to lower plain English into a verified `check:` or typed `obligations:`
   (`extra_tests`, `co_change`, `run_gen`, `manual_gate`) snippet. Then break
   the code and run it. If nothing fails, the mapping is wrong or the rule is
   unenforced: write the test or check, watch it fail, fix the code back. A
   test name that merely sounds right is not an enforcer. Record each proof
   in the PR description as `mutation -> failing test`.

   Spend this effort where it pays. A rule that already had a test, one
   you have now watched fail, can lose its comment without a registry
   entry. A rule that had no test gets the test and an entry. So does a
   rule a contributor could break while every nearby test still passes.

5. **Reach for `judge` last.** Use it alone only when no test, analyzer, or
   `check:` op can state the rule, and write it as a yes/no question where
   yes means a violation. Add a `where: "<re2>"` selector whenever only
   specific code sites can violate the rule so `judge` and PR review narrow
   to exact `file:line (Func): snippet` matches. Prefer typed `obligations:`
   (`co_change`, `extra_tests`, `run_gen`, `manual_gate`) over free-form
   `on_change:` prose whenever the post-change duty is checkable.

6. **Record a decision only where something lost.** One sentence for
   what was chosen, one `rejected` entry per alternative with the reason
   it lost, and a `revisit_if` when the comment implies one. Link it to
   its invariant with `upholds`.

7. **Two ways to do one job.** When the sweep finds two internal paths
   for the same job, merge them in this change (hard rule 14, the
   `twin-sweep` skill), by composition: a shared function, embedded type,
   narrow interface or func value that does a job of its own, never a
   helper callers steer (a flag, a mode, an options field naming the
   caller, a branch on the caller) or hand their own steps to
   (`tools.dupl/merge-by-composition`). A twin cannot wait to be merged:
   `TestNoTwinWaitsToBeMerged` fails on an entry with no `status`. Only
   sites that cannot share code get a `twins` entry, marked
   `status: apart`, with a `why` naming the reason and the test under
   `parity`.

8. **Delete the comments** the entries replace. Where a symbol is named
   in a registry entry, no pointer back is needed: `primitives for <file>` finds
   it.

9. **Check.** `go run ./cmd/primitives lint`, `go run ./cmd/primitives gen`,
   `make test`, `make analyze`.

## Reporting

End with a table: comments removed by kind, invariants added, decisions
added, mutations proven, and every rule left unenforced with the reason.
An unenforced rule is a finding, not a footnote.

## Moving prose out of AGENTS.md and the architecture documents

Same steps, with the paragraph as the comment. A hard rule becomes an
invariant on the primitive it governs, enforced by the analyzer or
contract rule that already checks it. A rule that governs files of
several primitives lives on one of them and lists the rest under
`applies`; never copy it. Delete the paragraph once
`primitives for` prints the rule on a file in every tree the rule
governs, each `applies` entry included; a tree it does not reach yet
keeps the paragraph. What stays in AGENTS.md
is how to find the registry and what no primitive can own.
