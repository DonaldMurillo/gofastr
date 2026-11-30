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
		"TOKEN_FILE=/root/secret",
		"GOMODCACHE=/var/cache/gomod",
		"GOCACHE=/root/.cache/go-build",
		"HTTPS_PROXY=http://127.0.0.1:37533",
		"ROOTLESS=/rootless/x",
		"EMPTY=",
	}
	got := userEnv(env, "/root", "/home/eval", "eval", "/work/tmp-eval")
	want := []string{
		"PATH=/usr/local/go/bin:/usr/bin",
		"HTTPS_PROXY=http://127.0.0.1:37533",
		"ROOTLESS=/rootless/x",
		"EMPTY=",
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
