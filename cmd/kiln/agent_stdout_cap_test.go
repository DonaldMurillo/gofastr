package main

import (
	"context"
	"io"
	"log"
	"runtime"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/db"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
)

// An adapter that writes past maxAgentStdout has its reply cut at the cap, not held whole.
func TestAgentTurnStdoutIsCapped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell probe")
	}
	d, cleanup, err := db.EphemeralSQLite("kiln-agent-stdout-cap")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	l, err := live.New(journal.NewMemory(), func() *framework.App { return framework.NewApp(framework.WithDB(d)) })
	if err != nil {
		t.Fatal(err)
	}
	adapter := Adapter{Name: "flood", BuildArgs: func(string) []string {
		return []string{"/bin/sh", "-c", "head -c 6291456 /dev/zero | tr '\\0' 'a'"}
	}}
	runOneAgentTurn(context.Background(), log.New(io.Discard, "", 0), protocol.New(l), adapter, "http://127.0.0.1:1", "hello")
	var reply int
	l.ReadSession(func(sess *journal.Session) {
		for _, e := range sess.Chat {
			if e.Kind == journal.KindChatAssistant && e.Message != nil {
				reply = len(e.Message.Text)
			}
		}
	})
	if reply == 0 || reply > maxAgentStdout {
		t.Fatalf("assistant reply is %d bytes, want 1 to %d", reply, maxAgentStdout)
	}
}
