package filelock

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"
	"testing"
)

// Without the second try this fails on macOS only.
func TestCreateAtOnceGivesEveryCallerTheFile(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for round := range 200 {
		name := fmt.Sprintf("lock%d", round)
		var start, done sync.WaitGroup
		start.Add(1)
		for range 8 {
			done.Go(func() {
				start.Wait()
				f, err := Create(root, name)
				if err != nil {
					t.Error(err)
					return
				}
				f.Close()
			})
		}
		start.Done()
		done.Wait()
	}
}

func TestCreateReportsAMissingFolder(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if f, err := Create(root, "missing/lock"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Create in a missing folder = %v, %v; want ErrNotExist", f, err)
	}
}
