package session

import (
	"archive/zip"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/internal/secretpat"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type fakeStore struct {
	events  []control.EventEnvelope
	maxPage int
}

func (f *fakeStore) AppendEvent(_ context.Context, env control.EventEnvelope) error {
	f.events = append(f.events, env)
	return nil
}

func (f *fakeStore) EventsSince(_ context.Context, _ ids.SessionID, since uint64, limit int) ([]control.EventEnvelope, error) {
	var out []control.EventEnvelope
	for _, e := range f.events {
		if (limit > 0 && len(out) == limit) || (f.maxPage > 0 && len(out) == f.maxPage) {
			break
		}
		if e.ID > since {
			out = append(out, e)
		}
	}
	return out, nil
}

func (*fakeStore) ListPastSessions(context.Context, int, []ids.SessionID) ([]PastSession, error) {
	return nil, nil
}
func (*fakeStore) RecordToolIntent(context.Context, ToolIntent) error   { return nil }
func (*fakeStore) RecordToolOutcome(context.Context, ToolOutcome) error { return nil }
func (*fakeStore) OrphanIntents(context.Context, ids.SessionID) ([]ToolIntent, error) {
	return nil, nil
}
func (*fakeStore) ApplyRetention(context.Context, time.Duration) (int64, error) { return 0, nil }
func (*fakeStore) Close() error                                                 { return nil }

type stuckStore struct{ fakeStore }

func (s *stuckStore) EventsSince(context.Context, ids.SessionID, uint64, int) ([]control.EventEnvelope, error) {
	return s.events, nil
}

func seedTextEvents(store Store, sess ids.SessionID, texts ...string) {
	for i, txt := range texts {
		env, _ := control.EncodeEvent(uint64(i+1), control.TextDelta{Text: txt}, sess, ids.NewClientID(), time.Now())
		_ = store.AppendEvent(context.Background(), env)
	}
}

func writeBundle(t *testing.T, store Store, sess ids.SessionID, level RedactLevel) string {
	t.Helper()
	path, err := (&ExportBundle{Store: store, Session: sess, Profile: "default", Model: "zai:glm-5.1", Level: level, OutPath: filepath.Join(t.TempDir(), "bundle.zip")}).Write(context.Background())
	must(t, err)
	return path
}

func readBundleFiles(t *testing.T, path string) map[string][]byte {
	t.Helper()
	r, err := zip.OpenReader(path)
	must(t, err)
	defer r.Close()
	out := map[string][]byte{}
	for _, f := range r.File {
		rc, err := f.Open()
		must(t, err)
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		must(t, err)
		out[f.Name] = data
	}
	return out
}

func TestExportBundleProducesZip(t *testing.T) {
	store, sess := &fakeStore{}, ids.NewSessionID()
	seedTextEvents(store, sess, "hello")
	if files := readBundleFiles(t, writeBundle(t, store, sess, RedactStandard)); files["bundle.json"] == nil || files["events.jsonl"] == nil {
		t.Errorf("missing expected zip entries: %v", files)
	}
}

func TestExportPagesPastAStoreCap(t *testing.T) {
	store, sess := &fakeStore{maxPage: 3}, ids.NewSessionID()
	seedTextEvents(store, sess, "1", "2", "3", "4", "5", "6", "7")
	if got := strings.Count(string(readBundleFiles(t, writeBundle(t, store, sess, RedactStandard))["events.jsonl"]), "\n"); got != 7 {
		t.Fatalf("events.jsonl has %d events, want 7", got)
	}
}

