//go:build unix

package main

import (
	"slices"
	"strings"
	"testing"
)

func TestUserEnvDropsTheInvokersHome(t *testing.T) {
	env := []string{
		"HOME=/root",
		"PATH=/root/.local/bin:/usr/local/go/bin:/usr/bin",
		"SSL_CERT_FILE=/root/.ccr/ca-bundle.crt",
		"SSL_CERT_DIR=/root/certs",
		"GOMODCACHE=/var/cache/gomod",
		"GOCACHE=/root/.cache/go-build",
		"HTTPS_PROXY=http://127.0.0.1:37533",
		"GOFLAGS=-modfile=/rootless/go.mod",
		"LANG=",
	}
	got := userEnv(env, "/root", "/home/eval", "eval", "/work/tmp-eval")
	want := []string{
		"PATH=/usr/local/go/bin:/usr/bin",
		"HTTPS_PROXY=http://127.0.0.1:37533",
		"GOFLAGS=-modfile=/rootless/go.mod",
		"LANG=",
		"HOME=/home/eval",
		"USER=eval",
		"LOGNAME=eval",
		"TMPDIR=/work/tmp-eval",
		"GOPATH=/home/eval/go",
		"GOCACHE=/home/eval/.cache/go-build",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("userEnv =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestUserEnvPassesNoCredentials(t *testing.T) {
	env := []string{
		"PATH=/usr/bin",
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"TERM=xterm",
		"SSL_CERT_FILE=/etc/ssl/ca.crt",
		"GOFLAGS=-mod=mod",
		"GOPROXY=https://proxy.golang.org,direct",
		"NO_PROXY=localhost",
		"HTTP_PROXY=http://127.0.0.1:3128",
		"ANTHROPIC_API_KEY=sk-ant-root",
		"ANTHROPIC_BASE_URL=https://api.example",
		"CLAUDE_CODE_OAUTH_TOKEN=root-oauth",
		"GH_TOKEN=ghp_root",
		"GITHUB_TOKEN=ghs_root",
		"AWS_SECRET_ACCESS_KEY=aws-root",
		"TEST_POSTGRES_DSN=postgres://test:test@localhost/db",
		"HTTPS_PROXY=http://user:pw@proxy.example:8080",
		"https_proxy=http://user:pw@proxy.example:8080",
		"GOPRIVATE=example.com/*",
		"GONOSUMDB=example.com/*",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=safe.directory",
		"GIT_CONFIG_VALUE_0=*",
	}
	got := userEnv(env, "/root", "/home/eval", "eval", "/work/tmp-eval")
	want := []string{
		"PATH=/usr/bin",
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"TERM=xterm",
		"SSL_CERT_FILE=/etc/ssl/ca.crt",
		"GOFLAGS=-mod=mod",
		"GOPROXY=https://proxy.golang.org,direct",
		"NO_PROXY=localhost",
		"HTTP_PROXY=http://127.0.0.1:3128",
		"GOPRIVATE=example.com/*",
		"GONOSUMDB=example.com/*",
		"HOME=/home/eval",
		"USER=eval",
		"LOGNAME=eval",
		"TMPDIR=/work/tmp-eval",
		"GOPATH=/home/eval/go",
		"GOCACHE=/home/eval/.cache/go-build",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("userEnv =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestUserEnvFailsClosedOnProxyCredentials(t *testing.T) {
	for _, v := range []string{
		"u:p@proxy:3128",
		"http://u:pa#ss@proxy:3128",
		"http://u:p%zz@proxy:3128",
		"socks5://u:p@proxy:1080",
		"https://u:p@goproxy.example,direct",
		"https://goproxy.example/mod?token=secret,direct",
		"http://proxy.example:3128?token=secret",
		"proxy.example:3128?token=secret",
		"http://u:pa/ss@proxy:3128",
		"u:/secret@proxy:3128",
		"//u:/p@proxy:3128",
		"proxy.example:/x?token=secret",
		"http://proxy\thttp://u:p@x",
	} {
		got := userEnv([]string{"HTTPS_PROXY=" + v, "GOPROXY=" + v}, "/root", "/home/eval", "eval", "/work/tmp-eval")
		for _, kv := range got {
			if strings.HasPrefix(kv, "HTTPS_PROXY=") || strings.HasPrefix(kv, "GOPROXY=") {
				t.Errorf("userEnv passed %q to the account", kv)
			}
		}
	}
	got := userEnv([]string{"PATH=/opt/homebrew/opt/go@1.27/bin:/usr/bin"}, "/root", "/home/eval", "eval", "/work/tmp-eval")
	if !slices.Contains(got, "PATH=/opt/homebrew/opt/go@1.27/bin:/usr/bin") {
		t.Errorf("a PATH directory with an @ in its name was dropped: %q", got)
	}
}

func TestUserEnvReadsGoSettingsByTheirOwnSyntax(t *testing.T) {
	kept := []string{
		"GOPROXY=file:///srv/modules,https://proxy.golang.org|direct",
		"GONOPROXY=example.com/private,example.org/*",
		"GOFLAGS=-mod=mod -modfile=/srv/go.mod",
	}
	got := userEnv(append(kept, "SSL_CERT_DIR=/etc/ssl/certs:/root/certs"), "/root", "/home/eval", "eval", "/work/tmp-eval")
	for _, kv := range append(kept, "SSL_CERT_DIR=/etc/ssl/certs") {
		if !slices.Contains(got, kv) {
			t.Errorf("userEnv did not pass %q: %q", kv, got)
		}
	}
	for _, kv := range []string{
		"GOPROXY=file:///root/modules",
		"GOPROXY=https://proxy.golang.org,file:///root/modules|direct",
		"GOFLAGS=-modfile=/root/go.mod",
		"GOFLAGS=-mod=mod -overlay=/root/overlay.json",
	} {
		k, _, _ := strings.Cut(kv, "=")
		for _, out := range userEnv([]string{kv}, "/root", "/home/eval", "eval", "/work/tmp-eval") {
			if strings.HasPrefix(out, k+"=") {
				t.Errorf("userEnv passed %q from %q: it names a path in the invoker's home", out, kv)
			}
		}
	}
}

func TestUserEnvKeepsLocaleModifiers(t *testing.T) {
	got := userEnv([]string{"LANG=sr_RS@latin", "LC_ALL=de_DE@euro"}, "/root", "/home/eval", "eval", "/work/tmp-eval")
	for _, want := range []string{"LANG=sr_RS@latin", "LC_ALL=de_DE@euro"} {
		if !slices.Contains(got, want) {
			t.Errorf("a locale modifier was dropped as a login: %q not in %q", want, got)
		}
	}
}
