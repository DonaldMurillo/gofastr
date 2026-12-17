//go:build linux || darwin

package aivault

import (
	"bytes"
	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"testing"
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
