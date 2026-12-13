package permission

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

// quietRepo builds a working directory with a file, a subdirectory and
// a symlink that leads out of it, and returns an Engine running there.
func quietRepo(t *testing.T) (*Engine, string) {
	t.Helper()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "sub", "a.go"), []byte("package a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, "escape")); err != nil {
		t.Fatal(err)
	}
	e := New(nil)
	e.WorkingDir = repo
	return e, repo
}

// The quiet preset's doc says Read/Glob/Ls under the repo, `cat
// <repo-file>` and `find . *`; the code auto-allowed any path, so
// Read:/proc/self/environ, ~/.ssh/id_rsa, `cat /proc/self/environ`,
// `grep -r . ~/.config/gofastr` and `find / -name creds.enc` all ran with
// no prompt. A path outside the working directory, after symlinks are
// resolved, now asks; so does one the checker cannot place.
func TestQuietModeAsksForReadsOutsideTheWorkingDir(t *testing.T) {
	e, repo := quietRepo(t)
	home, _ := os.UserHomeDir()
	sess := ids.NewSessionID()
	for _, c := range []struct{ tool, argv string }{
		{"Read", "Read:/proc/self/environ"},
		{"Read", "Read:~/.ssh/id_rsa"},
		{"Read", "Read:" + filepath.Join(home, ".ssh", "id_rsa")},
		{"Read", "Read:../outside.txt"},
		{"Read", "Read:sub/../../outside.txt"},
		{"Read", "Read:escape/secret"},
		{"Read", "Read"},
		{"Ls", "Ls:/"},
		{"Ls", "Ls:escape"},
		{"Glob", "Glob:*.go --root /etc"},
		{"Glob", "Glob:/etc/*"},
		{"Glob", "Glob:../**/*.go"},
		{"Glob", "Glob:* --root escape"},
		{"Grep", "Grep:TODO --path ~/.ssh"},
		{"Grep", "Grep:TODO --path /etc"},
		{"Grep", "Grep:TODO --glob ../*"},
		{"Bash", "cat /proc/self/environ"},
		{"Bash", "grep -r . ~/.config/gofastr"},
		{"Bash", "find / -name creds.enc"},
		{"Bash", "cat ../x"},
		{"Bash", "head -n 3 /etc/passwd"},
		{"Bash", "tail escape/secret"},
		{"Bash", "ls /"},
		{"Bash", "rg foo /etc"},
		{"Bash", "wc -l /etc/passwd"},
		{"Bash", "grep -f/etc/shadow x"},
		{"Bash", "grep --file=/etc/shadow x"},
		{"Bash", "cat esc*/secret"},
		{"Bash", "cat " + filepath.Join(home, ".ssh", "id_rsa")},
	} {
		if got := e.Evaluate(sess, c.tool, c.argv, c.tool == "Bash"); got != DecisionAsk {
			t.Errorf("SECURITY: quiet mode %s %q → %s, want ask (outside %s)", c.tool, c.argv, got, repo)
		}
	}
}

// The reads quiet mode exists for still pass without a prompt.
func TestQuietModeAllowsReadsInsideTheWorkingDir(t *testing.T) {
	e, repo := quietRepo(t)
	sess := ids.NewSessionID()
	for _, c := range []struct{ tool, argv string }{
		{"Read", "Read:go.mod"},
		{"Read", "Read:./sub/a.go"},
		{"Read", "Read:" + filepath.Join(repo, "go.mod")},
		{"Read", "Read:sub/missing.go"},
		{"Ls", "Ls"},
		{"Ls", "Ls:."},
		{"Ls", "Ls:sub"},
		{"Glob", "Glob:**/*.go"},
		{"Glob", "Glob:*.go --root sub"},
		{"Grep", "Grep:TODO"},
		{"Grep", "Grep:'two words' --path sub --glob *.go"},
		{"Bash", "cat go.mod"},
		{"Bash", "head -n 5 go.mod"},
		{"Bash", "grep -R foo ."},
		{"Bash", "find . -name *.go"},
		{"Bash", "find . -type f -name '*_test.go'"},
		{"Bash", "ls -la"},
		{"Bash", "ls sub"},
		{"Bash", "rg -n TODO ./sub"},
		{"Bash", "wc -l go.mod"},
		{"Bash", "cat sub/*.go"},
		{"Bash", "git status"},
		{"Bash", "pwd"},
	} {
		if got := e.Evaluate(sess, c.tool, c.argv, c.tool == "Bash"); got != DecisionAllow {
			t.Errorf("quiet mode %s %q → %s, want allow (inside %s)", c.tool, c.argv, got, repo)
		}
	}
}

