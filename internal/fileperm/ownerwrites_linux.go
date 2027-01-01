package fileperm

import (
	"errors"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// OnlyOwnerWrites reports whether path, described by info, can be written
// through its mode by nobody but its owner. Write for others never passes.
// Write for the group passes only when path belongs to this user and to their
// private group: Ubuntu and Debian give every person a group of their own and
// create folders with mode 0775, which no one else can use.
func OnlyOwnerWrites(path string, info fs.FileInfo) bool {
	perm := info.Mode().Perm()
	if perm&0o022 == 0 {
		return true
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || perm&0o002 != 0 || st.Uid != uint32(os.Geteuid()) {
		return false
	}
	gid, ok := privateGroup()
	return ok && st.Gid == gid && !hasACL(path)
}

// hasACL reports an access list, whose entries the group bits stand for, so
// they no longer describe the group alone. An unreadable answer counts as one.
func hasACL(path string) bool {
	_, err := syscall.Getxattr(path, "system.posix_acl_access", nil)
	return !errors.Is(err, syscall.ENODATA) && !errors.Is(err, syscall.ENOTSUP)
}

var privateGroup = sync.OnceValues(func() (uint32, bool) {
	return privateGroupIn("/etc/passwd", "/etc/group")
})

func privateGroupIn(passwdFile, groupFile string) (uint32, bool) {
	passwd, passwdErr := os.ReadFile(passwdFile)
	group, groupErr := os.ReadFile(groupFile)
	if passwdErr != nil || groupErr != nil {
		return 0, false
	}
	return privateGroupOf(uint32(os.Geteuid()), string(passwd), string(group))
}

// privateGroupOf finds the group that holds the user uid alone: it is their
// main group, has their name, lists no other member, and is no other account's
// main group. Root has none. Like OpenSSH on Debian it can only see local
// accounts, so an account of a directory service gets no private group, and
// one that shares a local person's group number goes unnoticed.
func privateGroupOf(uid uint32, passwd, group string) (uint32, bool) {
	accounts := records(passwd, 7)
	name, gid, ok := soleAccount(accounts, strconv.FormatUint(uint64(uid), 10))
	id, err := strconv.ParseUint(gid, 10, 32)
	if !ok || uid == 0 || err != nil || id == 0 {
		return 0, false
	}
	shared := slices.ContainsFunc(accounts, func(f []string) bool { return f[3] == gid && f[0] != name })
	return uint32(id), !shared && groupHoldsOnly(records(group, 4), gid, name)
}

// records splits an account file into its lines of exactly n fields.
func records(data string, n int) [][]string {
	var out [][]string
	for line := range strings.Lines(data) {
		if f := strings.Split(strings.TrimSpace(line), ":"); len(f) == n {
			out = append(out, f)
		}
	}
	return out
}

// soleAccount returns the name and main group of the one account with uid.
func soleAccount(accounts [][]string, uid string) (name, gid string, ok bool) {
	for _, f := range accounts {
		if f[2] != uid {
			continue
		}
		if ok {
			return "", "", false
		}
		name, gid, ok = f[0], f[3], true
	}
	return name, gid, ok && name != ""
}

// groupHoldsOnly reports that gid is listed, always under name and with no
// other member.
func groupHoldsOnly(groups [][]string, gid, name string) bool {
	found := false
	for _, f := range groups {
		if f[2] != gid {
			continue
		}
		if f[0] != name || (f[3] != "" && f[3] != name) {
			return false
		}
		found = true
	}
	return found
}
