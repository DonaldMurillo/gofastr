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
