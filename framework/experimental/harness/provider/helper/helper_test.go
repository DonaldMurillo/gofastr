package helper

import (
	"errors"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider/credstore"
)

func newStore(t *testing.T) credstore.Store {
	t.Helper()
	s, err := credstore.NewEncryptedFileStore(filepath.Join(t.TempDir(), "creds.enc"), credstore.DeriveKey([]byte("pp"), []byte("salt")))
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func TestInProcessAttachesBearer(t *testing.T) {
	s := newStore(t)
	_ = s.Put("openrouter", "default", "sk-secret")
	req, _ := http.NewRequest("POST", "https://example.com", nil)
	if err := NewInProcess(s).AttachAuth(req, "openrouter", ""); err != nil || req.Header.Get("Authorization") != "Bearer sk-secret" {
		t.Fatalf("err=%v auth=%q", err, req.Header.Get("Authorization"))
	}
}
func TestInProcessUnknownProvider(t *testing.T) {
	req, _ := http.NewRequest("POST", "https://example.com", nil)
	if err := NewInProcess(newStore(t)).AttachAuth(req, "unknown", "default"); !errors.Is(err, ErrUnknownProvider) && !errors.Is(err, credstore.ErrNotFound) {
		t.Errorf("err = %v", err)
	}
}
func TestHeartbeatIgnoresTheStore(t *testing.T) {
	var h Helper = NewInProcess(nil)
	if err := h.Heartbeat(); err != nil {
		t.Errorf("Heartbeat = %v, want nil", err)
	}
}
func TestSweepUnknownProviderGetsNoHeader(t *testing.T) {
	s := newStore(t)
	_ = s.Put("copilot", "default", "gh-secret")
	for _, p := range []string{"copilot", "unstored"} {
		req, _ := http.NewRequest("POST", "https://example.com", nil)
		if err := NewInProcess(s).AttachAuth(req, p, ""); !errors.Is(err, ErrUnknownProvider) || req.Header.Get("Authorization") != "" {
			t.Fatalf("%s: err=%v auth=%q", p, err, req.Header.Get("Authorization"))
		}
	}
}
