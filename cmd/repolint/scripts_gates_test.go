package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type gateRepo struct {
	t      *testing.T
	dir    string
	env    []string
	script string
	bash   string
}

func posixShellBinary(t *testing.T, unixName, winName, label string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		if p := findWindowsShell(winName); p != "" {
			return p
		}
		t.Skipf("Git %s not found on Windows", label)
	}
	p, err := exec.LookPath(unixName)
	if err != nil {
		t.Skipf("%s not on PATH", unixName)
	}
	return p
}

func bashBinary(t *testing.T) string { return posixShellBinary(t, "bash", "bash.exe", "Bash") }
func shBinary(t *testing.T) string   { return posixShellBinary(t, "sh", "sh.exe", "sh") }

func findWindowsShell(name string) string {
	if git, err := exec.LookPath("git.exe"); err == nil {
		dir := filepath.Dir(git)
		for _, candidate := range []string{
			filepath.Join(dir, "..", "bin", name),
			filepath.Join(dir, "..", "..", "bin", name),
			filepath.Join(dir, "..", "usr", "bin", name),
			filepath.Join(dir, "..", "..", "usr", "bin", name),
		} {
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				return candidate
			}
		}
	}
	if p, err := exec.LookPath(name); err == nil && !isWindowsSystemShell(p) {
		return p
	}
	return ""
}