// TestQuietModeBlocksSearchQuoteAndPaths pins that Grep/Glob quote '"' and '\'
// so tool arguments cannot swallow --path/--root flags, and pathInside rejects
// root-relative and volume-relative paths on every OS.
func TestQuietModeBlocksSearchQuoteAndPaths(t *testing.T) {
	e, _ := quietRepo(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("topsecret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sess := ids.NewSessionID()

	goodArgs, _ := json.Marshal(map[string]string{"pattern": "TODO", "path": "sub", "glob": "*.go"})
	if got := e.Evaluate(sess, "Grep", ArgvSummary("Grep", goodArgs), false); got != DecisionAllow {
		t.Fatalf("happy Grep = %s, want allow", got)
	}

	smuggleArgs, _ := json.Marshal(map[string]string{"pattern": `a"|.*`, "path": outside, "glob": `*[!"]`})
	if argv := ArgvSummary("Grep", smuggleArgs); e.Evaluate(sess, "Grep", argv, false) != DecisionAsk {
		t.Errorf("Grep double-quote smuggling (%q) allowed, want ask", argv)
	}

	for _, tc := range []struct {
		tool string
		args map[string]string
	}{
		{"Grep", map[string]string{"pattern": "TODO", "path": `..\outside`}},
		{"Glob", map[string]string{"pattern": "*.go", "root": `..\outside`}},
	} {
		raw, _ := json.Marshal(tc.args)
		if s := ArgvSummary(tc.tool, raw); e.Evaluate(sess, tc.tool, s, false) != DecisionAsk {
			t.Errorf("%s backslash traversal (%q) allowed, want ask", tc.tool, s)
		}
	}

	for _, tc := range []struct{ name, tool, argv string }{
		{"root-relative slash", "Read", "Read:/etc/passwd"},
		{"root-relative backslash", "Read", `Read:\Windows\win.ini`},
		{"drive-relative uppercase", "Read", `Read:C:secret.txt`},
		{"drive-relative lowercase", "Read", `Read:c:secret.txt`},
		{"root-relative Ls", "Ls", "Ls:/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := e.Evaluate(sess, tc.tool, tc.argv, false); got != DecisionAsk {
				t.Errorf("%s %q = %s, want ask", tc.tool, tc.argv, got)
			}
		})
	}
}

// TestDenyRuleBlocksPathAliasesAndSymlink pins that a literal DecisionDeny rule
// on a file tool cannot be bypassed by ./, sub/.., an absolute spelling, or an
// in-repo symlink pointing to the denied file.
func TestDenyRuleBlocksPathAliasesAndSymlink(t *testing.T) {
	e, repo := quietRepo(t)
	secret := filepath.Join(repo, "secret.txt")
	if err := os.WriteFile(secret, []byte("sensitive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(repo, "alias.txt")); err != nil {
		t.Fatalf("symlink alias: %v", err)
	}
	sess := ids.NewSessionID()
	e.AddSessionRule(sess, Rule{Tool: "Read", ArgvGlob: "Read:secret.txt", Action: DecisionDeny})
	e.AddSessionRule(sess, Rule{Tool: "Write", ArgvGlob: "Write:secret.txt", Action: DecisionDeny})

	if got := e.Evaluate(sess, "Read", "Read:go.mod", false); got != DecisionAllow {
		t.Fatalf("happy Read:go.mod = %s, want allow", got)
	}

	for _, tc := range []struct{ tool, argv string }{
		{"Read", "Read:./secret.txt"},
		{"Read", "Read:sub/../secret.txt"},
		{"Read", "Read:" + secret},
		{"Read", "Read:alias.txt"},
		{"Write", "Write:./secret.txt"},
		{"Write", "Write:alias.txt"},
	} {
		if got := e.Evaluate(sess, tc.tool, tc.argv, tc.tool == "Write"); got != DecisionDeny {
			t.Errorf("deny rule bypassed by %s %q: got %s, want deny", tc.tool, tc.argv, got)
		}
	}
}
