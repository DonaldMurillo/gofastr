package upload

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestCloseClosesThePinnedRoot(t *testing.T) {
	s := NewLocalStorage(t.TempDir())
	if err := s.Save(context.Background(), "a", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	pinned := s.root
	if pinned == nil {
		t.Fatal("Save pinned no root")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := pinned.Stat("."); err == nil {
		t.Fatal("the pinned root is still open after Close")
	}
}

func TestFillStopsWhenStagingPermissionsFail(t *testing.T) {
	tmp, err := os.CreateTemp(t.TempDir(), "stage")
	if err != nil {
		t.Fatal(err)
	}
	if err := tmp.Close(); err != nil {
		t.Fatal(err)
	}
	r := strings.NewReader("upload")
	err = new(LocalStorage).fill(tmp, r)
	if err == nil || !strings.HasPrefix(err.Error(), "storage: restrict temp file:") {
		t.Fatalf("expected a permission error, got %v", err)
	}
	if r.Len() != len("upload") {
		t.Error("read the upload before securing the staging file")
	}
}
