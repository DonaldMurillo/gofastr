package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTempBaseKeepsParentSegments(t *testing.T) {
	sep := string(filepath.Separator)
	dir := t.TempDir()
	through := "link" + sep + ".." + sep + "tmp"
	want := dir + sep + through
	if got := resolveRelativeToDir("", want); got != want {
		t.Errorf("absolute: got %q, want %q", got, want)
	}
	if got := resolveRelativeToDir(dir, through); got != want {
		t.Errorf("relative: got %q, want %q", got, want)
	}
	if got := absUncleaned(want); got != want {
		t.Errorf("absUncleaned: got %q, want %q", got, want)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := absUncleaned(through), wd+sep+through; got != want {
		t.Errorf("absUncleaned of a relative path: got %q, want %q", got, want)
	}
}

func TestGoEnvTmpDirKeepsATrailingSpace(t *testing.T) {
	want := filepath.Join(t.TempDir(), "kept") + " "
	env := filepath.Join(t.TempDir(), "goenv")
	if err := os.WriteFile(env, []byte("GOTMPDIR="+want+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOTMPDIR", "")
	t.Setenv("GOENV", env)
	if got := goTmpBase(t.Context(), ""); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