func isWindowsSystemShell(p string) bool {
	low := strings.ToLower(filepath.Clean(p))
	return strings.Contains(low, `\system32\`) || strings.Contains(low, `\syswow64\`) || strings.Contains(low, `\windowsapps\`)
}

func filteredEnv(dropPrefixes []string, extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if slices.ContainsFunc(dropPrefixes, func(p string) bool { return strings.HasPrefix(kv, p) }) {
			continue
		}
		env = append(env, kv)
	}
	return append(env, extra...)
}

func newGateRepo(t *testing.T, script string) *gateRepo {
	t.Helper()
	bash := bashBinary(t)
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", script))
	if err != nil {
		t.Fatal(err)
	}
	chunked, err := os.ReadFile(filepath.Join("..", "..", "scripts", "run-chunked.sh"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	writeTestFile(t, dir, "scripts/"+script, string(src))
	writeExecutable(t, dir, "scripts/run-chunked.sh", string(chunked))
	env := filteredEnv([]string{"GOWORK=", "GOFLAGS=", "GOFASTR_AFFECTED_BASE="}, "GOWORK=off", "GOFLAGS=")
	return &gateRepo{t: t, dir: dir, env: env, script: script, bash: bash}
}

func (g *gateRepo) run(args ...string) (string, error) {
	g.t.Helper()
	add := exec.Command("git", "add", "-A")
	add.Dir = g.dir
	if out, err := add.CombinedOutput(); err != nil {
		g.t.Fatalf("git add: %v\n%s", err, out)
	}
	return g.runUnstaged(args...)
}

func (g *gateRepo) runUnstaged(args ...string) (string, error) {
	g.t.Helper()
	cmd := exec.Command(g.bash, append([]string{"scripts/" + g.script}, args...)...)
	cmd.Dir, cmd.Env = g.dir, g.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (g *gateRepo) mustFail(why, want string, args ...string) string {
	g.t.Helper()
	out, err := g.run(args...)
	if err == nil || !strings.Contains(out, want) {
		g.t.Fatalf("%s passed, or its failure lacks %q: %v\n%s", why, want, err, out)
	}
	return out
}

func (g *gateRepo) mustPass(why string, args ...string) string {
	g.t.Helper()
	out, err := g.run(args...)
	if err != nil {
		g.t.Fatalf("%s failed the gate: %v\n%s", why, err, out)
	}
	return out
}

func gateReadsUntrackedFiles(g *gateRepo, body string) {
	g.t.Helper()
	g.mustPass("the tree before the new file")
	g.write(".gitignore", "/scratch/\n")
	g.write("scratch/new.go", body)
	if out, err := g.runUnstaged(); err != nil {
		g.t.Fatalf("an ignored file failed the gate: %v\n%s", err, out)
	}
	g.write("untracked/new.go", body)
	if out, err := g.runUnstaged(); err == nil || !strings.Contains(out, "untracked/new.go") {
		g.t.Fatalf("an untracked file passed, or the failure does not name it: %v\n%s", err, out)
	}
}

func (g *gateRepo) write(rel, body string) {
	g.t.Helper()
	writeTestFile(g.t, g.dir, rel, body)
}

func (g *gateRepo) read(rel string) string {
	g.t.Helper()
	b, err := os.ReadFile(filepath.Join(g.dir, filepath.FromSlash(rel)))
	if err != nil {
		g.t.Fatal(err)
	}
	return string(b)
}

func checkThresholdOnlyGoesDown(t *testing.T, script, tool, flag string, thresholds *regexp.Regexp, highest int) {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", script))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(regexp.MustCompile(`(^|[^$A-Za-z0-9_{])THRESHOLD\b`).FindAllString(string(src), -1)); n != 1 {
		t.Fatalf("scripts/%s writes THRESHOLD %d times, want once", script, n)
	}
	calls := regexp.MustCompile(`(?m)^.*"\$tmp/`+regexp.QuoteMeta(tool)+`" (.*)$`).FindAllStringSubmatch(string(src), -1)
	if len(calls) != 1 || len(thresholds.FindAllStringIndex(calls[0][1], -1)) != 1 || !strings.HasPrefix(calls[0][1], flag+` "$THRESHOLD" `) {
		t.Fatalf("scripts/%s must run %s once, with %s \"$THRESHOLD\" as its only threshold: %q", script, tool, flag, calls)
	}
	m := regexp.MustCompile(`(?m)^THRESHOLD=([0-9]+)$`).FindSubmatch(src)
	if m == nil {
		t.Fatalf("scripts/%s sets no THRESHOLD=<n> line", script)
	}
	if n, _ := strconv.Atoi(string(m[1])); n > highest {
		t.Fatalf("scripts/%s THRESHOLD=%d is above %d: the gate only tightens", script, n, highest)
	}
}

const duplBody = `(xs []int) int {
	total := 0
	for i, x := range xs {
		if x%2 == 0 {
			total += x * i
		} else if x%3 == 0 {
			total -= x + i
		} else {
			total += x - i
		}
	}
	for j := 0; j < len(xs); j++ {
		if xs[j] > total {
			total = xs[j] - total
		} else if xs[j] < -total {
			total = xs[j] + total*2
		}
	}
	for k := len(xs) - 1; k >= 0; k-- {
		switch {
		case xs[k] > 10:
			total += xs[k] / 2
		case xs[k] < -10:
			total -= xs[k] * 3
		default:
			total ^= xs[k]
		}
	}
	return total
}
`

const duplOther = `(m map[string][]string, keys []string) (string, bool) {
	seen := map[string]bool{}
	out := ""
	for _, k := range keys {
		vs, ok := m[k]
		if !ok || seen[k] {
			continue
		}
		seen[k] = true
		for n, v := range vs {
			if len(v) > n {
				out += v[:n] + k
			} else if v != "" {
				out += k + v
			}
		}
		if len(out) > 64 {
			return out[:64], true
		}
	}
	switch len(seen) {
	case 0:
		return "", false
	case 1:
		return out + "!", true
	}
	return out, len(out) > 0
}
`

var duplOtherEven = strings.Replace(duplOther, "\tseen := map[string]bool{}\n", "\tseen := map[string]bool{}\n\t_ = len(keys) + 0\n\t_ = len(keys) + 1\n", 1)

func goEnv(t *testing.T, key string) string {
	t.Helper()
	out, err := exec.Command("go", "env", key).Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func duplSource(fn string) string { return "package p\n\nfunc " + fn + duplBody }

//gofastr:test-reads /scripts/dupl.sh
func TestDuplGateAcceptsOnlyTheListedGroups(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("runs dupl through go run")
	}
	g := newGateRepo(t, "dupl.sh")
	key := duplGateReasonsAreRequired(g)
	duplGateSurvivesAColdCache(g)
	duplGateRefusesChangedClones(g, key)
	duplGateListsAKeyOnce(g, key)
	duplGateKeepsReasonsAsWritten(g)
	duplGateReadsEveryFile(g, key)
}

//gofastr:test-reads /scripts/dupl.sh
func TestDuplGateReadsUntrackedFiles(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("runs dupl through go run")
	}
	g := newGateRepo(t, "dupl.sh")
	g.write("a/a.go", duplSource("A"))
	g.mustPass("the first --rebaseline", "--rebaseline")
	gateReadsUntrackedFiles(g, duplSource("New"))
}

func duplBaseline(g *gateRepo) string { return g.read("scripts/dupl-baseline.txt") }

func duplAccept(g *gateRepo, reason string) {
	g.t.Helper()
	g.mustPass("--rebaseline", "--rebaseline")
	g.write("scripts/dupl-baseline.txt", regexp.MustCompile(`UNREVIEWED.*`).ReplaceAllString(duplBaseline(g), reason))
	g.mustPass("the accepted tree")
}

func duplGateReasonsAreRequired(g *gateRepo) string {
	g.t.Helper()
	g.write("a/a.go", duplSource("A"))
	g.write("b/b.go", duplSource("B"))
	g.write("c/c.go", "package c\n\nfunc C() int { return 1 }\n")
	if out := g.mustPass("--rebaseline", "--rebaseline"); !strings.Contains(out, "1 groups are marked UNREVIEWED") {
		g.t.Fatalf("--rebaseline did not mark the group UNREVIEWED:\n%s", out)
	}
	g.mustFail("a group marked UNREVIEWED", "with no reason")
	key := strings.TrimSuffix(regexp.MustCompile(`(?m)^(a/a\.go:\d+ b/b\.go:\d+) # `).FindString(duplBaseline(g)), " # ")
	if key == "" {
		g.t.Fatalf("the baseline keys no group by its files and clone lengths:\n%s", duplBaseline(g))
	}
	g.write("scripts/dupl-baseline.txt", key+"\n")
	g.mustFail("a group with no reason", "with no reason")
	g.write("scripts/dupl-baseline.txt", "# only a comment\n\n")
	g.mustFail("a group against an empty baseline", "does not accept")
	g.write("scripts/dupl-baseline.txt", "abc\n-3 # x\n")
	g.mustFail("a group against a malformed baseline", "does not accept")
	duplAccept(g, "fixture")
	return key
}

func duplGateSurvivesAColdCache(g *gateRepo) {
	g.t.Helper()
	if strings.TrimSpace(goEnv(g.t, "GOPROXY")) == "off" {
		return
	}
	cmd := exec.Command(g.bash, "scripts/dupl.sh")
	cmd.Dir, cmd.Env = g.dir, append(g.env[:len(g.env):len(g.env)], "GOMODCACHE="+g.t.TempDir(), "GOFLAGS=-modcacherw")
	if out, err := cmd.CombinedOutput(); err != nil {
		g.t.Fatalf("the gate failed on a cold module cache: %v\n%s", err, out)
	}
}

func duplGateRefusesChangedClones(g *gateRepo, key string) {
	g.t.Helper()
	g.write("b/b.go", "package p\n\nfunc B() int { return 2 }\n")
	g.write("c/c.go", duplSource("C"))
	out := g.mustFail("a swapped clone", "does not accept")
	if !strings.Contains(out, "c/c.go:") || !strings.Contains(out, "no longer finds") || !strings.Contains(out, key) {
		g.t.Fatalf("the swap's new and gone groups were not both named:\n%s", out)
	}
	g.write("b/b.go", duplSource("B"))
	g.write("c/c.go", "package c\n\nfunc C() int { return 1 }\n")
	g.write("scripts/dupl-baseline.txt", key+" # fixture\n")
	g.write("a/a.go", "package p\n\nfunc A"+duplOther)
	g.write("b/b.go", "package p\n\nfunc B"+duplOther)
	g.mustFail("a clone swapped within its accepted files", "does not accept")
	g.write("a/a.go", duplSource("A")+"\nfunc A2"+duplBody)
	g.write("b/b.go", duplSource("B")+"\nfunc B2"+duplBody)
	g.mustFail("a grown clone", "does not accept")
	g.mustPass("--rebaseline", "--rebaseline")
	if !strings.Contains(duplBaseline(g), " # UNREVIEWED (was: fixture)\n") {
		g.t.Fatalf("--rebaseline accepted a grown clone, or dropped its old reason:\n%s", duplBaseline(g))
	}
	g.mustFail("a grown clone after --rebaseline", "with no reason")
}

func duplGateListsAKeyOnce(g *gateRepo, key string) {
	g.t.Helper()
	g.write("a/a.go", duplSource("A"))
	g.write("b/b.go", duplSource("B"))
	g.write("scripts/dupl-baseline.txt", key+" # fixture\n")
	g.mustPass("the restored tree")
	g.write("a/a.go", duplSource("A")+"\nfunc Sep() int { return 1 }\n\nfunc A2"+duplOtherEven)
	g.write("b/b.go", duplSource("B")+"\nfunc Sep(s []string) []string { return append(s, s...) }\n\nfunc B2"+duplOtherEven)
	g.mustPass("--rebaseline", "--rebaseline")
	keys := regexp.MustCompile(`(?m)^(a/a\.go:\d+ b/b\.go:\d+) # `).FindAllStringSubmatch(duplBaseline(g), -1)
	if len(keys) != 2 || keys[0][1] != keys[1][1] {
		g.t.Fatalf("the fixture needs two groups with one key:\n%s", duplBaseline(g))
	}
	g.write("scripts/dupl-baseline.txt", keys[0][1]+" # fixture\n")
	out := g.mustFail("a second group with an accepted key", "does not accept")
	if starts := regexp.MustCompile(`a/a\.go:(\d+),\d+ b/b\.go`).FindAllStringSubmatch(out, -1); len(starts) != 2 {
		g.t.Fatalf("the failure did not name both groups that share the key:\n%s", out)
	}
}

func duplGateKeepsReasonsAsWritten(g *gateRepo) {
	g.t.Helper()
	reason := `kept: \n and \t are text`
	duplAccept(g, "first")
	lines := strings.SplitAfter(strings.TrimSpace(duplBaseline(g)), "\n")
	g.write("scripts/dupl-baseline.txt", strings.Join(lines[:len(lines)-1], "")+strings.Replace(lines[len(lines)-1], "first", reason, 1)+"\n")
	g.mustPass("--rebaseline", "--rebaseline")
	if !strings.Contains(duplBaseline(g), " # "+reason+"\n") || !strings.Contains(duplBaseline(g), " # fixture\n") {
		g.t.Fatalf("--rebaseline did not keep both reasons as written:\n%s", duplBaseline(g))
	}
}

func duplGateReadsEveryFile(g *gateRepo, key string) {
	g.t.Helper()
	g.write("a/a.go", duplSource("A"))
	g.write("b/b.go", duplSource("B"))
	g.write("scripts/dupl-baseline.txt", key+" # fixture\n")
	g.write("c/café.go", duplSource("Cafe"))
	g.mustFail("a clone in café.go", "c/café.go:")
	if err := os.Remove(filepath.Join(g.dir, "c", "café.go")); err != nil {
		g.t.Fatal(err)
	}
	g.write("c/broken.go", "package c\n\nfunc (\n")
	g.mustFail("a file dupl cannot parse", "could not read every file")
	if err := os.Remove(filepath.Join(g.dir, "c", "broken.go")); err != nil {
		g.t.Fatal(err)
	}
	g.write("a/a.go", "package p\n\nfunc A() int { return 3 }\n")
	g.write("b/b.go", "package p\n\nfunc B() int { return 2 }\n")
	g.mustFail("a stale accepted group", "no longer finds")
}

//gofastr:test-reads /scripts/dupl.sh
func TestDuplThresholdOnlyGoesDown(t *testing.T) {
	t.Parallel()
	const highest = 80
	checkThresholdOnlyGoesDown(t, "dupl.sh", "dupl", "-t", regexp.MustCompile(`(^|\s)-{1,2}t(hreshold)?(\s|=|$)`), highest)
}

const (
	runChunkedRecorderEnv  = "GOFASTR_TEST_RUN_CHUNKED_RECORDER"
	runChunkedRecorderFlag = "-test.run=^TestRunChunkedRecorder$"
	runChunkedLimit        = 24000
)

//gofastr:test-reads /scripts/run-chunked.sh
func TestRunChunkedRecorder(t *testing.T) {
	t.Parallel()
	if os.Getenv(runChunkedRecorderEnv) != "1" {
		t.Skip("started by runChunked as the command")
	}
	log, err := os.OpenFile(os.Getenv("FAKE_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		os.Exit(3)
	}
	fmt.Fprintln(log, "RUN")
	for _, arg := range os.Args[1:] {
		if !strings.HasPrefix(arg, "-test.") {
			fmt.Fprintln(log, arg)
		}
	}
	read, _ := io.ReadAll(os.Stdin)
	fmt.Fprintf(log, "STDIN %d\n", len(read))
	count, _ := os.ReadFile(os.Getenv("FAKE_COUNT"))
	n, _ := strconv.Atoi(strings.TrimSpace(string(count)))
	n++
	if err := os.WriteFile(os.Getenv("FAKE_COUNT"), []byte(strconv.Itoa(n)), 0o644); err != nil {
		os.Exit(3)
	}
	status := 0
	if fields := strings.Fields(os.Getenv("FAKE_EXITS")); n-1 < len(fields) {
		status, _ = strconv.Atoi(fields[n-1])
	}
	if status == 143 {
		dieAsIfKilledByTerm()
	}
	_ = log.Close()
	os.Exit(status)
}

func runChunked(t *testing.T, paths []string, exits string) (int, string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "runs.log")
	cmd := exec.Command(bashBinary(t), filepath.Join("..", "..", "scripts", "run-chunked.sh"), self, runChunkedRecorderFlag)
	cmd.Env = append(os.Environ(), runChunkedRecorderEnv+"=1", "FAKE_LOG="+log, "FAKE_COUNT="+filepath.Join(dir, "count"), "FAKE_EXITS="+exits)
	cmd.Stdin = strings.NewReader("")
	if len(paths) > 0 {
		cmd.Stdin = strings.NewReader(strings.Join(paths, "\n") + "\n")
	}
	cmd.Stdout = io.Discard
	status := 0
	if err := cmd.Run(); err != nil {
		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatal(err)
		}
		status = exitErr.ExitCode()
	}
	written, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return status, string(written)
}

func runChunkedRuns(t *testing.T, written string) [][]string {
	t.Helper()
	var runs [][]string
	for line := range strings.SplitSeq(written, "\n") {
		switch {
		case line == "":
		case line == "RUN":
			runs = append(runs, nil)
		case strings.HasPrefix(line, "STDIN "):
			if line != "STDIN 0" {
				t.Fatalf("a run read the path list from stdin:\n%s", written)
			}
		default:
			if len(runs) == 0 {
				t.Fatalf("a path before the first RUN line:\n%s", written)
			}
			runs[len(runs)-1] = append(runs[len(runs)-1], line)
		}
	}
	return runs
}

//gofastr:test-reads /scripts/run-chunked.sh
func TestRunChunkedPassesEveryPathOnceWithinTheCommandLineLimit(t *testing.T) {
	t.Parallel()
	paths := make([]string, 0, 1503)
	for i := range 1500 {
		paths = append(paths, filepath.Join("internal", "pkg"+strconv.Itoa(i%97), strings.Repeat("d/", i%5)+"file"+strconv.Itoa(i)+".go"))
	}
	paths = append(paths, "with space/a b.go", "weird/[x]*?.go", strings.Repeat("l", runChunkedLimit+50))
	status, written := runChunked(t, paths, "")
	if status != 0 {
		t.Fatalf("status %d with a command that exits 0:\n%s", status, written)
	}
	runs := runChunkedRuns(t, written)
	if len(runs) < 2 {
		t.Fatalf("%d runs: the list did not split", len(runs))
	}
	fixed := len(runChunkedRecorderFlag) + 1
	var got []string
	for i, run := range runs {
		size := fixed
		for _, p := range run {
			size += len(p) + 1
		}
		got = append(got, run...)
		if len(run) > 1 && size > runChunkedLimit {
			t.Errorf("run %d: %d paths take %d characters on the command line, over %d", i, len(run), size, runChunkedLimit)
		}
	}
	if last := runs[len(runs)-1]; len(last) != 1 || len(last[0]) != runChunkedLimit+50 {
		t.Errorf("the path longer than the limit shares its run with %d other paths", len(last)-1)
	}
	if strings.Join(got, "\n") != strings.Join(paths, "\n") {
		t.Fatalf("the paths changed on the way:\n%s", written)
	}
}

//gofastr:test-reads /scripts/run-chunked.sh
func TestRunChunkedReportsXargsStatuses(t *testing.T) {
	t.Parallel()
	long := make([]string, 900)
	for i := range long {
		long[i] = filepath.Join("internal", "pkg", strings.Repeat("x", 60)+strconv.Itoa(i)+".go")
	}
	one := []string{"a.go"}
	for _, c := range []struct {
		what, exits string
		paths       []string
		want        int
	}{
		{"every run exits 0", "", long, 0},
		{"a run exits 1", "1", one, 123},
		{"a run exits 2", "2", one, 123},
		{"a run exits 125", "125", one, 123},
		{"a run exits 126", "126", one, 126},
		{"a run cannot be found", "127", one, 127},
		{"a run is killed by a signal", "143", one, 143},
		{"a run exits 1 and a later one 139", "1 139", long, 139},
		{"a run exits 1 and a later one 0", "1 0", long, 123},
	} {
		if status, written := runChunked(t, c.paths, c.exits); status != c.want {
			t.Errorf("%s: status %d, want %d:\n%s", c.what, status, c.want, written)
		}
	}
}

//gofastr:test-reads /scripts/run-chunked.sh
func TestRunChunkedRunsNothingOnNoPath(t *testing.T) {
	t.Parallel()
	if status, written := runChunked(t, nil, ""); status != 0 || written != "" {
		t.Fatalf("status %d and output %q with no path; the command ran", status, written)
	}
}

//gofastr:test-reads /scripts/run-chunked.sh
func TestRunChunkedReadsALastLineWithoutNewline(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "runs.log")
	cmd := exec.Command(bashBinary(t), filepath.Join("..", "..", "scripts", "run-chunked.sh"), self, runChunkedRecorderFlag)
	cmd.Env = append(os.Environ(), runChunkedRecorderEnv+"=1", "FAKE_LOG="+log, "FAKE_COUNT="+filepath.Join(dir, "count"))
	cmd.Stdin = strings.NewReader("a.go\nb.go")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	written, _ := os.ReadFile(log)
	if got, want := string(written), "RUN\na.go\nb.go\nSTDIN 0\n"; got != want {
		t.Fatalf("the recorder wrote %q, want %q", got, want)
	}
}

