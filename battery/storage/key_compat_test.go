package storage

import (
	"bytes"
	"context"
	"runtime"
	"testing"
)

// TestTraversalRejectedOnEveryOperation: the security rules hold on every
// operation; on Unix a leading backslash is a plain name, refused on Save.
func TestTraversalRejectedOnEveryOperation(t *testing.T) {
	ls := newTestLocalStorage(t, t.TempDir())
	ctx := context.Background()
	keys := []string{"../escape", "a/../../escape", "/etc/passwd"}
	if runtime.GOOS == "windows" {
		keys = append(keys, `\windows\system32`)
	}
	for _, key := range keys {
		if _, err := ls.Exists(ctx, key); err == nil {
			t.Errorf("Exists(%q) allowed a traversal key", key)
		}
		if _, err := ls.Get(ctx, key); err == nil {
			t.Errorf("Get(%q) allowed a traversal key", key)
		}
		if err := ls.Delete(ctx, key); err == nil {
			t.Errorf("Delete(%q) allowed a traversal key", key)
		}
		if err := ls.Save(ctx, key, bytes.NewReader([]byte("x"))); err == nil {
			t.Errorf("Save(%q) allowed a traversal key", key)
		}
	}
	if err := ls.Save(ctx, `\windows\system32`, bytes.NewReader([]byte("x"))); err == nil {
		t.Error("Save allowed a key with a leading backslash")
	}
}
