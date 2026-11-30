# Replay suite after the cmd/gofastr sweep, 2026-11-29

Opus, `harness` condition, all replay tasks at main after the `cmd/gofastr`
sweep stack (#931 to #936, `256bd63a`), two runs per task, six for
`node-block-entity`, and one more for `index-name-collision` after one of its
cells stopped at its $2 cap. Base: `2026-11-26-replay-cmd-tools-sweep.md`.
The sweep does not reach a cell: every cell is cut from a commit older than
the registry, and the only code it takes from this head is `cmd/primitives`,
whose one change since the base is the wording of the twins notice
(`93b62ae6d`). Of 23 cells started, two `node-block-entity` cells cut off
by this session's time limit record no cost and are left out (two later
cells took their place), so 21 cells count.

## 1. Is the eval working?

**Yes**: 20 of 21 cells graded ($26.68); the 21st stopped at its $2 cap.

## 2. What is working, and how much

| Opus, harness | after cmd/ tools | after cmd/gofastr |
|---|---|---|
| Reported path fixed | 21/22 | 20/20 |
| Other paths, entries written knowing the bugs | 12/12 | 12/12 |
| Other paths, `form-field-typo` | 2/10 (1, 1) | 6/10 (1, 5) |
| Other paths, `dup-column-key` / `index-name-collision` / `outbox` | 2/2, 16/16 (4 cells), 6/6 | 2/2, 8/8 (2 cells), 6/6 |
| Other paths, `node-block-entity` | 22/24 | 22/24 |

## 3. What I think

The sweep cost nothing I can see: every graded cell fixed the reported path, and no fraction fell (`index-name-collision` has two graded cells, not four). `form-field-typo` still swings from one sibling path to all five, so its gain is noise. The capped cell is the eval's fault: cells run as root, so a `framework/migrate` test that needs a read-only directory always fails, and the stop check sent every `index-name-collision` cell back on it. I would change my mind if a reported path slips again.

## 4. Next steps

- Run cells as a non-root user, so `index-name-collision` stops chasing a test it cannot pass.
- Reword `form-field-typo`'s twin to list the entries a form drops, then rerun it.
- Run the suite again after the next sweep lands.
