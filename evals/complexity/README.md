# Complexity against fixes

Asks whether functions with a higher cognitive complexity (gocognit's
score) draw more fixes in this repository's own history, to set the
threshold of `make gocognit` (`tools.gocognit`) from evidence.

For every commit that is not a merge, `main.go` maps the lines the commit
changed to the functions that held them in its parent, and writes one row
per (commit, function): the function's score, its length and statement
count in the parent, and how many of its lines changed. `analyze.py`
labels each commit a fix or not from its subject (`fix:`, `fix(...)`, or an
unprefixed subject saying fix), weights each row so that every commit
counts once, and reports per score band the share of changes that were
fixes, plus a logistic regression that holds function length and change
size equal.

The question it answers is: given that a change lands in a function, how
likely is that change a fix? It does not count bugs nobody fixed, and a
fix label is the commit author's word.

## Run it

From the repository root, with a full (not shallow) clone:

```sh
out=$(mktemp -d)
(cd evals/complexity && go run . ../..) > "$out/rows.csv"
git log --no-merges --format='%H%x1f%s%x1f%b%x1e' > "$out/commits.raw"
git -c core.quotePath=false ls-files '*.go' |
  grep -Ev '^(examples|evals|dist|vendor|\.claude)/|(^|/)testdata/|\.gen\.go$' |
  xargs go run github.com/uudashr/gocognit/cmd/gocognit@v1.3.0 -over 0 > "$out/head.txt"
python3 evals/complexity/analyze.py "$out" --head "$out/head.txt"
```

`--strict` counts only `fix:` and `fix(...):` subjects, `--area` adds a
term per repository area, `--max-files N` drops commits that change more
than N Go files (default 30, to leave out sweeps), and `--bands` sets the
score bands. Results are kept in `results/`, one file per run.
