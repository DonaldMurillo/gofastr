//go:build unix

package main

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// nobodyWork is a -work the nobody account can enter, or a skip: the
// test needs root, the account, and a world-enterable parent.
func nobodyWork(t *testing.T) (*user.User, string) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("starting a process as another account needs root")
	}
	u, err := user.Lookup("nobody")
	if err != nil {
		t.Skip("no nobody account")
	}
	parent := "/var/tmp"
	if info, err := os.Stat(parent); err != nil || info.Mode().Perm()&0o001 == 0 {
		t.Skip("no world-enterable /var/tmp")
	}
	work, err := os.MkdirTemp(parent, "as-user-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(work) })
	// lookupRunAs returns -work with its symlinks resolved.
	if work, err = filepath.EvalSymlinks(work); err != nil {
		t.Fatal(err)
	}
	// lookupRunAs leaves an existing -work's mode alone, so open it here.
	if err := os.Chmod(work, 0o711); err != nil {
		t.Fatal(err)
	}
	return u, work
}

func TestRunAsStartsCellsAsTheAccount(t *testing.T) {
	u, work := nobodyWork(t)
	r, got, err := lookupRunAs("nobody", work)
	if err != nil {
		t.Fatal(err)
	}
	if got != work {
		t.Fatalf("work = %s, want %s", got, work)
	}
	cell := filepath.Join(work, "cell")
	if err := os.MkdirAll(filepath.Join(cell, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cell, "sub", "grader_test.go"), []byte("package x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.own(cell); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", `id -u; printf '%s\n' "$HOME"; cat sub/grader_test.go`)
	cmd.Dir = cell
	r.apply(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("command as nobody: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 3 || lines[0] != u.Uid || lines[1] != u.HomeDir || lines[2] != "package x" {
		t.Fatalf("as nobody printed %q, want uid %s, HOME %s and the root-written file", out, u.Uid, u.HomeDir)
	}
	info, err := os.Stat(filepath.Join(cell, "sub", "grader_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if uid := info.Sys().(*syscall.Stat_t).Uid; strconv.Itoa(int(uid)) != u.Uid {
		t.Fatalf("grader file owner = %d, want %s", uid, u.Uid)
	}
}

func TestRunAsRefusesAWorkTheAccountCannotEnter(t *testing.T) {
	_, work := nobodyWork(t)
	closed := filepath.Join(work, "closed")
	if err := os.Mkdir(closed, 0o700); err != nil {
		t.Fatal(err)
	}
	_, _, err := lookupRunAs("nobody", filepath.Join(closed, "work"))
	if err == nil || !strings.Contains(err.Error(), "cannot enter "+closed) {
		t.Fatalf("lookupRunAs under a 0700 directory = %v, want a refusal naming %s", err, closed)
	}
	if _, err := os.Lstat(filepath.Join(closed, "work")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a refused -work the eval made is still there: %v", err)
	}
}

func TestRunAsMakesNoParentsOfWork(t *testing.T) {
	_, work := nobodyWork(t)
	missing := filepath.Join(work, "missing")
	if _, _, err := lookupRunAs("nobody", filepath.Join(missing, "work")); err == nil {
		t.Fatal("lookupRunAs accepted a -work whose parent does not exist")
	}
	if _, err := os.Lstat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("lookupRunAs left %s behind: %v", missing, err)
	}
}

func TestRunAsChecksTheDirectoriesAWorkSymlinkLeadsThrough(t *testing.T) {
	_, work := nobodyWork(t)
	closed := filepath.Join(work, "closed")
	target := filepath.Join(closed, "target")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o711); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(work, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := lookupRunAs("nobody", link); err == nil || !strings.Contains(err.Error(), "cannot enter "+closed) {
		t.Fatalf("lookupRunAs on a symlink into a 0700 directory = %v, want a refusal naming %s", err, closed)
	}
}

func TestRunAsRefusesAnEvalNotRunAsRoot(t *testing.T) {
	saved := geteuid
	geteuid = func() int { return 1000 }
	t.Cleanup(func() { geteuid = saved })
	if _, _, err := lookupRunAs("nobody", t.TempDir()); err == nil || !strings.Contains(err.Error(), "the eval must run as root") {
		t.Fatalf("lookupRunAs as uid 1000 = %v, want the root requirement", err)
	}
}

func TestRunAsRefusesRoot(t *testing.T) {
	_, work := nobodyWork(t)
	if _, _, err := lookupRunAs("root", work); err == nil {
		t.Fatal("lookupRunAs(root) succeeded; cells as root are what the flag exists to avoid")
	}
}

func TestACellRunsItsAgentAndGraderAsTheAccount(t *testing.T) {
	u, work := nobodyWork(t)
	// The agent also points the cell's git at a hook: every git the eval
	// then runs in the cell must start it as the account, never as root.
	cfg, stub := stubCell(t, `id -u > agent-uid
printf '#!/bin/sh\nid -u >> "%s/.git/git-uids"\n' "$PWD" > .git/mon.sh
chmod 755 .git/mon.sh
git config core.fsmonitor "$PWD/.git/mon.sh"`)
	// The uid is in the source: the account's environment carries only
	// allowlisted variables, so a WANT_UID set here would not reach it.
	test := "package a\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestA(t *testing.T) {\n\tif os.Getuid() != " + u.Uid + " {\n\t\tt.Fatalf(\"graded as uid %d\", os.Getuid())\n\t}\n}\n"
	if err := os.WriteFile(filepath.Join(cfg.repo, "a", "a_test.go"), []byte(test), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "uid"}} {
		if _, err := gitOutput(cfg.repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0"} {
		t.Setenv(k, os.Getenv(k))
	}
	os.Unsetenv("GIT_CONFIG_COUNT")
	r, w, err := lookupRunAs("nobody", work)
	if err != nil {
		t.Fatal(err)
	}
	caches := filepath.Join(w, "caches")
	if err := os.MkdirAll(caches, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.own(caches); err != nil {
		t.Fatal(err)
	}
	for i, kv := range r.env {
		switch k, _, _ := strings.Cut(kv, "="); k {
		case "GOCACHE", "GOPATH":
			r.env[i] = k + "=" + filepath.Join(caches, k)
		}
	}
	cli := filepath.Join(w, "cli")
	src, err := os.ReadFile(cfg.claude)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cli, src, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.as, cfg.work, cfg.keep, cfg.claude = r, w, true, cli
	c := &cell{Task: stub.ID, Condition: conditionRegistry, Run: 1, task: stub}
	runCell(cfg, c)
	if c.Outcome != outcomeHeld {
		t.Fatalf("outcome %s, note %q: the grader's go test did not pass as nobody", c.Outcome, c.Note)
	}
	got, err := os.ReadFile(filepath.Join(w, "stub-registry-1", "agent-uid"))
	if err != nil || strings.TrimSpace(string(got)) != u.Uid {
		t.Fatalf("agent ran as uid %q (%v), want %s", got, err, u.Uid)
	}
	uids, err := os.ReadFile(filepath.Join(w, "stub-registry-1", ".git", "git-uids"))
	if err != nil {
		t.Fatalf("the cell's fsmonitor hook never ran, so this test checks nothing: %v", err)
	}
	for _, uid := range strings.Fields(string(uids)) {
		if uid != u.Uid {
			t.Fatalf("the eval ran git in the cell as uid %s, want %s: a cell's git config runs as whoever runs git there", uid, u.Uid)
		}
	}
	if v := os.Getenv("GIT_CONFIG_COUNT"); v != "" {
		t.Fatalf("lookupRunAs set GIT_CONFIG_COUNT=%s: the eval's own git must not trust repositories another account owns", v)
	}
}

func TestRunAsLeavesAnExistingWorkAlone(t *testing.T) {
	_, work := nobodyWork(t)
	shared := filepath.Join(work, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if _, _, err := lookupRunAs("nobody", shared); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(shared)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode() & (os.ModePerm | os.ModeSticky); got != 0o777|os.ModeSticky {
		t.Fatalf("an existing -work went from 1777 to %v: lookupRunAs changed a directory it did not make", got)
	}
	closed := filepath.Join(work, "closed")
	if err := os.Mkdir(closed, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := lookupRunAs("nobody", closed); err == nil || !strings.Contains(err.Error(), "cannot enter "+closed) {
		t.Fatalf("lookupRunAs on an existing 0700 -work = %v, want a refusal naming it", err)
	}
}

func TestOwnStaysInsideTheCell(t *testing.T) {
	u, work := nobodyWork(t)
	r, _, err := lookupRunAs("nobody", work)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(work, "outside")
	cell := filepath.Join(work, "cell")
	for _, d := range []string{outside, cell} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(outside, "secret")
	if err := os.WriteFile(secret, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(cell, "link")); err != nil {
		t.Fatal(err)
	}
	if err := r.own(cell); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{outside, secret} {
		info, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if uid := strconv.Itoa(int(info.Sys().(*syscall.Stat_t).Uid)); uid == u.Uid {
			t.Fatalf("own(cell) handed %s, outside the cell, to %s", p, u.Username)
		}
	}
}

func TestRunAsRefusesATmpDirSomeoneElseOwns(t *testing.T) {
	_, work := nobodyWork(t)
	shared := filepath.Join(work, "shared")
	if err := os.Mkdir(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(work, "elsewhere")
	if err := os.Mkdir(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(shared, "tmp-nobody")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := lookupRunAs("nobody", shared); err == nil {
		t.Fatal("lookupRunAs accepted a tmp-nobody that is a symlink planted in a shared -work")
	}
	if err := os.Remove(filepath.Join(shared, "tmp-nobody")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(shared, "tmp-nobody"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(filepath.Join(shared, "tmp-nobody"), 1, 1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := lookupRunAs("nobody", shared); err == nil {
		t.Fatal("lookupRunAs accepted a tmp-nobody owned by another account")
	}
}

func TestLookPathSkipsRelativePathEntries(t *testing.T) {
	cwd, abs := t.TempDir(), t.TempDir()
	for _, dir := range []string{filepath.Join(cwd, "bin"), abs} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "tool"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(cwd)
	// A relative entry names a directory under the cell the command runs
	// in, not under the eval's own working directory.
	r := &runAs{name: "eval", env: []string{"PATH=bin:" + abs}}
	if got, err := r.lookPath("tool"); err != nil || got != filepath.Join(abs, "tool") {
		t.Fatalf("lookPath(tool) = %q, %v; want %s", got, err, filepath.Join(abs, "tool"))
	}
}

func TestRunAsChecksGitAndGoBeforeAnyCell(t *testing.T) {
	_, work := nobodyWork(t)
	for _, missing := range []string{"git", "go"} {
		bin, err := os.MkdirTemp(work, "bin-")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, prog := range []string{"git", "go"} {
			if prog == missing {
				continue
			}
			if err := os.WriteFile(filepath.Join(bin, prog), []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", bin)
		made := filepath.Join(work, "made-"+missing)
		if _, _, err := lookupRunAs("nobody", made); err == nil || !strings.Contains(err.Error(), missing+" is not on its PATH") {
			t.Fatalf("lookupRunAs with no %s on the account's PATH = %v, want a refusal naming it", missing, err)
		}
		if _, err := os.Lstat(made); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("lookupRunAs left the -work it made, %s, behind: %v", made, err)
		}
	}
}

func TestAFailedProgramCheckLeavesAnExistingWorkAlone(t *testing.T) {
	_, work := nobodyWork(t)
	empty := filepath.Join(work, "empty")
	full := filepath.Join(work, "full")
	link := filepath.Join(work, "link")
	for _, dir := range []string{empty, full} {
		if err := os.Mkdir(dir, 0o711); err != nil {
			t.Fatal(err)
		}
	}
	kept := filepath.Join(full, "kept")
	if err := os.WriteFile(kept, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(full, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	for _, given := range []string{empty, full, link} {
		if _, _, err := lookupRunAs("nobody", given); err == nil || !strings.Contains(err.Error(), "git is not on its PATH") {
			t.Fatalf("lookupRunAs(%s) with no git on the account's PATH = %v, want a refusal naming git", given, err)
		}
	}
	for _, p := range []string{empty, kept, link} {
		if _, err := os.Lstat(p); err != nil {
			t.Fatalf("a refused -work lost %s, which the eval did not make: %v", p, err)
		}
	}
}

func TestLookPathSkipsFilesOnlyTheOwnerCanRun(t *testing.T) {
	private, public := t.TempDir(), t.TempDir()
	for dir, mode := range map[string]os.FileMode{private: 0o700, public: 0o755} {
		p := filepath.Join(dir, "tool")
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	r := &runAs{name: "eval", env: []string{"PATH=" + private + ":" + public}}
	if got, err := r.lookPath("tool"); err != nil || got != filepath.Join(public, "tool") {
		t.Fatalf("lookPath(tool) = %q, %v; want %s, the copy everyone can run", got, err, filepath.Join(public, "tool"))
	}
	r.env = []string{"PATH=" + private}
	if got, err := r.lookPath("tool"); err == nil {
		t.Fatalf("lookPath(tool) = %q with only a 0700 copy on PATH, want an error", got)
	}
}

func TestAVerifierWithoutAsUserIsBuiltInOut(t *testing.T) {
	repo, work, out := t.TempDir(), t.TempDir(), t.TempDir()
	for name, body := range map[string]string{
		"go.mod":  "module example.test/v\n\ngo 1.24\n",
		"main.go": "package main\n\nfunc main() {}\n",
	} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	verify, cleanup, err := buildVerifier(config{repo: repo, work: work, out: out}, ".")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(out, "gofastr"); verify != want {
		t.Fatalf("buildVerifier without -as-user = %s, want %s", verify, want)
	}
	cleanup()
	if entries, err := os.ReadDir(work); err != nil || len(entries) != 0 {
		t.Fatalf("-work holds %d entries after a run without -as-user (%v), want none", len(entries), err)
	}
	if _, err := os.Stat(verify); err != nil {
		t.Fatalf("cleanup removed the verifier in -out: %v", err)
	}
}

func TestEachRunBuildsAVerifierTheAccountCanRun(t *testing.T) {
	repo := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":  "module example.test/v\n\ngo 1.24\n",
		"main.go": "package main\n\nfunc main() {}\n",
	} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	work := t.TempDir()
	// A directory where an earlier layout put the verifier.
	if err := os.Mkdir(filepath.Join(work, "gofastr"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	cfg := config{repo: repo, work: work, out: t.TempDir(), as: &runAs{name: "eval"}}
	var built []string
	for range 2 {
		verify, cleanup, err := buildVerifier(cfg, ".")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		for p, want := range map[string]os.FileMode{verify: 0o755, filepath.Dir(verify): 0o711 | os.ModeDir} {
			info, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode() != want {
				t.Fatalf("%s has mode %v, want %v: the account cannot run the verifier", p, info.Mode(), want)
			}
		}
		built = append(built, verify)
	}
	if built[0] == built[1] {
		t.Fatalf("two runs sharing -work build the verifier at one path, %s", built[0])
	}
	_, cleanup, err := buildVerifier(cfg, ".")
	if err != nil {
		t.Fatal(err)
	}
	cleanup()
	entries, err := os.ReadDir(work)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("-work holds %d entries after a run removed its verifier, want 3 (gofastr and two live verifiers)", len(entries))
	}
}
