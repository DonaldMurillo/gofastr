package main

import (
	"net/url"
	"path/filepath"
	"strings"
)

// passedToAccount names the variables a cell run as another account keeps
// from the eval's environment. Everything else is dropped: an allowlist,
// because a denylist of secret-looking names misses the next one.
var passedToAccount = map[string]bool{
	"PATH": true, "LANG": true, "LANGUAGE": true, "TERM": true,
	"COLORTERM": true, "TZ": true, "NO_COLOR": true,
	"HTTP_PROXY": true, "HTTPS_PROXY": true, "ALL_PROXY": true, "NO_PROXY": true,
	"http_proxy": true, "https_proxy": true, "all_proxy": true, "no_proxy": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true, "NODE_EXTRA_CA_CERTS": true,
	"REQUESTS_CA_BUNDLE": true, "CURL_CA_BUNDLE": true, "GIT_SSL_CAINFO": true,
	"GOFLAGS": true, "GOTOOLCHAIN": true, "GOPROXY": true, "GONOPROXY": true,
	"GOSUMDB": true, "GONOSUMDB": true, "GOPRIVATE": true, "GOINSECURE": true,
	"GOEXPERIMENT": true, "GODEBUG": true, "GOROOT": true, "CGO_ENABLED": true,
}

// pathLists name the variables whose value is a list of directories: an
// entry inside the invoker's home is dropped and the rest kept. Every
// other variable is dropped whole when it names a path there.
var pathLists = map[string]bool{"PATH": true, "SSL_CERT_DIR": true}

// userEnv is the eval's environment for a cell run as another account:
// the allowlisted variables, minus any that may carry a credential or
// point inside the invoking account's home, plus the account's own HOME,
// USER, LOGNAME, TMPDIR and Go caches.
func userEnv(env []string, invokerHome, home, name, tmp string) []string {
	set := [][2]string{
		{"HOME", home},
		{"USER", name},
		{"LOGNAME", name},
		{"TMPDIR", tmp},
		{"GOPATH", filepath.Join(home, "go")},
		{"GOCACHE", filepath.Join(home, ".cache", "go-build")},
	}
	out := make([]string, 0, len(env)+len(set))
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if !passedToAccount[k] && !strings.HasPrefix(k, "LC_") || carriesCredentials(v) {
			continue
		}
		if invokerHome != "" && pathLists[k] {
			var kept []string
			for _, dir := range filepath.SplitList(v) {
				if !underDir(invokerHome, dir) {
					kept = append(kept, dir)
				}
			}
			if len(kept) == 0 && v != "" {
				continue
			}
			kv = k + "=" + strings.Join(kept, string(filepath.ListSeparator))
		} else if invokerHome != "" && namesPathUnder(invokerHome, v) {
			continue
		}
		out = append(out, kv)
	}
	for _, s := range set {
		out = append(out, s[0]+"="+s[1])
	}
	return out
}

// listSep splits the comma or pipe lists of GOPROXY and GONOPROXY and the
// space-separated flags of GOFLAGS.
func listSep(r rune) bool { return r == ',' || r == '|' || r == ' ' }

// carriesCredentials reports whether v may hold a user, a password or a
// token, failing closed: proxies accept a value with no scheme
// (user:pass@host:port), and a password with an unescaped reserved byte
// does not parse as a URL, so any @ in a URL's authority, or in a part
// that is not an absolute path, counts, and so does a query (?), with or
// without a scheme.
// A directory such as /opt/go@1.27/bin is a path, not a login.
func carriesCredentials(v string) bool {
	for _, part := range strings.FieldsFunc(v, listSep) {
		if _, rest, ok := strings.Cut(part, "://"); ok {
			authority, _, _ := strings.Cut(rest, "/")
			if strings.Contains(authority, "@") || strings.Contains(rest, "?") {
				return true
			}
			continue
		}
		for _, sub := range filepath.SplitList(part) {
			if (strings.Contains(sub, "@") || strings.Contains(sub, "?")) && !filepath.IsAbs(sub) {
				return true
			}
		}
	}
	return false
}

// namesPathUnder reports whether v names a path inside dir: as a whole,
// as an entry of a list, as a flag's value (-modfile=/root/go.mod), or as
// a file:// URL in any of these. A file URL that does not parse counts.
func namesPathUnder(dir, v string) bool {
	for _, part := range append([]string{v}, strings.FieldsFunc(v, listSep)...) {
		_, val, _ := strings.Cut(part, "=")
		for _, p := range []string{part, val} {
			p = strings.Trim(p, `"'`)
			if strings.HasPrefix(p, "file://") {
				u, err := url.Parse(p)
				if err != nil {
					return true
				}
				p = u.Path
			}
			if underDir(dir, p) {
				return true
			}
		}
	}
	return false
}

func underDir(dir, v string) bool {
	if !filepath.IsAbs(v) {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(v))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
