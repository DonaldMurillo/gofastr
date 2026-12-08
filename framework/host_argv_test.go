package framework

import (
	"context"
	"os"
	"testing"
	"time"
)

// Serving leaves os.Args[0] alone: a test that re-runs its own binary
// reads it, and in Go rewriting it never changed the name ps shows.
func TestServeLeavesArgv0Alone(t *testing.T) {
	argv0 := os.Args[0]
	t.Cleanup(func() { os.Args[0] = argv0 })
	app := quietServeApp()
	ready := make(chan struct{})
	app.OnReady(func(string) { close(ready) })
	done := make(chan error, 1)
	go func() { done <- app.Serve(newPipeListener()) }()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("OnReady never fired")
	}
	if os.Args[0] != argv0 {
		t.Errorf("serving renamed os.Args[0] to %q", os.Args[0])
	}
	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-done
}