//gofastr:test-reads /scripts/go-test-shard.sh
func TestGoTestShardPartitionsTests(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("runs go test in a temp module")
	}
	bash := bashBinary(t)
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", "go-test-shard.sh"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeTestFile(t, dir, "go.mod", "module shard\n\ngo 1.22\n")
	writeTestFile(t, dir, "go-test-shard.sh", string(src))
	writeTestFile(t, dir, "p/p_test.go", "package p\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\n"+
		"func TestA(t *testing.T) { t.Log(\"ran TestA\") }\nfunc TestB(t *testing.T) { t.Log(\"ran TestB\") }\n"+
		"func TestC(t *testing.T) { t.Log(\"ran TestC\") }\nfunc TestD(t *testing.T) { t.Log(\"ran TestD\") }\n"+
		"func FuzzE(f *testing.F) { f.Add(1); f.Fuzz(func(t *testing.T, n int) {}) }\nfunc BenchmarkSkipped(b *testing.B) {}\n"+
		"func ExampleF() {\n\tfmt.Println(\"f\")\n\t// Output: f\n}\n")
	base := filteredEnv([]string{"GOWORK=", "GOFLAGS=", "GOFASTR_TEST_SHARD_LIST="}, "GOWORK=off", "GOFLAGS=")
	run := func(env []string, args ...string) (string, error) {
		cmd := exec.Command(bash, append([]string{"go-test-shard.sh"}, args...)...)
		cmd.Dir, cmd.Env = dir, append(base[:len(base):len(base)], env...)
		out, err := cmd.Output()
		return string(out), err
	}
	checkShardPartitions(t, run)
	checkShardExecution(t, run)
	for _, spec := range []string{"6/7", "2/2", "x/2", "1", "0/0"} {
		if got, err := run(nil, spec, "./p"); err == nil {
			t.Errorf("shard %s should fail, but exited 0 with %q", spec, got)
		}
	}
}

