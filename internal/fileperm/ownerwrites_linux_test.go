package fileperm

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestPrivateGroupOfNeedsAGroupNobodyElseIsIn(t *testing.T) {
	const passwd = "root:x:0:0:root:/root:/bin/bash\nana:x:1000:1000:Ana,,,:/home/ana:/bin/bash\nbo:x:1001:1001::/home/bo:/bin/sh\n"
	const group = "root:x:0:\nsudo:x:27:ana\nana:x:1000:\nbo:x:1001:\n"
	for _, c := range []struct {
		name          string
		uid           uint32
		passwd, group string
		want          bool
	}{
		{"a group of one's own", 1000, passwd, group, true},
		{"listed in it as well", 1000, passwd, strings.Replace(group, "ana:x:1000:", "ana:x:1000:ana", 1), true},
		{"another member", 1000, passwd, strings.Replace(group, "ana:x:1000:", "ana:x:1000:bo", 1), false},
		{"another account's main group", 1000, passwd + "web:x:900:1000::/srv:/bin/false\n", group, false},
		{"a shared group such as users", 1000, strings.Replace(passwd, "ana:x:1000:1000", "ana:x:1000:100", 1), group + "users:x:100:\n", false},
		{"a second name for the group", 1000, passwd, group + "team:x:1000:bo\n", false},
		{"two accounts with this uid", 1000, passwd + "alias:x:1000:1000::/home/ana:/bin/sh\n", group, false},
		{"no group entry", 1000, passwd, "root:x:0:\n", false},
		{"no local account", 4242, passwd, group, false},
		{"root", 0, passwd, group, false},
	} {
		gid, ok := privateGroupOf(c.uid, c.passwd, c.group)
		if ok != c.want || (ok && gid != 1000) {
			t.Errorf("%s: gid %d, %v; want %v", c.name, gid, ok, c.want)
		}
	}
}

func TestNoPrivateGroupWithoutTheAccountFiles(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root has no private group")
	}
	dir := t.TempDir()
	passwd, group, missing := filepath.Join(dir, "passwd"), filepath.Join(dir, "group"), filepath.Join(dir, "missing")
	uid := strconv.Itoa(os.Geteuid())
	err := errors.Join(os.WriteFile(passwd, []byte("me:x:"+uid+":4321::/home/me:/bin/sh\n"), 0o600), os.WriteFile(group, []byte("me:x:4321:\n"), 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if gid, ok := privateGroupIn(passwd, group); !ok || gid != 4321 {
		t.Fatalf("private group = %d, %v; want 4321", gid, ok)
	}
	for _, files := range [][2]string{{missing, group}, {passwd, missing}} {
		if gid, ok := privateGroupIn(files[0], files[1]); ok {
			t.Errorf("unreadable account file: private group %d", gid)
		}
	}
}

func checkOwnerWrites(t *testing.T, mode os.FileMode, want bool, change func(path string) error) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "d")
	err := errors.Join(os.Mkdir(dir, 0o700), os.Chmod(dir, mode), change(dir))
	if errors.Is(err, syscall.ENOTSUP) {
		t.Skipf("this filesystem has no access lists: %v", err)
	}
	info, statErr := os.Stat(dir)
	if err := errors.Join(err, statErr); err != nil {
		t.Fatal(err)
	}
	if got := OnlyOwnerWrites(dir, info); got != want {
		t.Errorf("%v: OnlyOwnerWrites = %v, want %v", info.Mode(), got, want)
	}
}

func TestOnlyOwnerWrites(t *testing.T) {
	gid, private := privateGroup()
	same := func(string) error { return nil }
	checkOwnerWrites(t, 0o755, true, same)
	checkOwnerWrites(t, 0o777, false, same)
	checkOwnerWrites(t, 0o757, false, same)
	checkOwnerWrites(t, 0o775, private, same)
	if !private {
		return
	}
	t.Run("another of this user's groups", func(t *testing.T) {
		groups, err := os.Getgroups()
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(groups, func(g int) bool { return uint32(g) != gid })
		if i < 0 {
			t.Skip("this user is in no other group")
		}
		checkOwnerWrites(t, 0o775, false, func(path string) error {
			return errors.Join(os.Chown(path, -1, groups[i]), os.Chmod(path, 0o775))
		})
	})
	t.Run("an access list", func(t *testing.T) {
		// user::rwx, user:1:rwx, group::rwx, mask::rwx, other::r-x: the mode
		// still reads 0775, and uid 1 can write.
		acl := "\x02\x00\x00\x00" + "\x01\x00\x07\x00\xff\xff\xff\xff" + "\x02\x00\x07\x00\x01\x00\x00\x00" +
			"\x04\x00\x07\x00\xff\xff\xff\xff" + "\x10\x00\x07\x00\xff\xff\xff\xff" + "\x20\x00\x05\x00\xff\xff\xff\xff"
		checkOwnerWrites(t, 0o775, false, func(path string) error {
			return syscall.Setxattr(path, "system.posix_acl_access", []byte(acl), 0)
		})
	})
}
