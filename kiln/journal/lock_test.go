package journal_test

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// Two Kilns on one journal each added an entity named posts, and the file
// then replayed for neither of them.
func TestSecondOpenRefusedWhileOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".kiln.session.jsonl")
	first := openJournal(t, path)
	addPosts(t, first)

	second, err := journal.OpenJSONL(path)
	if err == nil {
		addPosts(t, second)
		_ = second.Close()
		_, err := journal.ReplayEntries(readEntries(t, path))
		t.Fatalf("a second open of a journal in use succeeded; replay after both wrote: %v", err)
	}
	if !strings.Contains(err.Error(), "in use by another Kiln") || !strings.Contains(err.Error(), "--journal") {
		t.Fatalf("refusal = %q, want what holds the journal and what to do", err)
	}

	if n := len(readEntries(t, path)); n != 1 {
		t.Fatalf("ReadFile while a Kiln runs read %d entries, want 1", n)
	}
	// An undo renames a new file over the journal; the lock outlives it.
	if err := first.TruncateAfter(0); err != nil {
		t.Fatal(err)
	}
	if j, err := journal.OpenJSONL(path); err == nil {
		_ = j.Close()
		t.Fatal("a second open succeeded after an undo in the first")
	}

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	addPosts(t, openJournal(t, path))
}

// The lock is held by the process, so a killed Kiln leaves nothing to clean up.
func TestKilledKilnFreesTheJournal(t *testing.T) {
	if path := os.Getenv("KILN_JOURNAL_HOLD"); path != "" {
		openJournal(t, path)
		os.Stdout.WriteString("held\n")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	path := filepath.Join(t.TempDir(), "session.jsonl")
	cmd := exec.Command(os.Args[0], "-test.run=^TestKilledKilnFreesTheJournal$")
	cmd.Env = append(os.Environ(), "KILN_JOURNAL_HOLD="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, readErr := bufio.NewReader(stdout).ReadString('\n')
	_, openErr := journal.OpenJSONL(path)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if readErr != nil || line != "held\n" {
		t.Fatalf("holder said %q, %v", line, readErr)
	}
	if openErr == nil {
		t.Fatal("opened a journal another process holds")
	}
	openJournal(t, path)
}

// An open that fails must not keep the journal locked.
func TestFailedOpenReleasesTheLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.OpenJSONL(path); err == nil {
		t.Fatal("opened a directory as a journal")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	addPosts(t, openJournal(t, path))
}

func openJournal(t *testing.T, path string) *journal.JSONL {
	t.Helper()
	j, err := journal.OpenJSONL(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = j.Close() })
	return j
}

func addPosts(t *testing.T, j journal.Journal) {
	t.Helper()
	e, err := journal.NewEntry("e", time.Unix(1, 0).UTC(), journal.KindWorldEdit, journal.OpAddEntity,
		journal.AddEntityPayload{Entity: &world.Entity{Name: "posts"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.Append(e); err != nil {
		t.Fatalf("append: %v", err)
	}
}

func readEntries(t *testing.T, path string) []journal.Entry {
	t.Helper()
	entries, err := journal.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	return entries
}