func listShardTests(t *testing.T, run func([]string, ...string) (string, error), spec string) []string {
	t.Helper()
	out, err := run([]string{"GOFASTR_TEST_SHARD_LIST=1"}, spec, "./p")
	if err != nil {
		t.Fatalf("shard %s: %v", spec, err)
	}
	return strings.Fields(out)
}

func checkShardPartitions(t *testing.T, run func([]string, ...string) (string, error)) {
	t.Helper()
	all := []string{"ExampleF", "FuzzE", "TestA", "TestB", "TestC", "TestD"}
	for _, n := range []int{1, 2, 3, 6} {
		var union []string
		for k := range n {
			spec := strconv.Itoa(k) + "/" + strconv.Itoa(n)
			names := listShardTests(t, run, spec)
			if len(names) == 0 {
				t.Errorf("shard %s listed nothing", spec)
			}
			union = append(union, names...)
		}
		slices.Sort(union)
		if !slices.Equal(union, all) {
			t.Errorf("shards of %d together list %v, want each of %v once", n, union, all)
		}
	}
}

func checkShardExecution(t *testing.T, run func([]string, ...string) (string, error)) {
	t.Helper()
	out, err := run(nil, "1/2", "./p", "-v", "-count=1")
	if err != nil {
		t.Fatalf("running shard 1/2: %v\n%s", err, out)
	}
	for _, name := range listShardTests(t, run, "1/2") {
		if strings.HasPrefix(name, "Test") && !strings.Contains(out, "ran "+name) {
			t.Errorf("shard 1/2 lists %s but did not run it:\n%s", name, out)
		}
	}
	for _, name := range listShardTests(t, run, "0/2") {
		if strings.Contains(out, "ran "+name) {
			t.Errorf("shard 1/2 ran %s, which belongs to shard 0/2:\n%s", name, out)
		}
	}
}

