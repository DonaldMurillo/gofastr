//go:build unix

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// runAs is the local account the agent and the graders' go test runs use
// under -as-user.
type runAs struct {
	name     string
	uid, gid uint32
	env      []string
}

// geteuid is os.Geteuid; tests replace it to run the check as another user.
var geteuid = os.Geteuid

// lookupRunAs checks the account and the -work directory it must reach,
// and returns the work directory, made in the account's home when empty.
func lookupRunAs(name, work string) (*runAs, string, error) {
	if geteuid() != 0 {
		return nil, "", fmt.Errorf("-as-user %s: the eval must run as root to start cells as another user", name)
	}
	u, err := user.Lookup(name)
	if err != nil {
		return nil, "", fmt.Errorf("-as-user: %w", err)
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return nil, "", fmt.Errorf("-as-user %s: uid %q: %w", name, u.Uid, err)
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return nil, "", fmt.Errorf("-as-user %s: gid %q: %w", name, u.Gid, err)
	}
	if uid == 0 {
		return nil, "", fmt.Errorf("-as-user %s is root; name an account without root's permissions", name)
	}
	r := &runAs{name: name, uid: uint32(uid), gid: uint32(gid)}
	// made is true when the eval makes -work, and only then may it open
	// the directory's mode: an existing -work such as /tmp keeps its own.
	made := false
	if work == "" {
		if work, err = os.MkdirTemp(u.HomeDir, "primitives-eval-"); err != nil {
			return nil, "", err
		}
		made = true
	} else if _, err := os.Stat(work); errors.Is(err, fs.ErrNotExist) {
		// Only the last element is made: parents made as root would be
		// 0700, refused below and left behind.
		if err := os.Mkdir(work, 0o700); err != nil {
			return nil, "", fmt.Errorf("-as-user: make -work %s in an existing directory: %w", work, err)
		}
		made = true
	} else if err != nil {
		return nil, "", err
	}
	// reaches walks the directories the account will actually pass
	// through, not those a symlink in -work names.
	given := work
	if work, err = filepath.Abs(work); err == nil {
		work, err = filepath.EvalSymlinks(work)
	}
	if err == nil {
		err = r.reaches(work, !made)
	}
	if err != nil {
		if made {
			os.Remove(given)
		}
		return nil, "", err
	}
	tmp := filepath.Join(work, "tmp-"+name)
	// fail undoes what this call made, and only that: until it returns, a
	// -work it made holds nothing but tmp-<name>, and os.Remove never
	// empties a directory with content in it.
	fail := func(err error) (*runAs, string, error) {
		if made {
			os.Remove(tmp)
			os.Remove(work)
		}
		return nil, "", err
	}
	if made {
		if err := os.Chmod(work, 0o711); err != nil {
			return fail(err)
		}
	}
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return fail(err)
	}
	// In a shared -work such as /tmp, tmp-<name> may already be there: a
	// symlink or a directory another account owns is refused, not adopted.
	info, err := os.Lstat(tmp)
	if err != nil {
		return fail(err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || (st.Uid != 0 && st.Uid != r.uid) {
		return fail(fmt.Errorf("-as-user %s: %s is not a directory owned by root or %s; remove it or pass another -work", name, tmp, name))
	}
	if err := os.Lchown(tmp, int(r.uid), int(r.gid)); err != nil {
		return fail(err)
	}
	invoker, _ := os.UserHomeDir()
	r.env = userEnv(os.Environ(), invoker, u.HomeDir, name, tmp)
	// Checked now, not by the first cell after its agent has spent its budget.
	for _, prog := range []string{"git", "go"} {
		if _, err := r.lookPath(prog); err != nil {
			return fail(err)
		}
	}
	return r, work, nil
}

// reaches checks that the account can enter every directory above work,
// and work itself when self is true.
func (r *runAs) reaches(work string, self bool) error {
	for dir := work; ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("-as-user: cannot read the owner of %s", dir)
		}
		mode := info.Mode().Perm()
		var enter bool
		switch {
		case st.Uid == r.uid:
			enter = mode&0o100 != 0
		case st.Gid == r.gid:
			enter = mode&0o010 != 0
		default:
			enter = mode&0o001 != 0
		}
		if !enter && (self || dir != work) {
			return fmt.Errorf("-as-user %s cannot enter %s, which holds -work %s; pass a -work it can reach", r.name, dir, work)
		}
		if parent := filepath.Dir(dir); parent == dir {
			return nil
		}
	}
}

// own hands the cell tree to the account, so files root wrote (the cell
// itself, grader files, restored tests) are readable by its go test. It
// walks through an os.Root: a process the agent left running could swap
// a directory for a symlink mid-walk, and root must not follow it out.
func (r *runAs) own(dir string) error {
	if r == nil {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return root.Lchown(path, int(r.uid), int(r.gid))
	})
}

// apply starts cmd as the account, with its environment, and finds a bare
// program name on the account's PATH: the eval's own PATH can name a Go
// toolchain inside root's module cache. A relative PATH entry is skipped:
// it would be read here against the eval's directory, but run against
// the cell's.
func (r *runAs) apply(cmd *exec.Cmd) {
	if r == nil {
		return
	}
	cmd.Env = r.env
	if name := cmd.Args[0]; !strings.Contains(name, "/") {
		cmd.Path, cmd.Err = r.lookPath(name)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: r.uid, Gid: r.gid}}
}

func (r *runAs) lookPath(name string) (string, error) {
	for _, kv := range r.env {
		k, v, _ := strings.Cut(kv, "=")
		if k != "PATH" {
			continue
		}
		for _, dir := range filepath.SplitList(v) {
			if !filepath.IsAbs(dir) {
				continue
			}
			p := filepath.Join(dir, name)
			if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o001 != 0 {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("-as-user %s: %s is not on its PATH, or not executable by everyone", r.name, name)
}
