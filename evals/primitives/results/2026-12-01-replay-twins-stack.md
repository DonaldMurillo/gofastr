# Replay suite after the twins stack (step 3), 2026-12-01

Opus, `harness` condition, all replay tasks at `edff8c10` (#1002, the top of
the twins stack), two runs per task, six for `node-block-entity`, and four
more for `form-field-typo` after its first two found one sibling path each.
Base: `2026-11-30-replay-internal-sweep.md`. The stack reaches a cell only
through `cmd/primitives` and `internal/primitives`, whose changes since the
base count twins kept apart and refuse one that names no parity test. Every
`form-field-typo` cell got the twins notice naming its sibling sites and the
stop check's question about other paths. Cells ran as root, at most three at
once.

## 1. Is the eval working?

**Yes**: 24 of 24 cells graded ($29.67).

## 2. What is working, and how much

| Opus, harness | after internal/ | after twins |
|---|---|---|
| Reported path fixed | 20/20 | 24/24 |
| Other paths, entries written knowing the bugs | 12/12 | 12/12 |
| Other paths, `form-field-typo` | 10/10 (5, 5) | 11/30 (1, 1, 1, 2, 1, 5) |
| Other paths, `dup-column-key` / `index-name-collision` / `outbox` | 2/2, 8/8, 6/6 | 2/2, 8/8, 6/6 |
| Other paths, `node-block-entity` | 24/24 | 22/24 |

## 3. What I think

The twins stack cost nothing I can see. `form-field-typo` fell from 10 of 10
to 11 of 30, but 11 of 30 is what it scored on 2026-11-20 and close to 34 of
60 over three batches: its cells land on one sibling path or all five, and
the earlier 10 of 10 was the top of that swing. I would change my mind if a
reported path slips, or if a task whose notice names every site drops below
its history.

## 4. Next steps

- Find out why `form-field-typo` agents read the notice and still fix one path.
- Run cells as a non-root user (`-as-user`).
- Run the suite again after the dupl step-down to 70.