//gofastr:test-reads /scripts/go-cache-prune.sh
func TestGoCachePruneKeepsWhatARunUsed(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds a temp module on a cold cache")
	}
	bash := bashBinary(t)
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "go-cache-prune.sh"))
	if err != nil {
		t.Fatal(err)
	}
	scriptArg := filepath.ToSlash(script)
	dir, cache, marker := t.TempDir(), filepath.Join(t.TempDir(), "go-build"), filepath.Join(t.TempDir(), "marker")
	writeTestFile(t, dir, "go.mod", "module prune\n\ngo 1.22\n")
	writeTestFile(t, dir, "used/used.go", "package used\n\nfunc F() int { return 1 }\n")
	writeTestFile(t, dir, "unused/unused.go", "package unused\n\nfunc F() int { return 2 }\n")
	writeTestFile(t, dir, "tool/main.go", "package main\n\nfunc main() { println(\"ran\") }\n")
	env := filteredEnv([]string{"GOWORK=", "GOFLAGS=", "GOCACHE="}, "GOWORK=off", "GOFLAGS=", "GOCACHE="+cache, "GO_CACHE_PRUNE_MARKER="+marker)
	run := func(name string, args ...string) (string, error) {
		cmd := exec.Command(name, args...)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	must := func(name string, args ...string) string {
		t.Helper()
		out, err := run(name, args...)
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
		}
		return out
	}
	if out, err := run(bash, scriptArg, "prune", filepath.ToSlash(cache)); err == nil {
		t.Errorf("prune with no marker succeeded:\n%s", out)
	}
	must("go", "build", "./used", "./unused")
	must("go", "run", "./tool")
	if out := must("go", "build", "-v", "./used", "./unused"); out != "" {
		t.Fatalf("second build compiled again:\n%s", out)
	}
	must(bash, scriptArg, "age", filepath.ToSlash(cache))
	must("go", "build", "./used")
	must("go", "run", "./tool")
	must(bash, scriptArg, "prune", filepath.ToSlash(cache))
	if out := must("go", "build", "-v", "./used"); out != "" {
		t.Errorf("used package was pruned:\n%s", out)
	}
	if out := must("go", "run", "-x", "./tool"); linkedBinary(out) || !strings.Contains(out, "ran") {
		t.Errorf("tool binary was pruned:\n%s", out)
	}
	if out := must("go", "build", "-v", "./unused"); !strings.Contains(out, "prune/unused") {
		t.Errorf("unused package still cached: %q", out)
	}
}

