package initcmd

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitSkipsNestedGitInsideExistingRepo(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, root string)
	}{
		{
			name: "ancestor .git directory",
			setup: func(t *testing.T, root string) {
				if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "ancestor .git worktree file",
			setup: func(t *testing.T, root string) {
				if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: /tmp/parent/.git/worktrees/wt\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			tc.setup(t, root)
			t.Chdir(root)
			if code := runInitCode(t, "nested-app", "--template=minimal"); code != -1 {
				t.Fatalf("init exited %d", code)
			}
			if _, err := os.Lstat(filepath.Join(root, "nested-app", ".git")); !os.IsNotExist(err) {
				t.Errorf("expected no nested .git inside existing repo, got err=%v", err)
			}
		})
	}
}

func TestInitNoGitFlagSkipsGitSetup(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	if code := runInitCode(t, "plain-app", "--template=minimal", "--no-git"); code != -1 {
		t.Fatalf("init --no-git exited %d", code)
	}
	if _, err := os.Lstat(filepath.Join(root, "plain-app", ".git")); !os.IsNotExist(err) {
		t.Errorf("expected --no-git to skip .git creation, got err=%v", err)
	}
}

func TestInitReinitRejectsNoGit(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	if code := runInitCode(t, ".", "--reinit", "--no-git"); code != 2 {
		t.Fatalf("expected --reinit --no-git to exit 2, got %d", code)
	}
}

func TestInitHelpDocumentsNoGit(t *testing.T) {
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = old }()

	printInitHelp()
	_ = w.Close()
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()

	if !strings.Contains(buf.String(), "--no-git") {
		t.Errorf("printInitHelp missing --no-git:\n%s", buf.String())
	}
}

func TestInitDotInSymlinkedDirOutsideRepoInitializesGit(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(repo, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	if hasAncestorGit(link) {
		t.Fatalf("hasAncestorGit(%q) = true for symlink targeting outside repo %q", link, outside)
	}
	t.Chdir(link)
	if hasAncestorGit(".") {
		t.Fatalf("hasAncestorGit(\".\") = true inside symlink targeting outside repo")
	}
}
