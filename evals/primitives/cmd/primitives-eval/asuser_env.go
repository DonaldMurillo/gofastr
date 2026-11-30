package main

import (
	"path/filepath"
	"strings"
)

// userEnv is the eval's environment for a cell run as another account:
// its own HOME, USER, LOGNAME, TMPDIR and Go caches, and no variable that
// points inside the invoking account's home, which holds that account's
// credentials and which the other account cannot read anyway.
func userEnv(env []string, invokerHome, home, name, tmp string) []string {
	set := map[string]string{
		"HOME":    home,
		"USER":    name,
		"LOGNAME": name,
		"TMPDIR":  tmp,
		"GOPATH":  filepath.Join(home, "go"),
		"GOCACHE": filepath.Join(home, ".cache", "go-build"),
	}
	drop := map[string]bool{"GOMODCACHE": true}
	out := make([]string, 0, len(env)+len(set))
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if _, ok := set[k]; ok || drop[k] {
			continue
		}
		if invokerHome != "" {
			var kept []string
			for _, part := range filepath.SplitList(v) {
				if !underDir(invokerHome, part) {
					kept = append(kept, part)
				}
			}
			if len(kept) == 0 && v != "" {
				continue
			}
			kv = k + "=" + strings.Join(kept, string(filepath.ListSeparator))
		}
		out = append(out, kv)
	}
	for _, k := range []string{"HOME", "USER", "LOGNAME", "TMPDIR", "GOPATH", "GOCACHE"} {
		out = append(out, k+"="+set[k])
	}
	return out
}

func underDir(dir, v string) bool {
	if !filepath.IsAbs(v) {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(v))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