func linkedBinary(out string) bool {
	return strings.Contains(out, "/link ") || (runtime.GOOS == "windows" && strings.Contains(out, `\link.exe `))
}

const shardCI = `jobs:
  browser-e2e:
    strategy:
      matrix:
        include:
          - suite: site
            pkg: examples/site$
            run: go test ./examples/site/
          - suite: chromium-ui
            pkg: (a|x(/.*)?)$
            run: |
              pkgs="./a/ ./x/..."
              run_re=$(scripts/tagged-tests.sh chromium $pkgs)
              go test -tags chromium -run "$run_re" $pkgs
`

func writeShardTree(t *testing.T, ci string) string {
	t.Helper()
	dir := t.TempDir()
	writeTestFile(t, dir, "go.mod", "module example.com/shard\n\ngo 1.26.3\n")
	writeTestFile(t, dir, ".github/workflows/ci.yml", ci)
	tagged := "//go:build chromium\n\npackage %s\n"
	writeTestFile(t, dir, "a/a_chromium_test.go", strings.Replace(tagged, "%s", "a", 1))
	writeTestFile(t, dir, "x/y/y_chromium_test.go", strings.Replace(tagged, "%s", "y", 1))
	writeTestFile(t, dir, "c/c_test.go", "//go:build !chromium\n\npackage c\n")
	writeTestFile(t, dir, "d/go.mod", "module example.com/d\n")
	writeTestFile(t, dir, "d/d_chromium_test.go", strings.Replace(tagged, "%s", "d", 1))
	return dir
}

