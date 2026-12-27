package localapp

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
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

func keepExtractor(t *testing.T) {
	t.Helper()
	prev := owner.GetExtractor()
	t.Cleanup(func() { owner.SetExtractor(prev) })
}

func TestInstallWhenAbsent(t *testing.T) {
	keepExtractor(t)
	owner.SetExtractor(nil)
	if Install() {
		t.Fatal("reported auth ownership with no extractor set")
	}
	id, ok := owner.Get(handler.SetUser(context.Background(), ForID("abc")))
	if !ok || id != "abc" {
		t.Fatalf("owner.Get = (%v, %v); want (abc, true)", id, ok)
	}
}

// A second battery, or a second App in the same process, finds this
// package's extractor and must not read it as battery/auth's.
func TestInstallOwnExtractorIsNotForeign(t *testing.T) {
	keepExtractor(t)
	owner.SetExtractor(Extractor)
	if Install() {
		t.Fatal("this package's own extractor read as an auth battery's")
	}
}

func TestInstallForeignExtractorOwnsIdentity(t *testing.T) {
	keepExtractor(t)
	owner.SetExtractor(func(context.Context) (any, bool) { return "auth", true })
	if !Install() {
		t.Fatal("a foreign extractor did not report auth ownership")
	}
	if id, _ := owner.Get(context.Background()); id != "auth" {
		t.Fatalf("the foreign extractor was replaced: owner.Get = %v", id)
	}
}

func TestLoadOrMintStableOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	a, err := LoadOrMint(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadOrMint(dir)
	if err != nil {
		t.Fatal(err)
	}
	if a.GetID() != b.GetID() || !Valid(a.GetID()) {
		t.Fatalf("minted %q then read %q", a.GetID(), b.GetID())
	}
	filepermtest.AssertOwnerOnly(t, filepath.Join(dir, IdentityFile), 0o600)
}

func TestLoadOrMintRefusesCorruptFile(t *testing.T) {
	for _, content := range []string{"short", "0123456789abcdef0123456789ABCDEF", "0123456789abcdef0123456789abcdef00"} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, IdentityFile), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if u, err := LoadOrMint(dir); err == nil {
			t.Errorf("identity file %q became owner %q", content, u.GetID())
		}
	}
}

func TestLoadOrMintReportsAnEmptyIdentityAsCorrupt(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, IdentityFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrMint(dir); err == nil || !strings.Contains(err.Error(), "Restore the file") {
		t.Fatalf("LoadOrMint error = %v, want identity repair instructions", err)
	}
}

func TestLocalUserIsTheAdmin(t *testing.T) {
	u := ForID("0123456789abcdef0123456789abcdef")
	if u.GetEmail() != "local@"+u.GetID() || !slices.Equal(u.GetRoles(), []string{"admin"}) {
		t.Fatalf("user = %q %q %v", u.GetID(), u.GetEmail(), u.GetRoles())
	}
	for _, id := range []string{"0123456789abcdef0123456789abcdeg", "0123456789ABCDEF0123456789ABCDEF"} {
		if Valid(id) {
			t.Errorf("Valid(%q) accepted a non-lowercase-hex id", id)
		}
	}
}