func TestExportRefusesAStuckStore(t *testing.T) {
	store, sess := &stuckStore{}, ids.NewSessionID()
	seedTextEvents(store, sess, "x")
	e := &ExportBundle{Store: store, Session: sess, Level: RedactStandard, OutPath: filepath.Join(t.TempDir(), "b.zip")}
	done := make(chan error, 1)
	go func() { _, err := e.Write(context.Background()); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("export of a stuck store succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("export looped on a stuck store")
	}
}

func TestExportStrictReplacesPayload(t *testing.T) {
	store, sess := &fakeStore{}, ids.NewSessionID()
	seedTextEvents(store, sess, "secret")
	if body := string(readBundleFiles(t, writeBundle(t, store, sess, RedactStrict))["events.jsonl"]); strings.Contains(body, "secret") || !strings.Contains(body, `"redacted":"strict"`) {
		t.Errorf("strict export = %q", body)
	}
}

func TestExportMaintainerIncludesReport(t *testing.T) {
	store, sess := &fakeStore{}, ids.NewSessionID()
	seedTextEvents(store, sess, "AKIAEXAMPLEKEY123456 and ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa") // nosecret: fake fixture
	files := readBundleFiles(t, writeBundle(t, store, sess, RedactMaintainer))
	if body := string(files["events.jsonl"]); files["redactions.json"] == nil || strings.Contains(body, "AKIAEXAMPLEKEY123456") || !strings.Contains(body, "«redacted:aws-access-key»") { // nosecret: fake fixture
		t.Errorf("unexpected maintainer bundle: redactions=%v events=%q", files["redactions.json"] != nil, body)
	}
}

func TestDeepRedactCountsHits(t *testing.T) {
	counts := map[string]int{}
	out := applyExportRedaction(control.EventEnvelope{Payload: []byte(`{"text":"AKIAABCDEFGHIJKLMNOP me@example.com"}`)}, RedactMaintainer, counts) // nosecret: fake fixture
	if !strings.Contains(string(out.Payload), "«redacted:") || counts["aws-access-key"] != 1 || counts["email"] != 1 {
		t.Errorf("out=%s counts=%v", out.Payload, counts)
	}
}

func TestDeepRedactKeepsEventsValid(t *testing.T) {
	store, sess := &fakeStore{}, ids.NewSessionID()
	seedTextEvents(store, sess, "mail <dom@x.com> now")
	lines := strings.Split(strings.TrimSpace(string(readBundleFiles(t, writeBundle(t, store, sess, RedactMaintainer))["events.jsonl"])), "\n")
	var env control.EventEnvelope
	var td control.TextDelta
	if len(lines) != 1 || json.Unmarshal([]byte(lines[0]), &env) != nil || json.Unmarshal(env.Payload, &td) != nil || td.Text != "mail <«redacted:email»> now" {
		t.Fatalf("lines=%q td=%+v", lines, td)
	}
}

func TestExportCountsSkippedEvents(t *testing.T) {
	store, sess := &fakeStore{}, ids.NewSessionID()
	good, _ := control.EncodeEvent(1, control.TextDelta{Text: "ok"}, sess, ids.NewClientID(), time.Now())
	bad := good
	bad.ID, bad.Payload = 2, json.RawMessage(`{"text":"cut`)
	_ = store.AppendEvent(context.Background(), good)
	_ = store.AppendEvent(context.Background(), bad)
	var manifest struct {
		Skipped int `json:"skipped_events"`
	}
	if err := json.Unmarshal(readBundleFiles(t, writeBundle(t, store, sess, RedactStandard))["bundle.json"], &manifest); err != nil || manifest.Skipped != 1 {
		t.Fatalf("manifest=%+v err=%v", manifest, err)
	}
}

func TestExportZipIsOwnerOnly(t *testing.T) {
	filepermtest.AssertOwnerOnly(t, writeBundle(t, &fakeStore{}, ids.SessionID("owner-only-session"), RedactStrict), 0o600)
}

func TestExportBundleReplacesWhole(t *testing.T) {
	out := filepath.Join(t.TempDir(), "bundle.zip")
	b := &ExportBundle{Store: &fakeStore{}, Session: ids.NewSessionID(), Profile: "test", Level: RedactStrict, OutPath: out}
	_, err := b.Write(context.Background())
	must(t, err)
	filepermtest.AssertReplacesWhole(t, out, func() error { _, err := b.Write(context.Background()); return err })
	filepermtest.AssertOwnerOnly(t, out, 0o600)
}

func TestExportMaintainerRedactsHarnessToken(t *testing.T) {
	secret, err := auth.GenerateSecret()
	must(t, err)
	sess, upperHex, store := ids.NewSessionID(), strings.Repeat("ABCDEF01", 8), &fakeStore{}
	tok, err := auth.NewEncoder(secret).Encode(auth.ClaimsFor(sess, control.IdentityHuman))
	must(t, err)
	seedTextEvents(store, sess, "X-Harness-Token: "+tok+" email Alice@Example.COM hex "+upperHex) // not-a-secret: fixture token
	body := string(readBundleFiles(t, writeBundle(t, store, sess, RedactMaintainer))["events.jsonl"])
	for _, leaked := range []string{tok, "Alice@Example.COM", upperHex} {
		if strings.Contains(body, leaked) {
			t.Errorf("RedactMaintainer leaked %q in %s", leaked, body)
		}
	}
}

func TestDeepPassCoversEveryOnWritePattern(t *testing.T) {
	if len(deepPatterns) < len(secretpat.Secrets) {
		t.Fatalf("deep pass has %d patterns, fewer than %d", len(deepPatterns), len(secretpat.Secrets))
	}
	for i, p := range secretpat.Secrets {
		if deepPatterns[i].Re != p.Re || deepPatterns[i].Kind != p.Kind {
			t.Errorf("deep pattern %d is %s, want %s", i, deepPatterns[i].Kind, p.Kind)
		}
	}
	for _, secret := range []string{"gho_" + strings.Repeat("b", 30), "sk-" + strings.Repeat("e", 20), "ZAI_API_KEY=" + strings.Repeat("f", 12)} { // nosecret: fake fixture
		if out := applyExportRedaction(control.EventEnvelope{Payload: []byte("x " + secret)}, RedactMaintainer, map[string]int{}); strings.Contains(string(out.Payload), secret) {
			t.Errorf("maintainer export kept on-write secret: %q", out.Payload)
		}
	}
}

func TestExportTightensLeftoverTmp(t *testing.T) {
	out := filepath.Join(t.TempDir(), "bundle.zip")
	must(t, os.WriteFile(out+".tmp", []byte("stale"), 0o644))
	must(t, os.Chmod(out+".tmp", 0o644))
	path, err := (&ExportBundle{Store: &fakeStore{}, Session: ids.SessionID("s"), Level: RedactStrict, OutPath: out}).Write(context.Background())
	must(t, err)
	filepermtest.AssertOwnerOnly(t, path, 0o600)
}