func shardMessages(t *testing.T, dir string) []string {
	t.Helper()
	findings, err := lintChromiumShard(dir)
	if err != nil {
		t.Fatalf("lintChromiumShard: %v", err)
	}
	var msgs []string
	for _, f := range findings {
		msgs = append(msgs, f.Message)
	}
	return msgs
}

func TestChromiumShardAcceptsCoveredTree(t *testing.T) {
	t.Parallel()
	if msgs := shardMessages(t, writeShardTree(t, shardCI)); len(msgs) != 0 {
		t.Fatalf("covered tree flagged: %q", msgs)
	}
}

func TestChromiumShardFlagsUnnamedPackage(t *testing.T) {
	t.Parallel()
	dir := writeShardTree(t, shardCI)
	writeTestFile(t, dir, "b/b_test.go", "//go:build linux && chromium\n\npackage b\n")
	msgs := shardMessages(t, dir)
	if len(msgs) != 2 {
		t.Fatalf("want the run and pkg findings for b, got %q", msgs)
	}
	for _, m := range msgs {
		if !strings.HasPrefix(m, "b has chromium-tagged tests") {
			t.Errorf("unexpected finding %q", m)
		}
	}
}

func TestChromiumShardFlagsUntaggedRun(t *testing.T) {
	t.Parallel()
	ci := strings.Replace(shardCI, `run_re=$(scripts/tagged-tests.sh chromium $pkgs)`, `run_re=.`, 1)
	if msgs := shardMessages(t, writeShardTree(t, ci)); len(msgs) != 1 || !strings.Contains(msgs[0], "scripts/tagged-tests.sh") {
		t.Fatalf("want one finding about the -run pattern, got %q", msgs)
	}
}

