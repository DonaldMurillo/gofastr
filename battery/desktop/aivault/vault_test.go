//go:build linux || darwin

package aivault

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
)

func TestSealedScope(t *testing.T) {
	key := make([]byte, 32)
	data := []byte("synthetic sensitive record")
	scope := []byte("profile")
	sealed, err := crypt(key, data, scope, true)
	if err != nil || bytes.Contains(sealed, data) {
		t.Fatal("plaintext")
	}
	if raw, err := crypt(key, sealed, scope, false); err != nil || !bytes.Equal(raw, data) {
		t.Fatal("roundtrip")
	}
	if _, err := crypt(key, sealed, []byte("other"), false); err == nil {
		t.Fatal("profile mixup")
	}
	sealed[0] ^= 1
	if _, err := crypt(key, sealed, scope, false); err == nil {
		t.Fatal("tampering")
	}
}
func TestExclusive(t *testing.T) {
	t.Setenv(desktop.DataDirEnv, t.TempDir())
	v, err := Open("dev.example.ai", "owner", "workspace")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if _, err = Open("dev.example.ai", "owner", "workspace"); err == nil {
		t.Fatal("duplicate writer")
	}
	for _, raw := range []string{"https://auth.openai.com.example.org", "https://auth.openai.com@localhost", "http://auth.openai.com"} {
		if v.OpenBrowser(t.Context(), raw) == nil {
			t.Fatal(raw)
		}
	}
}

func TestHostIdentity(t *testing.T) {
	t.Setenv(desktop.DataDirEnv, t.TempDir())
	a, err := Open("dev.example.ai", "a", "one")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Open("dev.example.ai", "b", "two")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if a.HostID() != b.HostID() || a.id == b.id || !hostPattern.MatchString(a.HostID()) {
		t.Fatal("installation and profile scopes")
	}
}

func openVault(t *testing.T) *Vault {
	t.Helper()
	t.Setenv(desktop.DataDirEnv, t.TempDir())
	v, err := Open("dev.example.ai", "owner", "workspace")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { v.Close() })
	return v
}

func TestOpenRefusesWithoutAScopeOrIdentity(t *testing.T) {
	base := t.TempDir()
	t.Setenv(desktop.DataDirEnv, base)
	for _, c := range []struct{ name, app, owner, workspace string }{
		{"empty owner", "dev.example.ai", "", "w"},
		{"empty workspace", "dev.example.ai", "o", ""},
		{"app id that is no directory name", "..", "o", "w"},
	} {
		if v, err := Open(c.app, c.owner, c.workspace); v != nil || !errors.Is(err, ErrVault) {
			t.Errorf("%s: Open = %v, %v, want nil, ErrVault", c.name, v, err)
		}
	}
	if entries, _ := os.ReadDir(base); len(entries) != 0 {
		t.Fatalf("refused opens left %d entries in the data dir", len(entries))
	}
	dir := filepath.Join(base, "dev.example.ai")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ai-host"), []byte("urn:uuid:forged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v, err := Open("dev.example.ai", "o", "w"); v != nil || !errors.Is(err, ErrVault) {
		t.Fatalf("Open over a malformed ai-host = %v, %v, want nil, ErrVault", v, err)
	}
}

func TestReadIsEmptyForAnAbsentSlotAndRefusedAfterClose(t *testing.T) {
	v := openVault(t)
	if data, err := v.Read(); data != nil || err != nil {
		t.Fatalf("Read of an absent slot = %v, %v, want nil, nil", data, err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	if data, err := v.Read(); data != nil || !errors.Is(err, ErrVault) {
		t.Fatalf("Read after Close = %v, %v, want nil, ErrVault", data, err)
	}
	if err := v.Close(); err != nil {
		t.Fatalf("second Close = %v, want nil", err)
	}
}

func TestKeyringRefusalSaysWhatToFix(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the Secret Service is Linux only")
	}
	timeout, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	for name, c := range map[string]struct {
		ctx  context.Context
		argv []string
		want string
	}{
		"tool missing": {t.Context(), []string{filepath.Join(t.TempDir(), "secret-tool")}, "install libsecret-tools"},
		"no keyring":   {t.Context(), []string{"/bin/sh", "-c", "echo 'The name org.freedesktop.secrets\x1b[2J was not provided' >&2; exit 1"}, "org.freedesktop.secrets"},
		"no answer":    {timeout, []string{"/bin/sleep", "30"}, "did not answer"},
		"no such key":  {t.Context(), []string{"/bin/sh", "-c", "exit 1"}, ""},
	} {
		_, err := exec.CommandContext(c.ctx, c.argv[0], c.argv[1:]...).Output()
		got := keyringRefusal(err)
		if c.want == "" {
			if got != nil {
				t.Errorf("%s: %v, want nil", name, got)
			}
			continue
		}
		if !errors.Is(got, ErrVault) || !strings.Contains(got.Error(), c.want) || strings.Contains(got.Error(), "\x1b") {
			t.Errorf("%s: %v, want ErrVault naming %q", name, got, c.want)
		}
	}
}

func TestCryptRefusesAKeyOfTheWrongLength(t *testing.T) {
	for _, encrypt := range []bool{true, false} {
		if out, err := crypt(make([]byte, 31), []byte("record"), []byte("profile"), encrypt); out != nil || !errors.Is(err, ErrVault) {
			t.Errorf("crypt(encrypt=%v) with a 31 byte key = %v, %v, want ErrVault", encrypt, out, err)
		}
	}
}
