//gofastr:test-reads /.githooks/pre-commit /.githooks/pre-push /scripts/session-links.sh

package hookenv

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func readHook(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile("../../.githooks/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// The hooks leave the slow checks to CI, and a commit waits for none of
// the checks a push runs.
func TestHooksRunNoSuite(t *testing.T) {
	const suites = `\bgo\b.*\btest\b|test-all\.sh|coverage-floors\.sh|govulncheck|\bmod verify\b|\bmake\b`
	for name, slow := range map[string]*regexp.Regexp{
		"pre-commit": regexp.MustCompile(suites + `|\bvet\b|vettool|cmd/affected|cmd/gofastr|gofastr verify`),
		"pre-push":   regexp.MustCompile(suites),
	} {
		for i, line := range strings.Split(readHook(t, name), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			if m := slow.FindString(line); m != "" {
				t.Errorf(".githooks/%s:%d runs %q, which tools.hookenv/slow-checks-belong-to-ci leaves out", name, i+1, m)
			}
		}
	}
}

// repo is a git repository with one commit and copies of the hooks.
type repo struct {
	t   *testing.T
	dir string
	env []string
}

func newRepo(t *testing.T) repo {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the hooks are POSIX shell scripts")
	}
	for _, tool := range []string{"sh", "git", "file"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	r := repo{t: t, dir: t.TempDir()}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			r.env = append(r.env, kv)
		}
	}
	r.env = append(r.env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
	for _, f := range []string{".githooks/pre-commit", ".githooks/pre-push", "scripts/session-links.sh", "internal/hookenv/strip-git-path.sh"} {
		body, err := os.ReadFile("../../" + f)
		if err != nil {
			t.Fatal(err)
		}
		r.write(f, string(body))
	}
	r.git("init", "-q", "-b", "main")
	r.git("add", ".")
	r.git("commit", "-q", "-m", "fix: base")
	return r
}

func (r repo) write(name, body string) {
	r.t.Helper()
	path := filepath.Join(r.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		r.t.Fatal(err)
	}
}

func (r repo) run(stdin string, args ...string) (string, error) {
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdin = r.dir, r.env, strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r repo) git(args ...string) string {
	r.t.Helper()
	out, err := r.run("", append([]string{"git"}, args...)...)
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(out)
}

// scanScript is the pre-commit hook without its build, format and complexity
// steps, which need the whole repository, and with a go that always passes.
func scanScript(t *testing.T) string {
	t.Helper()
	hook := readHook(t, "pre-commit")
	start, end := strings.Index(hook, "commit_index="), strings.Index(hook, "# ---- 1.")
	scan := strings.Index(hook, "# ---- 2c.")
	if start < 0 || end < start || scan < end {
		t.Fatal("pre-commit lost its commit_index=, step 1 or step 2c marker")
	}
	return "set -e\ngo() { :; }\npass() { :; }\nfail() { echo \"$1\"; }\n" + hook[start:end] + hook[scan:]
}

// The secret scan reads every staged text file, whatever its name or type.
func TestSecretScanReadsEveryStagedFile(t *testing.T) {
	script := scanScript(t)
	secret := "ghp_" + strings.Repeat("a1", 18) + "\n"
	for name, tc := range map[string]struct {
		file, body, want string
		setup            func(repo)
	}{
		"plain":           {file: "a.txt", body: secret, want: "a.txt:1"},
		"space in name":   {file: "local config.txt", body: secret, want: "local config.txt:1"},
		"glob in name":    {file: "a[b]*.txt", body: secret, want: "a[b]*.txt:1"},
		"non-ASCII name":  {file: "clé.txt", body: secret, want: "clé.txt:1"},
		"JSON":            {file: "a.json", body: "{\"t\": \"" + strings.TrimSpace(secret) + "\"}\n", want: "a.json:1"},
		"credential file": {file: "my key.pem", body: "x\n", want: "Sensitive file in commit: my key.pem"},
		"clean":           {file: "b c.txt", body: "hello\n"},
		"renamed": {file: "new.txt", body: strings.Repeat("same line\n", 40) + secret, want: "new.txt:41", setup: func(r repo) {
			r.write("old.txt", strings.Repeat("same line\n", 40))
			r.git("add", "old.txt")
			r.git("commit", "-q", "-m", "fix: old")
			r.git("rm", "-q", "old.txt")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			if tc.setup != nil {
				tc.setup(r)
			}
			r.write(tc.file, tc.body)
			r.git("add", "--", ":(literal)"+tc.file)
			out, err := r.run("", "sh", "-c", script)
			if refused := err != nil; refused != (tc.want != "") || !strings.Contains(out, tc.want) {
				t.Fatalf("err %v, want a refusal naming %q, or none when that is empty\n%s", err, tc.want, out)
			}
		})
	}
}

// A push of the checked-out commit waits for vet, the repo analyzers and
// the contracts, and any one of them failing stops it.
func TestPushRunsTheQuickChecks(t *testing.T) {
	r := newRepo(t)
	r.git("init", "-q", "--bare", "remote")
	r.git("remote", "add", "origin", "remote")
	// The stub go fails the one call whose arguments hold $FAIL_ON.
	r.write("bin/go", "#!/bin/sh\necho \"go $*\" >>\"$GO_LOG\"\ncase \" $* \" in *\"$FAIL_ON\"*) echo \"broke: $*\"; exit 1;; esac\n")
	log := filepath.Join(r.dir, "go.log")
	r.env = append(r.env, "GO_LOG="+log, "PATH="+filepath.Join(r.dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	const zero = "0000000000000000000000000000000000000000"
	push := func(failOn, sha string) (string, string, error) {
		_ = os.Remove(log)
		r.env = append(r.env, "FAIL_ON="+failOn)
		out, err := r.run("refs/heads/x "+sha+" refs/heads/x "+zero+"\n", "sh", ".githooks/pre-push", "origin", "remote")
		calls, _ := os.ReadFile(log)
		return out, string(calls), err
	}
	first := r.git("rev-parse", "HEAD")
	r.git("commit", "-q", "--allow-empty", "-m", "fix: next")
	head := r.git("rev-parse", "HEAD")

	out, calls, err := push("nothing", head)
	if err != nil {
		t.Fatalf("a clean push is refused: %v\n%s", err, out)
	}
	for _, want := range []string{"-direct -- go vet\n", "-direct -- go vet -vettool=", "verify --no-vet --strict --changed="} {
		if !strings.Contains(calls, want) {
			t.Errorf("the push never ran %q:\n%s", want, calls)
		}
	}
	for _, failOn := range []string{"-- go vet ", "-- go vet -vettool=", "./cmd/vettool", " verify "} {
		if out, _, err := push(failOn, head); err == nil || !strings.Contains(out, "broke: ") {
			t.Errorf("%q failing: err %v, want a refusal with its output\n%s", failOn, err, out)
		}
	}
	// The tree on disk is not what these push, so there is nothing to check.
	for _, sha := range []string{first, zero} {
		if out, calls, err := push("nothing", sha); err != nil || calls != "" {
			t.Errorf("push of %s: err %v, ran %q\n%s", sha, err, calls, out)
		}
	}
}

func fakeGit(t *testing.T, dir, execPath string) {
	t.Helper()
	script := "#!/bin/sh\n[ \"$1\" = --exec-path ] && echo '" + execPath + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

func source(t *testing.T, path, tail string) string {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	script, err := os.ReadFile("strip-git-path.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(sh, "-c", string(script)+"\n"+tail)
	cmd.Env = []string{"PATH=" + path}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sh: %v\n%s", err, out)
	}
	return string(out)
}

func pathAfter(t *testing.T, path string) string {
	t.Helper()
	return source(t, path, `printf %s "$PATH"`)
}

func TestStripGitPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the hooks run under sh")
	}
	execDir := t.TempDir()
	binDir := t.TempDir()
	empty := t.TempDir()
	fakeGit(t, binDir, execDir)

	t.Run("drops the libexec prefix", func(t *testing.T) {
		if got, want := pathAfter(t, execDir+":"+binDir), binDir; got != want {
			t.Fatalf("PATH = %q, want %q", got, want)
		}
	})
	t.Run("keeps it when git lives only there", func(t *testing.T) {
		fakeGit(t, execDir, execDir)
		t.Cleanup(func() { os.Remove(filepath.Join(execDir, "git")) })
		path := execDir + ":" + empty
		if got := pathAfter(t, path); got != path {
			t.Fatalf("PATH = %q, want it unchanged %q", got, path)
		}
	})
	t.Run("leaves a later libexec entry alone", func(t *testing.T) {
		path := binDir + ":" + execDir
		if got := pathAfter(t, path); got != path {
			t.Fatalf("PATH = %q, want it unchanged %q", got, path)
		}
	})
	t.Run("leaves no variable behind", func(t *testing.T) {
		if got := source(t, execDir+":"+binDir, `printf %s "${stripped-unset}"`); got != "unset" {
			t.Fatalf("stripped = %q after sourcing, want it unset", got)
		}
	})
}

func TestPreCommitBuildSkipsVCSStamp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the hooks run under sh")
	}
	const hook = "../../.githooks/pre-commit"
	body, err := os.ReadFile(hook)
	if err != nil {
		t.Fatal(err)
	}
	const probe = "go() { echo \"$*\"; exit 0; }\n"
	out, err := exec.Command("sh", "-c", probe+string(body), hook).CombinedOutput()
	if err != nil {
		t.Fatalf("pre-commit: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "build -buildvcs=false ./..." {
		t.Fatalf("pre-commit ran go %s, want the full build without VCS stamping", got)
	}
}
