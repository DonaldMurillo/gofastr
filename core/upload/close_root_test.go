package upload

import (
	"context"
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
