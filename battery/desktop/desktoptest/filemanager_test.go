package desktoptest

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
)

// The fake refuses what every real shell refuses, so an app that reveals a
// file it never wrote fails its own test.
func TestFileManagerRecordsWhatItShows(t *testing.T) {
	shell, ctx, dir := NewShell(), context.Background(), t.TempDir()
	fm := shell.FileManager()
	var de *desktop.Error
	if err := fm.Reveal(ctx, filepath.Join(dir, "none")); !errors.As(err, &de) || de.Code != desktop.CodeNotFound {
		t.Fatalf("missing file = %v, want not_found", err)
	}
	if err := errors.Join(fm.Reveal(ctx, dir), fm.ShowFolder(ctx, dir)); err != nil {
		t.Fatal(err)
	}
	if want := []FileManagerCall{{"Reveal", dir}, {"ShowFolder", dir}}; !slices.Equal(shell.FileManagerCalls(), want) {
		t.Fatalf("calls = %v, want %v", shell.FileManagerCalls(), want)
	}
	shell.SetFileManagerErr(desktop.ErrUnsupported)
	if err := fm.Reveal(ctx, dir); !errors.Is(err, desktop.ErrUnsupported) || len(shell.FileManagerCalls()) != 2 {
		t.Fatalf("scripted refusal = %v after %v", err, shell.FileManagerCalls())
	}
}
