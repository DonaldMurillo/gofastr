package session

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

// The export bundle is written owner-only: it is the session event log
// carried off-box, and the operator may point OutPath at a shared dir
// believing the bundle inherits the store's posture. The sibling sqlite
// store already writes this data owner-only (0700 dir / 0600 files).
func TestExportZipIsOwnerOnly(t *testing.T) {
	b := &ExportBundle{
		Store:   &fakeStore{}, // from export_test.go — no events needed to pin the mode
		Session: ids.SessionID("owner-only-session"),
		Profile: "test",
		Level:   RedactStrict,
		OutPath: filepath.Join(t.TempDir(), "bundle.zip"),
	}
	path, err := b.Write(context.Background())
	if err != nil {
		t.Fatalf("ExportBundle.Write: %v", err)
	}

	filepermtest.AssertOwnerOnly(t, path, 0o600)
}

// TestExportBundleReplacesWhole pins that ExportBundle.Write writes through a
// fresh exclusive sibling temp file and replaces OutPath atomically, never
// following a symlink planted at OutPath+".tmp".
func TestExportBundleReplacesWhole(t *testing.T) {
	out := filepath.Join(t.TempDir(), "bundle.zip")
	b := &ExportBundle{
		Store:   &fakeStore{},
		Session: ids.NewSessionID(),
		Profile: "test",
		Level:   RedactStrict,
		OutPath: out,
	}
	if _, err := b.Write(context.Background()); err != nil {
		t.Fatalf("seed export: %v", err)
	}
	filepermtest.AssertReplacesWhole(t, out, func() error {
		_, err := b.Write(context.Background())
		return err
	})
	filepermtest.AssertOwnerOnly(t, out, 0o600)
}

// TestExportMaintainerRedactsHarnessToken pins that RedactMaintainer redacts
// 2-part harness capability tokens and case-varied emails and hex tokens.
func TestExportMaintainerRedactsHarnessToken(t *testing.T) {
	secret, err := auth.GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	enc := auth.NewEncoder(secret)
	sess := ids.NewSessionID()
	tok, err := enc.Encode(auth.ClaimsFor(sess, control.IdentityHuman))
	if err != nil {
		t.Fatal(err)
	}
	upperHex := strings.Repeat("ABCDEF01", 8)

	store := &fakeStore{}
	env, _ := control.EncodeEvent(1, control.TextDelta{
		Text: "X-Harness-Token: " + tok + " email Alice@Example.COM hex " + upperHex, // not-a-secret: a fixture token the export must redact
	}, sess, ids.NewClientID(), time.Now())
	_ = store.AppendEvent(context.Background(), env)

	out := filepath.Join(t.TempDir(), "bundle.zip")
	e := &ExportBundle{Store: store, Session: sess, Level: RedactMaintainer, OutPath: out}
	if _, err := e.Write(context.Background()); err != nil {
		t.Fatal(err)
	}
	body := string(readBundleFile(t, out, "events.jsonl"))
	for _, tc := range []struct{ label, leaked string }{
		{"harness token", tok},
		{"uppercase email", "Alice@Example.COM"},
		{"uppercase hex token", upperHex},
	} {
		if strings.Contains(body, tc.leaked) {
			t.Errorf("RedactMaintainer leaked %s in events.jsonl: %s", tc.label, body)
		}
	}
}
