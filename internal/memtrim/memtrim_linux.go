//go:build linux

package memtrim

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"syscall"
)

func init() {
	ReleaseColdBootPages()
}

func ReleaseColdBootPages() {
	adviseReadOnlyExe(syscall.MADV_RANDOM, syscall.MADV_DONTNEED)
}

func adviseReadOnlyExe(advices ...uintptr) {
	exe, err := os.Readlink("/proc/self/exe")
	if err != nil || exe == "" {
		return
	}
	f, err := os.Open("/proc/self/maps")
	if err != nil {
		return
	}
	defer f.Close()

	pageMask := uint64(os.Getpagesize() - 1)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		start, end, ok := parseReadOnlyExeMapping(sc.Text(), exe)
		if !ok || end <= start || (start&pageMask) != 0 || (end&pageMask) != 0 {
			continue
		}
		for _, adv := range advices {
			_, _, _ = syscall.Syscall(syscall.SYS_MADVISE, uintptr(start), uintptr(end-start), adv)
		}
	}
	if err := sc.Err(); err != nil {
		return
	}
}

func parseReadOnlyExeMapping(line, exe string) (start, end uint64, ok bool) {
	var fields [5]string
	rest := line
	for i := range fields {
		rest = strings.TrimLeft(rest, " \t")
		sp := strings.IndexAny(rest, " \t")
		if sp <= 0 {
			return 0, 0, false
		}
		fields[i] = rest[:sp]
		rest = rest[sp:]
	}
	perms := fields[1]
	if perms != "r-xp" && perms != "r--p" {
		return 0, 0, false
	}
	path := strings.TrimLeft(rest, " \t")
	if path != exe {
		return 0, 0, false
	}
	lo, hi, hasDash := strings.Cut(fields[0], "-")
	if !hasDash {
		return 0, 0, false
	}
	start, err1 := strconv.ParseUint(lo, 16, 64)
	end, err2 := strconv.ParseUint(hi, 16, 64)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return start, end, true
}