func TestChromiumShardFlagsMissingRow(t *testing.T) {
	t.Parallel()
	ci := shardCI[:strings.Index(shardCI, "          - suite: chromium-ui")]
	if msgs := shardMessages(t, writeShardTree(t, ci)); len(msgs) != 1 || !strings.Contains(msgs[0], "no chromium-ui matrix row") {
		t.Fatalf("want one missing-row finding, got %q", msgs)
	}
}

//gofastr:test-reads /scripts/tagged-tests.sh
func TestTaggedTestsScriptListsTagOnly(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("runs go test in a temp module")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", "tagged-tests.sh"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeTestFile(t, dir, "go.mod", "module tagged\n\ngo 1.22\n")
	writeTestFile(t, dir, "tagged-tests.sh", string(src))
	writeTestFile(t, dir, "p/p_test.go", "package p\n\nimport \"testing\"\n\nfunc TestPlain(t *testing.T) {}\n")
	writeTestFile(t, dir, "p/p_demo_test.go", "//go:build demo\n\npackage p\n\nimport \"testing\"\n\nfunc TestTagged(t *testing.T) {}\n")
	writeTestFile(t, dir, "q/q_demo_test.go", "//go:build demo\n\npackage q\n\nimport \"testing\"\n\nfunc TestAlsoTagged(t *testing.T) {}\n")
	writeTestFile(t, dir, "p/p_nodemo_test.go", "//go:build !demo\n\npackage p\n\nimport \"testing\"\n\nfunc TestUntaggedOnly(t *testing.T) {}\n\nfunc TestVariant(t *testing.T) {}\n")
	writeTestFile(t, dir, "p/p_variant_demo_test.go", "//go:build demo\n\npackage p\n\nimport \"testing\"\n\nfunc TestVariant(t *testing.T) {}\n")
	writeTestFile(t, dir, "r/r_test.go", "package r\n\nimport \"testing\"\n\nfunc TestOnlyPlain(t *testing.T) {}\n")
	writeTestFile(t, dir, "r/r_co_test.go", "//go:build compileonly\n\npackage r\n\nfunc Example() {}\n")
	env := filteredEnv([]string{"GOWORK=", "GOFLAGS="}, "GOWORK=off", "GOFLAGS=")
	run := func(tag string) (string, error) {
		cmd := exec.Command("bash", "tagged-tests.sh", tag, "./...")
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	if got, err := run("demo"); err != nil {
		t.Fatalf("tagged-tests.sh demo: %v", err)
	} else if want := "^(TestAlsoTagged|TestTagged|TestVariant)$"; got != want {
		t.Errorf("pattern = %q, want %q", got, want)
	}
	for _, tag := range []string{"absent", "compileonly"} {
		if got, err := run(tag); err == nil {
			t.Errorf("tag %s adds no test, but printed %q and exited 0", tag, got)
		}
	}
}
