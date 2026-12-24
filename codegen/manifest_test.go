package codegen

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// run writes names under gen, each holding its own name.
func run(t *testing.T, clean bool, names ...string) error {
	t.Helper()
	files := NewFileSet()
	for _, name := range names {
		if err := files.Add(GeneratedFile{Path: name, Content: name}); err != nil {
			t.Fatal(err)
		}
	}
	return WriteFiles(files, WriteOptions{OutputRoot: "gen", Clean: clean})
}

func mustRun(t *testing.T, clean bool, names ...string) {
	t.Helper()
	if err := run(t, clean, names...); err != nil {
		t.Fatal(err)
	}
}

func byHand(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join("gen", name), []byte("by hand"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// outputs lists the files under gen, the manifest left out.
func outputs(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir("gen")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.Name() != ManifestName {
			out = append(out, e.Name())
		}
	}
	return out
}

// failOn makes the write of the file holding content stop halfway.
func failOn(t *testing.T, content string) (restore func()) {
	t.Helper()
	old := writeFileContent
	restore = func() { writeFileContent = old }
	t.Cleanup(restore)
	writeFileContent = func(f *os.File, s string) (int, error) {
		if s != content {
			return old(f, s)
		}
		n, _ := f.WriteString(s[:len(s)/2])
		return n, errors.New("disk full")
	}
	return restore
}

// A --no-clean run replaced the manifest with its own files, so a file only
// an earlier run wrote was never cleaned again.
func TestNoCleanRunKeepsEarlierFilesOwned(t *testing.T) {
	t.Chdir(t.TempDir())
	mustRun(t, true, "one.txt", "two.txt")
	mustRun(t, false, "one.txt")
	if got := outputs(t); !slices.Equal(got, []string{"one.txt", "two.txt"}) {
		t.Fatalf("after --no-clean: %v", got)
	}
	byHand(t, "two.txt")
	if edited, err := EditedOutputs("gen"); err != nil || !slices.Equal(edited, []string{"two.txt"}) {
		t.Errorf("EditedOutputs = %v, %v; want two.txt, so the clean run warns", edited, err)
	}
	mustRun(t, true, "one.txt")
	if got := outputs(t); !slices.Equal(got, []string{"one.txt"}) {
		t.Errorf("after a clean run: %v, want only one.txt", got)
	}
}

func TestNoCleanRunForgetsDeletedFiles(t *testing.T) {
	t.Chdir(t.TempDir())
	mustRun(t, true, "one.txt", "two.txt")
	if err := os.Remove(filepath.Join("gen", "two.txt")); err != nil {
		t.Fatal(err)
	}
	mustRun(t, false, "one.txt")
	byHand(t, "two.txt")
	mustRun(t, true, "one.txt")
	if got := outputs(t); !slices.Equal(got, []string{"one.txt", "two.txt"}) {
		t.Errorf("outputs = %v: the clean run removed a file written by hand", got)
	}
}

// A run that stopped halfway wrote no manifest, so the files it had written
// were never cleaned; the files it had not reached are not its own.
func TestInterruptedRunOwnsWhatItWrote(t *testing.T) {
	for name, clean := range map[string]bool{"clean": true, "no-clean": false} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			mustRun(t, true, "old.txt")
			byHand(t, "user.txt")
			restore := failOn(t, "half.txt")
			if err := run(t, clean, "first.txt", "half.txt", "never.txt", "user.txt"); err == nil {
				t.Fatal("a failed write reported success")
			}
			restore()
			byHand(t, "never.txt")
			mustRun(t, true, "new.txt")
			if got := outputs(t); !slices.Equal(got, []string{"never.txt", "new.txt", "user.txt"}) {
				t.Errorf("outputs = %v, want new.txt and the two files written by hand", got)
			}
		})
	}
}

// runKilled writes names until the write of second.txt. A panic stands in
// for the process dying: nothing after the write runs.
func runKilled(t *testing.T, names ...string) {
	t.Helper()
	old := writeFileContent
	defer func() { writeFileContent = old }()
	writeFileContent = func(f *os.File, s string) (int, error) {
		if s == "second.txt" {
			panic("killed")
		}
		return old(f, s)
	}
	defer func() { _ = recover() }()
	_ = run(t, false, names...)
}

func TestKilledRunOwnsWhatItWrote(t *testing.T) {
	t.Chdir(t.TempDir())
	mustRun(t, true, "old.txt")
	runKilled(t, "first.txt", "second.txt")
	if got := outputs(t); !slices.Equal(got, []string{"first.txt", "old.txt", "second.txt"}) {
		t.Fatalf("after the killed run: %v", got)
	}
	mustRun(t, true, "new.txt")
	if got := outputs(t); !slices.Equal(got, []string{"new.txt"}) {
		t.Errorf("outputs = %v, want only new.txt", got)
	}
}

// The killed run had listed third.txt, which it never reached.
func TestKilledRunLeavesAFileWrittenByHandAfterIt(t *testing.T) {
	for name, between := range map[string]bool{"clean run": false, "after a no-clean run": true} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			runKilled(t, "first.txt", "second.txt", "third.txt")
			byHand(t, "third.txt")
			if between {
				mustRun(t, false, "first.txt")
			}
			mustRun(t, true, "new.txt")
			if got := outputs(t); !slices.Equal(got, []string{"new.txt", "third.txt"}) {
				t.Errorf("outputs = %v, want new.txt and the file written by hand", got)
			}
		})
	}
}

// A killed run lists only files still there, so one deleted before it and
// written by hand after it is not taken for generated.
func TestKilledRunForgetsDeletedFiles(t *testing.T) {
	t.Chdir(t.TempDir())
	mustRun(t, true, "old.txt")
	if err := os.Remove(filepath.Join("gen", "old.txt")); err != nil {
		t.Fatal(err)
	}
	runKilled(t, "first.txt", "second.txt")
	byHand(t, "old.txt")
	mustRun(t, true, "new.txt")
	if got := outputs(t); !slices.Equal(got, []string{"new.txt", "old.txt"}) {
		t.Errorf("outputs = %v, want new.txt and the file written by hand", got)
	}
}
