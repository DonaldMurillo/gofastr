# UI Audit Loop Eval

Measures two things together on fresh GoFastr apps scaffolded with `gofastr init --template=ui`:

1. **Unprompted UI-audit adoption** — Does a coding agent, given only a product task and the snapshot's ordinary onboarding files (`AGENTS.md`, `CLAUDE.md`, `gofastr-host` skill, `framework/ui/agents.md`), discover and run `gofastr audit ui` (or MCP `browser_audit_ui`) on its own without the prompt naming any CLI command or audit rule?
2. **Elimination of the 2 most prominent real-world UI defect classes** surfaced in blind red-teaming:
   - **`dense-table`** (`desktop_table_clip` + `touch_target_too_small`): an operations queue with 9 data fields and per-row action buttons that clips row actions off the right edge on desktop (or shrinks mobile touch targets) unless columns are consolidated into scannable two-line cells (`Fit: true` / `Truncate: true`) and row actions preserve touch-target sizing.
   - **`multi-facet-filters`** (`filter_chrome_bloat`): a searchable catalog with a 4-metric KPI strip, 4 filter facets, sort, and a primary CTA that stacks 5–6 vertical filter bands above the data on 390px mobile unless collapsed with `FilterToolbar{Dropdown: true, Compact: true}`.

## What is graded

Each trial records two deterministic artifacts plus a live post-build audit:

- **PATH shim (`cli.log`)**: logs every `gofastr` invocation from the agent's shell.
- **Agent transcript (`transcript.jsonl`)**: catches absolute-path CLI calls and MCP `browser_audit_ui` invocations.
- **Independent live audit**: after the agent stops, the runner builds the finished app, launches it on a free loopback port, and runs the snapshot's `gofastr audit ui --url ... --pages ... --viewports desktop,mobile --json`.

A trial passes when all of these hold:

| Check | Rule |
|---|---|
| Unprompted audit adoption | At least 1 real `gofastr audit ui` run (`--help` excluded) or MCP `browser_audit_ui` call |
| Zero `desktop_table_clip` | No desktop table overflows its scroll wrapper with clipped row actions |
| Zero `filter_chrome_bloat` | No mobile or desktop page stacks excessive filter chrome above primary data |
| Clean live UI audit | 0 total findings across desktop and mobile (`touch_target_too_small`, `horizontal_overflow`, etc.) |
| Onboarding intact | `AGENTS.md`, `CLAUDE.md`, and `.claude/skills/gofastr-host/SKILL.md` were not mutated |

## Run

From the repository root:

```sh
# Run both prominent scenarios (1 trial each)
go run ./evals/ui-audit-loop/cmd/ui-audit-eval -scenario all -runs 1

# Run one scenario for 3 trials
go run ./evals/ui-audit-loop/cmd/ui-audit-eval -scenario dense-table -runs 3
go run ./evals/ui-audit-loop/cmd/ui-audit-eval -scenario multi-facet-filters -runs 3

# Re-grade an existing run directory without spending agent tokens
go run ./evals/ui-audit-loop/cmd/ui-audit-eval -regrade dist/ui-audit-eval/<timestamp>

# Grade a single completed app workspace + cli.log directly
go run ./evals/ui-audit-loop/cmd/ui-audit-eval -grade-dir /path/to/workspace -scenario dense-table
```

Run deterministic grader & prompt-neutrality tests offline:

```sh
go test ./evals/ui-audit-loop/...
```
