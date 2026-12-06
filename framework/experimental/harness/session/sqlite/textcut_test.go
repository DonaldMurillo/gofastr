package sqlite

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

func TestFirstMessageRuneBoundary(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	prefix := strings.Repeat("a", 76) + "日"
	env, err := control.EncodeEvent(1, control.TurnStarted{
		Content: []control.ContentBlock{{Type: "text", Text: prefix + "本語tail"}},
	}, ids.NewSessionID(), ids.NewClientID(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AppendEvent(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	got, err := store.ListPastSessions(t.Context(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d sessions, want 1", len(got))
	}
	if want := prefix + "…"; got[0].FirstMessage != want {
		t.Errorf("first message = %q, want %q", got[0].FirstMessage, want)
	}
}
