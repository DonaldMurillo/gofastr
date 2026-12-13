package localapp

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
)

func TestLoadOrMintRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(target, []byte("0123456789abcdef0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, IdentityFile)
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			if err := os.Mkdir(link, 0o700); err != nil {
				t.Fatal(err)
			}
		} else {
			t.Fatal(err)
		}
	}
	if u, err := LoadOrMint(dir); err == nil {
		t.Fatalf("LoadOrMint followed symlink/non-regular file and returned id %q", u.GetID())
	}
}

func TestExtractorRejectsBlankID(t *testing.T) {
	for _, id := range []string{"", " ", "\t\n"} {
		ctx := handler.SetUser(context.Background(), ForID(id))
		got, ok := Extractor(ctx)
		if ok || got != nil {
			t.Fatalf("Extractor(%q) = (%v, %v); want (nil, false)", id, got, ok)
		}
	}
}
