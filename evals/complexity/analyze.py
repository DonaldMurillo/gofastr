"""Relates the cognitive complexity of changed functions to how often the
change was a fix. Reads rows.csv (from main.go) and commits.raw (from git
log) in the given directory; see README.md."""
import argparse, collections, csv, math, os, re
import numpy as np

ap = argparse.ArgumentParser()
ap.add_argument("dir")
ap.add_argument("--max-files", type=int, default=30, help="drop commits changing more Go files (sweeps)")
ap.add_argument("--strict", action="store_true", help="a fix is only a fix: or fix(...): subject")
ap.add_argument("--area", action="store_true", help="add a term per repository area to the regression")
ap.add_argument("--head", help="gocognit -over 0 output for HEAD, for the threshold cost table")
ap.add_argument("--bands", default="0,1-2,3-5,6-10,11-15,16-20,21-25,26-30,31-40,41-50,51-75,76+")
args = ap.parse_args()

CONV = re.compile(r"^\s*(feat|test|tests|docs|refactor|chore|perf|style|build|ci|revert|bench)(\([^)]*\))?!?:", re.I)
def classify(subj, body):
    if args.strict:
        fix = bool(re.match(r"(?i)^\s*fix(\([^)]*\))?!?:", subj))
    elif re.match(r"(?i)^\s*fix\b", subj):
        fix = True
    elif CONV.match(subj):
        fix = False
    else:
        fix = bool(re.search(r"(?i)\bfix(es|ed)?\b", subj))
    sec = fix and bool(re.search(r"(?i)security|red-probe|red probe|\bfinding", subj + " " + body))
    return fix, sec

label = {}
for rec in open(os.path.join(args.dir, "commits.raw"), encoding="utf-8", errors="replace").read().split("\x1e"):
    parts = rec.strip("\n").split("\x1f")
    if len(parts) >= 2:
        label[parts[0].strip()] = classify(parts[1], parts[2] if len(parts) > 2 else "")

rows = [r for r in csv.DictReader(open(os.path.join(args.dir, "rows.csv")))
        if r["commit"] in label and int(r["nfiles"]) <= args.max_files]
per_commit = collections.Counter(r["commit"] for r in rows)
weight = lambda r: 1.0 / per_commit[r["commit"]]  # each commit counts once

BANDS = []
for b in args.bands.split(","):
    if b.endswith("+"): BANDS.append((int(b[:-1]), 10**9))
    elif "-" in b: lo, hi = b.split("-"); BANDS.append((int(lo), int(hi)))
    else: BANDS.append((int(b), int(b)))
def band(s):
    return next(i for i, (a, b) in enumerate(BANDS) if a <= s <= b)
def bname(i):
    a, b = BANDS[i]
    return str(a) if a == b else (f"{a}+" if b >= 10**9 else f"{a}-{b}")
REF = {i for i, (a, b) in enumerate(BANDS) if b <= 5}

def area(r):
    p = r["path"].split("/")
    return "/".join(p[:2]) if p[0] in ("cmd", "framework", "battery", "core") and len(p) > 2 else p[0]

def table(sel, outcome, title):
    w, y, n, loc = collections.defaultdict(float), collections.defaultdict(float), collections.Counter(), collections.defaultdict(list)
    for r in sel:
        i = band(int(r["score"])); w[i] += weight(r); y[i] += weight(r) * outcome(r); n[i] += 1; loc[i].append(int(r["loc"]))
    print(f"\n### {title}\n\nBase rate {sum(y.values())/sum(w.values()):.3f} over {len(sel)} rows ({sum(w.values()):.0f} commit weights).\n")
    print("| score | rows | weight | rate | 95% CI | median LOC |\n|---|---|---|---|---|---|")
    for i in range(len(BANDS)):
        if not w[i]: continue
        p, ne, z = y[i] / w[i], w[i], 1.96
        c = (p + z*z/(2*ne)) / (1 + z*z/ne); h = z*math.sqrt(p*(1-p)/ne + z*z/(4*ne*ne)) / (1 + z*z/ne)
        print(f"| {bname(i)} | {n[i]} | {w[i]:.0f} | {p:.3f} | {c-h:.3f}-{c+h:.3f} | {int(np.median(loc[i]))} |")

def logit(sel, outcome, title):
    used = [i for i in range(len(BANDS)) if i not in REF]
    areas = [a for a, c in collections.Counter(area(r) for r in sel).most_common() if c >= 300][1:] if args.area else []
    X, Y, W = [], [], []
    for r in sel:
        b = band(int(r["score"]))
        X.append([1.0, math.log(int(r["loc"])), math.log1p(int(r["changed"]))]
                 + [float(b == i) for i in used] + [float(area(r) == a) for a in areas])
        Y.append(outcome(r)); W.append(weight(r))
    X, Y, W = np.array(X), np.array(Y), np.array(W)
    beta = np.zeros(X.shape[1])
    for _ in range(100):
        p = 1 / (1 + np.exp(-(X @ beta)))
        H = (X * (W * p * (1 - p))[:, None]).T @ X + 1e-6 * np.eye(X.shape[1])
        step = np.linalg.solve(H, X.T @ (W * (Y - p))); beta += step
        if np.abs(step).max() < 1e-9: break
    se = np.sqrt(np.diag(np.linalg.inv(H)))
    names = ["log(LOC)", "log1p(lines changed)"] + [bname(i) for i in used]
    print(f"\n### {title}\n\nOdds ratio against scores 0-5, with size and change size held equal"
          + (f" and {len(areas)} area terms" if areas else "") + ".\n")
    print("| term | odds ratio | 95% CI |\n|---|---|---|")
    for k, name in enumerate(names, start=1):
        lo, hi = (math.exp(min(700, beta[k] + d * 1.96 * se[k])) for d in (-1, 1))
        print(f"| {name} | {math.exp(beta[k]):.2f} | {lo:.2f}-{hi:.2f} |")

isfix = lambda r: float(label[r["commit"]][0])
issec = lambda r: float(label[r["commit"]][1])
prod = [r for r in rows if r["test"] == "false"]
test = [r for r in rows if r["test"] == "true"]
print(f"Commits with a changed function: {len(per_commit)}, of them fixes: "
      f"{sum(1 for h in per_commit if label[h][0])}. Commits changing over {args.max_files} Go files dropped.")
table(prod, isfix, "Non-test functions: share of changes that are fixes")
logit(prod, isfix, "Non-test functions: odds that a change is a fix")
table(test, isfix, "Test functions: share of changes that are fixes")
logit(test, isfix, "Test functions: odds that a change is a fix")
logit(prod, issec, "Non-test functions: odds that a change is a security fix")

if args.head:
    headp = [int(l.split()[0]) for l in open(args.head) if not l.split()[3].split(":")[0].endswith("_test.go")]
    fw = sum(weight(r) for r in prod if isfix(r)); aw = sum(weight(r) for r in prod)
    print("\n### What a threshold covers (non-test)\n")
    print("| threshold | fix weight above it | change weight above it | functions above it at HEAD | share of functions |\n|---|---|---|---|---|")
    for T in (10, 15, 20, 25, 30, 40, 50, 75):
        f = sum(weight(r) for r in prod if isfix(r) and int(r["score"]) > T)
        a = sum(weight(r) for r in prod if int(r["score"]) > T)
        n = sum(1 for s in headp if s > T)
        print(f"| {T} | {f/fw:.1%} | {a/aw:.1%} | {n} | {n/len(headp):.1%} |")
