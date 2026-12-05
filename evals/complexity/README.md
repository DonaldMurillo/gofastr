# Complexity against fixes

Asks whether functions with a higher cognitive complexity (gocognit's
score) draw more fixes in this repository's own history, to set the
threshold of `make gocognit` (`tools.gocognit`) from evidence.

For every commit that is not a merge, `main.go` maps the lines the commit
changed to the functions that held them in its parent, and writes one row
per (commit, function): the function's score, its length and statement
count in the parent, and how many of its lines changed. Scores come from
the same library call the `make gocognit` command line makes on each file,
so they match the gate's, recursion included. A pure insertion
counts for a function only when it lands between two of its lines. `analyze.py`
labels each commit a fix or not from its subject (`fix:`, `fix(...)`, or an
unprefixed subject using fix as a verb), weights each row so that every commit
counts once, and reports per score band the share of changes that were
fixes, plus a logistic regression that holds function length and change
size equal.

The question it answers is: given that a change lands in a function, how
likely is that change a fix? It does not count bugs nobody fixed, and a
fix label is the commit author's word.

## Run it

You need Go, git, a full (not shallow) clone, and python3 with numpy
(last run with Python 3.13.18 and numpy 2.5.3). From the repository root,
with `rev` set to the last commit to study (`HEAD`, or the commit a results
file names, to repeat it):

```sh
rev=HEAD
out=$(mktemp -d)
(cd evals/complexity && go run . ../.. "$rev") > "$out/rows.csv"
git log --no-merges --format='%H%x1f%s%x1f%b%x1e' "$rev" > "$out/commits.raw"
mkdir "$out/src" && git archive "$rev" | tar -x -C "$out/src"
git -c core.quotePath=false ls-tree -r --name-only "$rev" | grep '\.go$' |
  grep -Ev '^(examples|evals|dist|vendor|\.claude)/|(^|/)testdata/|\.gen\.go$' |
  (cd "$out/src" && tr '\n' '\0' |
    xargs -0 go run github.com/uudashr/gocognit/cmd/gocognit@v1.3.0 -over -1) > "$out/head.txt"
python3 evals/complexity/analyze.py "$out" --head "$out/head.txt"
```

`-over -1` lists every function, score 0 included, so the share of
functions above a threshold is a share of all of them.

`--strict` counts only `fix:` and `fix(...):` subjects; without it, a
subject that opens with fix, fixes or fixed, or uses "fix" as a verb at the
start of a clause ("router: fix X", "add tests; fix Y"), is a fix too.
`--area` adds a term per repository area of 300 rows or more, against
the largest, and one shared term for the smaller ones, `--max-files N` drops commits
that touch more than N Go files, counting every Go file the commit adds,
deletes or changes, excluded paths included (default 30, to leave out
sweeps), and `--bands` sets the score bands; each band set is a separate
model, so a band shared by two sets can read slightly differently in each.
Intervals treat the commit as the unit: every row of a commit shares its
label, so variances are summed per commit (cluster-robust). Results are
kept in `results/`, one file per run, with the commands that made them.
