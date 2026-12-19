package streamtest

import (
	"io"
	"testing"
	"time"
)

func TestTailSeesFramesBeforeTheBodyEndsAndThenTheEnd(t *testing.T) {
	r, w := io.Pipe()
	tail := Read(r)
	if _, err := w.Write([]byte("data: one\n\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return tail.Has("one") })
	if tail.Done() {
		t.Fatal("Done before the body ended")
	}
	w.Close()
	waitFor(t, tail.Done)
	if got := tail.Text(); got != "data: one\n\n" {
		t.Fatalf("Text = %q", got)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out")
}
