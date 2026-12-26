package main

import (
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
}
