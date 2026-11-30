//go:build unix

package main

import (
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
}

func TestRunAsRefusesRoot(t *testing.T) {
	_, work := nobodyWork(t)
	if _, _, err := lookupRunAs("root", work); err == nil {
		t.Fatal("lookupRunAs(root) succeeded; cells as root are what the flag exists to avoid")
	}
}

func TestACellRunsItsAgentAndGraderAsTheAccount(t *testing.T) {
	u, work := nobodyWork(t)
	t.Setenv("WANT_UID", u.Uid)
	cfg, stub := stubCell(t, `id -u > agent-uid`)
	test := "package a\n\nimport (\n\t\"os\"\n\t\"strconv\"\n\t\"testing\"\n)\n\nfunc TestA(t *testing.T) {\n\tif strconv.Itoa(os.Getuid()) != os.Getenv(\"WANT_UID\") {\n\t\tt.Fatalf(\"graded as uid %d\", os.Getuid())\n\t}\n}\n"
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
}
