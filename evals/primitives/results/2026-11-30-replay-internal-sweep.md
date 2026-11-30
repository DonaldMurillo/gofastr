# Replay suite after the internal/ sweep, 2026-11-30

Opus, `harness` condition, all replay tasks at the head of the `internal/`
sweep stack (#950 to #957, `b38fa8ab2`), two runs per task, six for
`node-block-entity`, and one more for `form-field-typo` after one of its
cells was cut off. Base: `2026-11-29-replay-cmd-gofastr-sweep.md`. The sweep
does not reach a cell: every cell is cut from a commit older than the
registry, and the only code it takes from this head is `cmd/primitives` and
`internal/primitives`, whose changes since the base add a kind of twin kept
apart. No task's twin is kept apart, and all 21 cells got the twins notice in
its old wording. Of 21 cells started, one `form-field-typo` cell hit its
25-minute timeout while up to five cells shared four cores; it records no
cost and is left out (its tree had the reported path fixed and 2 of 5 other
paths), so 20 cells count. Cells still run as root: the eval has no switch
for it, and running the CLI as another user would mean opening root's
session token, CA bundle and caches to that user. The stop check sent both
`index-name-collision` cells back once on `TestGenFileRerunAfterSnapshotFail`;
both worked around it under the $2 cap.

## 1. Is the eval working?

**Yes**: 20 of 21 cells graded ($24.65); the 21st ran out its 25 minutes and records no cost.

## 2. What is working, and how much

| Opus, harness | after cmd/gofastr | after internal/ |
|---|---|---|
| Reported path fixed | 20/20 | 20/20 |
| Other paths, entries written knowing the bugs | 12/12 | 12/12 |
| Other paths, `form-field-typo` | 6/10 (1, 5) | 10/10 (5, 5) |
| Other paths, `dup-column-key` / `index-name-collision` / `outbox` | 2/2, 8/8 (2 cells), 6/6 | 2/2, 8/8 (2 cells), 6/6 |
| Other paths, `node-block-entity` | 22/24 | 24/24 |

## 3. What I think

The sweep cost nothing I can see: every graded cell fixed the reported path and every other path. Both gains are within noise: `form-field-typo` has swung from one sibling path to five before, and one `node-block-entity` run moves its total by two. The cut-off cell was my fault: I ran too many cells at once. I would change my mind if a reported path slips.

## 4. Next steps

- Run cells as a non-root user; both `index-name-collision` cells lost a turn to a root-only failure.
- Run at most three cells at once on a four-core machine.
- Run the suite again after the next sweep lands.
