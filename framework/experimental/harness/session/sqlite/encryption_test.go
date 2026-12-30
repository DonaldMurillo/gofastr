package sqlite

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/internal/secretpat"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/session"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

func makeKey() []byte { k := make([]byte, 32); _, _ = rand.Read(k); return k }

func seedWeakFile(t *testing.T, path, content string) {
	t.Helper()
	must(t, os.WriteFile(path, []byte(content), 0o644))
	must(t, os.Chmod(path, 0o644))
}

func seedClosedStore(t *testing.T, open func() (*Store, error), text string) ids.SessionID {
	t.Helper()
	s, err := open()
	must(t, err)
	sess := ids.NewSessionID()
	appendEvent(t, s, sess, 1, control.TextDelta{Text: text}, time.Now(), "")
	must(t, s.CloseEncrypted())
	return sess
}

func openAtRest(path string, key []byte) func() (*Store, error) {
	return func() (*Store, error) { return OpenEncrypted(path, EncryptionAtRest, key) }
}

func assertReopenedPayload(t *testing.T, open func() (*Store, error), sess ids.SessionID, want string) {
	t.Helper()
	s, err := open()
	must(t, err)
	defer s.CloseEncrypted()
	got, err := s.EventsSince(context.Background(), sess, 0, 0)
	if err != nil || len(got) != 1 || !strings.Contains(string(got[0].Payload), want) {
		t.Fatalf("EventsSince = %+v, %v (want %q)", got, err, want)
	}
}

func TestEncryptedRoundTrip(t *testing.T) {
	path, key := filepath.Join(t.TempDir(), "sessions.db"), makeKey()
	sess := seedClosedStore(t, openAtRest(path, key), "secret-payload")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("plaintext file still present")
	}
	if _, err := os.Stat(path + ".enc"); err != nil {
		t.Fatalf(".enc missing: %v", err)
	}
	assertReopenedPayload(t, openAtRest(path, key), sess, "secret-payload")
}

func TestEncryptedWrongKeyFails(t *testing.T) {
	path, key := filepath.Join(t.TempDir(), "sessions.db"), makeKey()
	seedClosedStore(t, openAtRest(path, key), "secret")
	if _, err := OpenEncrypted(path, EncryptionAtRest, makeKey()); err == nil {
		t.Fatal("expected decrypt failure with wrong key")
	}
}

func TestEncryptedRejectsBadKeyLength(t *testing.T) {
	if _, err := OpenEncrypted(filepath.Join(t.TempDir(), "x.db"), EncryptionAtRest, []byte("too-short")); err == nil {
		t.Fatal("expected error for short key")
	}
}

func TestEncryptionNoneBehavesLikeOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	sess := seedClosedStore(t, func() (*Store, error) { return OpenEncrypted(path, EncryptionNone, makeKey()) }, "plain-payload")
	if _, err := os.Stat(path + ".enc"); !os.IsNotExist(err) {
		t.Errorf("EncryptionNone wrote .enc (stat err %v)", err)
	}
	assertReopenedPayload(t, func() (*Store, error) { return Open(path) }, sess, "plain-payload")
}

func TestEncryptedFileIsOwnerOnly(t *testing.T) {
	path, key := filepath.Join(t.TempDir(), "sessions.db"), makeKey()
	seedClosedStore(t, openAtRest(path, key), "x")
	filepermtest.AssertOwnerOnly(t, path+".enc", 0o600)
}

func TestOpenWithKEKRoundTrip(t *testing.T) {
	dbPath, kek := filepath.Join(t.TempDir(), "sessions.db"), makeKey()
	open := func() (*Store, error) { return OpenWithKEK(dbPath, kek) }
	assertReopenedPayload(t, open, seedClosedStore(t, open, "kek-protected"), "kek-protected")
}

func TestRotateKEKDoesNotRewriteDB(t *testing.T) {
	dbPath, oldKEK, newKEK := filepath.Join(t.TempDir(), "sessions.db"), makeKey(), makeKey()
	sess := seedClosedStore(t, func() (*Store, error) { return OpenWithKEK(dbPath, oldKEK) }, "rotate")
	encStat, _ := os.Stat(dbPath + ".enc")
	mtime := encStat.ModTime()
	time.Sleep(50 * time.Millisecond)
	must(t, RotateKEK(dbPath, oldKEK, newKEK))
	if s2, _ := os.Stat(dbPath + ".enc"); !s2.ModTime().Equal(mtime) {
		t.Error(".enc touched during rotation")
	}
	if d2, _ := os.Stat(dbPath + ".dek"); d2.ModTime().Equal(mtime) {
		t.Error(".dek not updated during rotation")
	}
	if _, err := OpenWithKEK(dbPath, oldKEK); err == nil {
		t.Error("old KEK should fail")
	}
	assertReopenedPayload(t, func() (*Store, error) { return OpenWithKEK(dbPath, newKEK) }, sess, "rotate")
}

func TestExportImportDEK(t *testing.T) {
	dir, kek, recipient := t.TempDir(), makeKey(), makeKey()
	dbPath, exportPath := filepath.Join(dir, "sessions.db"), filepath.Join(dir, "export.json")
	sess := seedClosedStore(t, func() (*Store, error) { return OpenWithKEK(dbPath, kek) }, "exported")
	must(t, ExportDEK(dbPath, kek, recipient, exportPath))
	newDB, newKEK := filepath.Join(t.TempDir(), "sessions.db"), makeKey()
	must(t, os.Rename(dbPath+".enc", newDB+".enc"))
	must(t, ImportDEK(newDB, exportPath, recipient, newKEK))
	assertReopenedPayload(t, func() (*Store, error) { return OpenWithKEK(newDB, newKEK) }, sess, "exported")
}

func TestDEKWritersRefuseAKeyThatCannotUnwrap(t *testing.T) {
	dir, kek, recipient := t.TempDir(), makeKey(), makeKey()
	dbPath, out := filepath.Join(dir, "sessions.db"), filepath.Join(dir, "export.dek")
	_, _, err := LoadOrCreateDEK(dbPath, kek)
	must(t, err)
	if err := RotateKEK(dbPath, kek, kek[:16]); err == nil {
		t.Error("RotateKEK accepted 16-byte KEK")
	}
	_, _, err = LoadOrCreateDEK(dbPath, kek)
	must(t, err)
	must(t, ExportDEK(dbPath, kek, recipient, out))
	if err := ImportDEK(filepath.Join(dir, "other.db"), out, recipient, kek[:16]); err == nil {
		t.Error("ImportDEK accepted 16-byte local KEK")
	}
}

func TestLoadOrCreateDEKCreatesOnlyWhenMissing(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "sessions.db")
	header := dbPath + ".dek"
	if err := os.Symlink(filepath.Base(header), header); err != nil {
		t.Skipf("symlink: %v", err)
	}
	if _, err := os.ReadFile(header); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("unexpected self-loop read err: %v", err)
	}
	if _, _, err := LoadOrCreateDEK(dbPath, makeKey()); err == nil {
		t.Fatal("LoadOrCreateDEK overwrote unreadable header")
	}
	if fi, err := os.Lstat(header); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("header replaced: %v, %v", fi, err)
	}
	_, _, err := LoadOrCreateDEK(filepath.Join(dir, "fresh.db"), makeKey())
	must(t, err)
}

func TestExportDEKRedOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	dir := t.TempDir()
	outPath := filepath.Join(dir, "exported.dek")
	seedWeakFile(t, outPath, "stale export\n")
	must(t, ExportDEK(filepath.Join(dir, "sessions.db"), makeKey(), makeKey(), outPath))
	if body, err := os.ReadFile(outPath); err != nil || !strings.Contains(string(body), "exported-for-recipient") {
		t.Fatalf("export body err=%v content=%q", err, body)
	}
	filepermtest.AssertOwnerOnly(t, outPath, 0o600)
}

func TestDecryptRedOwnerOnlyAtomic(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	path, key := filepath.Join(t.TempDir(), "sessions.db"), makeKey()
	seedClosedStore(t, openAtRest(path, key), "secret-payload")
	seedWeakFile(t, path, "stale plaintext\n")
	s2, err := OpenEncrypted(path, EncryptionAtRest, key)
	must(t, err)
	defer s2.CloseEncrypted()
	if body, err := os.ReadFile(path); err != nil || !bytes.HasPrefix(body, []byte("SQLite format 3")) {
		t.Fatalf("decrypted plaintext err=%v head=%q", err, body[:min(len(body), 32)])
	}
	filepermtest.AssertOwnerOnly(t, path, 0o600)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "sessions.db"))
	must(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func appendEvent(t *testing.T, s *Store, sess ids.SessionID, id uint64, ev control.Event, ts time.Time, subAgent string) {
	t.Helper()
	env, err := control.EncodeEvent(id, ev, sess, ids.NewClientID(), ts)
	must(t, err)
	env.SubAgent = subAgent
	must(t, s.AppendEvent(context.Background(), env))
}

func appendTextDelta(t *testing.T, s *Store, text string) string {
	t.Helper()
	sess := ids.NewSessionID()
	appendEvent(t, s, sess, 1, control.TextDelta{Text: text}, time.Now(), "")
	got, err := s.EventsSince(context.Background(), sess, 0, 0)
	if err != nil || len(got) == 0 {
		t.Fatalf("EventsSince err=%v len=%d", err, len(got))
	}
	return string(got[0].Payload)
}

func turnEv(text string) control.TurnStarted {
	return control.TurnStarted{Turn: 1, Originator: ids.NewClientID(), Content: []control.ContentBlock{{Type: "text", Text: text}}}
}

func TestAppendAndQuery(t *testing.T) {
	s, sess, ctx := newStore(t), ids.NewSessionID(), context.Background()
	for i := uint64(1); i <= 5; i++ {
		appendEvent(t, s, sess, i, control.TextDelta{Text: "chunk"}, time.Now(), "")
	}
	if got, err := s.EventsSince(ctx, sess, 0, 0); err != nil || len(got) != 5 {
		t.Fatalf("EventsSince(0) = %d, %v", len(got), err)
	}
	if mid, err := s.EventsSince(ctx, sess, 2, 0); err != nil || len(mid) != 3 || mid[0].ID != 3 {
		t.Errorf("mid resume = %+v, %v", mid, err)
	}
}

func TestRedactionOnAppend(t *testing.T) {
	if payload := appendTextDelta(t, newStore(t), "secret: AKIAABCDEFGHIJKLMNOP and ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"); !strings.Contains(payload, "«redacted:aws-access-key»") || !strings.Contains(payload, "«redacted:github-pat»") { // nosecret: fake fixture
		t.Errorf("not redacted: %s", payload)
	}
}

func TestIntentOutcomeLedger(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	intent := session.ToolIntent{CallID: ids.NewCallID(), LogID: ids.NewLogID(), Tool: "Bash", ArgsHash: HashArgs([]byte(`{"cmd":"ls"}`)), Mutating: true, StartedAt: time.Now()}
	must(t, s.RecordToolIntent(ctx, intent))
	if orphans, err := s.OrphanIntents(ctx, ids.NewSessionID()); err != nil || len(orphans) != 1 || orphans[0].CallID != intent.CallID {
		t.Fatalf("orphans = %+v, %v", orphans, err)
	}
	must(t, s.RecordToolOutcome(ctx, session.ToolOutcome{CallID: intent.CallID, Outcome: "ok", CompletedAt: time.Now()}))
	if orphans, _ := s.OrphanIntents(ctx, ids.NewSessionID()); len(orphans) != 0 {
		t.Fatalf("expected no orphans: %+v", orphans)
	}
}

func TestRetention(t *testing.T) {
	s, sess, ctx := newStore(t), ids.NewSessionID(), context.Background()
	appendEvent(t, s, sess, 1, control.TextDelta{Text: "old"}, time.Now().Add(-48*time.Hour), "")
	appendEvent(t, s, sess, 2, control.TextDelta{Text: "fresh"}, time.Now(), "")
	if rows, err := s.ApplyRetention(ctx, 24*time.Hour); err != nil || rows != 1 {
		t.Fatalf("retention rows=%d err=%v", rows, err)
	}
	if got, _ := s.EventsSince(ctx, sess, 0, 0); len(got) != 2 || !strings.Contains(string(got[0].Payload), "«ttl-expired»") || !strings.Contains(string(got[1].Payload), "fresh") {
		t.Fatalf("got = %+v", got)
	}
}

func TestReopenPreservesData(t *testing.T) {
	path, sess := filepath.Join(t.TempDir(), "sessions.db"), ids.NewSessionID()
	s, err := Open(path)
	must(t, err)
	appendEvent(t, s, sess, 1, control.TextDelta{Text: "hello"}, time.Now(), "")
	_ = s.Close()
	s2, err := Open(path)
	must(t, err)
	defer s2.Close()
	got, _ := s2.EventsSince(context.Background(), sess, 0, 0)
	var msg control.TextDelta
	if len(got) != 1 || json.Unmarshal(got[0].Payload, &msg) != nil || msg.Text != "hello" {
		t.Fatalf("reopened = %+v (%q)", got, msg.Text)
	}
}

func TestListPastSessions(t *testing.T) {
	s, ctx, sessA, sessB := newStore(t), context.Background(), ids.NewSessionID(), ids.NewSessionID()
	appendEvent(t, s, sessA, 1, turnEv("first session prompt"), time.Now().Add(-2*time.Hour), "")
	appendEvent(t, s, sessA, 2, control.TextDelta{Text: "ok"}, time.Now().Add(-time.Hour), "")
	appendEvent(t, s, sessA, 3, control.TextDelta{Text: "ok"}, time.Now().Add(-time.Hour), "")
	appendEvent(t, s, sessB, 1, turnEv("second session"), time.Now(), "")
	if got, err := s.ListPastSessions(ctx, 0, nil); err != nil || len(got) != 2 || got[0].SessionID != sessB || got[0].EventCount != 1 || got[1].EventCount != 3 || got[1].FirstMessage != "first session prompt" {
		t.Fatalf("got = %+v, %v", got, err)
	}
}

func TestListPastSessionsOnlyBeforeLimit(t *testing.T) {
	s, ctx, base := newStore(t), context.Background(), time.Now()
	var all []ids.SessionID
	for i := range 55 {
		sess := ids.NewSessionID()
		all = append(all, sess)
		appendEvent(t, s, sess, 1, control.TextDelta{Text: "x"}, base.Add(time.Duration(i)*time.Second), "")
	}
	if got, err := s.ListPastSessions(ctx, 3, []ids.SessionID{all[0]}); err != nil || len(got) != 1 || got[0].SessionID != all[0] {
		t.Errorf("only=[oldest], limit=3 = %v, %v", got, err)
	}
	if got, _ := s.ListPastSessions(ctx, 0, nil); len(got) != 55 {
		t.Errorf("limit=0 returned %d rows, want 55", len(got))
	}
}

func TestListPastSessions_LimitRespected(t *testing.T) {
	s := newStore(t)
	for i := range 5 {
		appendEvent(t, s, ids.NewSessionID(), 1, control.TextDelta{Text: "x"}, time.Now().Add(time.Duration(i)*time.Second), "")
	}
	if got, _ := s.ListPastSessions(context.Background(), 3, nil); len(got) != 3 {
		t.Errorf("limit=3 returned %d rows", len(got))
	}
}

func TestFirstMessageSkipsSubAgentTurns(t *testing.T) {
	s, sess := newStore(t), ids.NewSessionID()
	appendEvent(t, s, sess, 1, turnEv("sub-agent brief"), time.Now(), "researcher")
	appendEvent(t, s, sess, 2, turnEv("user prompt"), time.Now(), "")
	if got, err := s.ListPastSessions(context.Background(), 0, nil); err != nil || len(got) != 1 || got[0].FirstMessage != "user prompt" {
		t.Fatalf("got = %+v, %v", got, err)
	}
}

func TestSubAgentTagRoundTrips(t *testing.T) {
	s, sess := newStore(t), ids.NewSessionID()
	appendEvent(t, s, sess, 1, control.TextDelta{Text: "x"}, time.Now(), "client_sub")
	if got, err := s.EventsSince(context.Background(), sess, 0, 0); err != nil || len(got) != 1 || got[0].SubAgent != "client_sub" {
		t.Fatalf("got = %+v, %v", got, err)
	}
}

func TestOpenAddsSubAgentColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	db, err := sql.Open("sqlite3", path)
	must(t, err)
	_, err = db.Exec(`CREATE TABLE events (id INTEGER NOT NULL, session TEXT NOT NULL, log_id TEXT, kind TEXT NOT NULL, originator TEXT, ts TEXT NOT NULL, payload TEXT NOT NULL, PRIMARY KEY (session, id))`)
	_ = db.Close()
	must(t, err)
	s, err := Open(path)
	must(t, err)
	defer s.Close()
	appendEvent(t, s, ids.NewSessionID(), 1, control.TextDelta{Text: "x"}, time.Now(), "client_sub")
}

func TestExportHoldsEveryEvent(t *testing.T) {
	s, sess := newStore(t), ids.NewSessionID()
	_, _ = s.db.Exec(`PRAGMA synchronous = OFF`)
	const n = 10_050
	for i := uint64(1); i <= n; i++ {
		appendEvent(t, s, sess, i, control.TextDelta{Text: "x"}, time.Now(), "")
	}
	path, err := (&session.ExportBundle{Store: s, Session: sess, Level: session.RedactStandard, OutPath: filepath.Join(t.TempDir(), "bundle.zip")}).Write(context.Background())
	must(t, err)
	if lines := countZipLines(t, path, "events.jsonl"); lines != n {
		t.Fatalf("events.jsonl has %d events, want %d", lines, n)
	}
}

func countZipLines(t *testing.T, zipPath, name string) int {
	t.Helper()
	r, err := zip.OpenReader(zipPath)
	must(t, err)
	defer r.Close()
	for _, f := range r.File {
		if f.Name != name {
			continue
		}
		rc, err := f.Open()
		must(t, err)
		defer rc.Close()
		lines, sc := 0, bufio.NewScanner(rc)
		for sc.Scan() {
			lines++
		}
		must(t, sc.Err())
		return lines
	}
	t.Fatalf("bundle has no %s", name)
	return 0
}

func TestRecordAttemptAndQuery(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	must(t, s.EnsureAttemptsSchema(ctx))
	if id, err := s.RecordAttempt(ctx, ProviderAttempt{
		Session: "sess_a", Turn: 3, Provider: "openrouter", Model: "claude", RequestID: "req-123",
		StartedAt: time.Now().Add(-time.Second), EndedAt: time.Now(), TerminatedReason: "complete", InputTokens: 100, OutputTokens: 40, EstimatedUSD: 0.01,
	}); err != nil || id == 0 {
		t.Fatalf("RecordAttempt id=%d err=%v", id, err)
	}
	if got, err := s.AttemptsForTurn(ctx, "sess_a", 3); err != nil || len(got) != 1 || got[0].EstimatedUSD != 0.01 {
		t.Errorf("got = %+v, %v", got, err)
	}
}

type stubFetcher struct{ usd float64 }

func (stubFetcher) Name() string { return "openrouter" }
func (s stubFetcher) FetchUsageUSD(context.Context, time.Time, time.Time) (float64, error) {
	return s.usd, nil
}

func TestReconcileNow(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	must(t, s.EnsureAttemptsSchema(ctx))
	_, err := s.RecordAttempt(ctx, ProviderAttempt{Session: "sess", Turn: 1, Provider: "openrouter", Model: "claude", StartedAt: time.Now().Add(-time.Hour), EndedAt: time.Now().Add(-30 * time.Minute), TerminatedReason: "complete", EstimatedUSD: 0.05})
	must(t, err)
	if r, err := s.ReconcileNow(ctx, stubFetcher{usd: 0.07}, 2*time.Hour); err != nil || r.UpstreamUSD != 0.07 || math.Abs(r.LocalUSD-0.05) > 1e-9 || math.Abs(r.VarianceUSD-0.02) > 1e-9 {
		t.Fatalf("reconciliation = %+v, %v", r, err)
	}
}

func TestAttemptsAndLedgerAgreeOnCost(t *testing.T) {
	s, ctx, start := newStore(t), context.Background(), time.Now().Add(-time.Minute)
	must(t, s.EnsureAttemptsSchema(ctx))
	ledger, err := OpenCostLedger(filepath.Join(t.TempDir(), "cost-ledger.db"))
	must(t, err)
	defer ledger.Close()
	for i, a := range []ProviderAttempt{
		{Session: "s1", Provider: "openrouter", Model: "m1", InputTokens: 100, OutputTokens: 20, CacheReadTokens: 5, EstimatedUSD: 0.0125},
		{Session: "s1", Provider: "openrouter", Model: "m2", InputTokens: 7, OutputTokens: 3, EstimatedUSD: 0.5},
		{Session: "s2", Provider: "zai", Model: "glm", InputTokens: 1, OutputTokens: 1, CacheWriteTokens: 2, EstimatedUSD: 1.75},
		{Session: "s2", Provider: "zai", Model: "glm"},
	} {
		a.Turn, a.StartedAt, a.EndedAt, a.TerminatedReason = i, time.Now(), time.Now(), "stop"
		_, err := s.RecordAttempt(ctx, a)
		must(t, err)
		must(t, ledger.Record(ctx, a.Session, a.Provider, a.Model, a.InputTokens, a.OutputTokens, a.CacheReadTokens+a.CacheWriteTokens, a.EstimatedUSD))
	}
	byProvider, err := ledger.CostByProvider(ctx, start)
	must(t, err)
	for _, provider := range []string{"openrouter", "zai", "absent"} {
		if local, err := s.LocalCostInPeriod(ctx, provider, start, time.Now().Add(time.Minute)); err != nil || math.Abs(local-byProvider[provider]) > 1e-9 {
			t.Errorf("%s: local=%v ledger=%v err=%v", provider, local, byProvider[provider], err)
		}
	}
}

func TestDropMetadata(t *testing.T) {
	s, sess, ctx := newStore(t), ids.NewSessionID(), context.Background()
	appendEvent(t, s, sess, 1, control.TextDelta{Text: "old"}, time.Now().Add(-200*24*time.Hour), "")
	appendEvent(t, s, sess, 2, control.TextDelta{Text: "fresh"}, time.Now(), "")
	if dropped, err := s.DropMetadata(ctx, 180*24*time.Hour, nil); err != nil || dropped != 1 {
		t.Fatalf("dropped=%d err=%v", dropped, err)
	}
	if got, _ := s.EventsSince(ctx, sess, 0, 0); len(got) != 1 {
		t.Errorf("remaining = %d, want 1", len(got))
	}
}

func TestDropMetadataExemptsPinnedSessions(t *testing.T) {
	s, sess := newStore(t), ids.NewSessionID()
	appendEvent(t, s, sess, 1, control.TextDelta{Text: "pinned"}, time.Now().Add(-200*24*time.Hour), "")
	if dropped, err := s.DropMetadata(context.Background(), 180*24*time.Hour, []string{string(sess)}); err != nil || dropped != 0 {
		t.Errorf("dropped=%d err=%v", dropped, err)
	}
}

func TestMonthlyRolloverOpensFile(t *testing.T) {
	m, err := NewMonthlyRollover(t.TempDir())
	must(t, err)
	defer m.Close()
	if store, err := m.Current(); err != nil || store == nil {
		t.Fatalf("Current = %v, %v", store, err)
	}
	if archives, _ := m.ListArchives(); len(archives) != 1 {
		t.Errorf("archives = %v, want 1", archives)
	}
}

func TestCostLedger(t *testing.T) {
	c, err := OpenCostLedger(filepath.Join(t.TempDir(), "cost.db"))
	must(t, err)
	defer c.Close()
	ctx := context.Background()
	must(t, c.Record(ctx, "sess_a", "zai", "glm-5.1", 100, 50, 0, 0.001))
	must(t, c.Record(ctx, "sess_b", "openrouter", "claude", 200, 80, 10, 0.02))
	if byP, err := c.CostByProvider(ctx, time.Now().Add(-time.Hour)); err != nil || byP["zai"] != 0.001 || byP["openrouter"] != 0.02 {
		t.Errorf("provider totals = %v, %v", byP, err)
	}
	if byS, err := c.CostBySession(ctx, time.Now().Add(-time.Hour)); err != nil || byS["sess_a"] != 0.001 || byS["sess_b"] != 0.02 {
		t.Errorf("session totals = %v, %v", byS, err)
	}
}

func TestCostLedgerOwnerOnlyModes(t *testing.T) {
	ledgerPath := filepath.Join(t.TempDir(), "ledger", "cost.db")
	c, err := OpenCostLedger(ledgerPath)
	must(t, err)
	defer c.Close()
	must(t, c.Record(context.Background(), "mode-session", "zai", "glm-5.2", 10, 20, 0, 0.01))
	filepermtest.AssertOwnerOnly(t, filepath.Dir(ledgerPath), 0o700)
	filepermtest.AssertOwnerOnly(t, ledgerPath, 0o600)
	for _, p := range []string{ledgerPath + "-wal", ledgerPath + "-shm"} {
		if _, err := os.Stat(p); err == nil {
			filepermtest.AssertOwnerAccess(t, p, 0o600)
		}
	}
}

func TestSessionsDBRedOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	dir := t.TempDir()
	probe := filepath.Join(dir, "umask-probe")
	must(t, os.WriteFile(probe, nil, 0o666))
	if pi, err := os.Stat(probe); err != nil || pi.Mode().Perm()&0o077 == 0 {
		t.Skip("environment umask masks group/world bits")
	}
	path := filepath.Join(dir, "s.db")
	s, err := Open(path)
	must(t, err)
	defer s.Close()
	appendEvent(t, s, ids.NewSessionID(), 1, control.TextDelta{Text: "session transcript body"}, time.Now(), "")
	for _, p := range []string{path, path + "-wal"} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s stat=%v err=%v, want owner-only", p, fi, err)
		}
	}
	ledgerPath := filepath.Join(dir, "cost.db")
	ledger, err := OpenCostLedger(ledgerPath)
	must(t, err)
	defer ledger.Close()
	filepermtest.AssertOwnerOnly(t, ledgerPath, 0o600)
}

func assertSecretsRedacted(t *testing.T, cases []struct{ name, in, keep string }) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if payload := appendTextDelta(t, newStore(t), tc.in); strings.Contains(payload, tc.keep) {
				t.Errorf("secret survived redaction: payload=%s", payload)
			}
		})
	}
}

func TestProviderKeyRedaction(t *testing.T) {
	assertSecretsRedacted(t, []struct{ name, in, keep string }{
		{"openrouter sk-or key", "OPENROUTER_API_KEY=sk-or-v1-0123456789abcdef0123456789abcdef0123456789abcdef", "sk-or-v1-0123456789abcdef"},
		{"anthropic sk-ant key", "export ANTHROPIC_API_KEY=sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "sk-ant-api03-AAAAAAAA"},
		{"zai assignment without sk prefix", "ZAI_API_KEY=4f8c2a1be9d7406fbc3a90fd11e2.aBcDeFgHiJkLmNoP", "4f8c2a1be9d7406fbc3a90fd11e2.aBcDeFgHiJkLmNoP"},
		{"generic secret assignment", "FOO_SECRET=hunter2hunter2hunter2hunter2xx", "hunter2hunter2hunter2hunter2xx"},
	})
	t.Run("benign assignment preserved", func(t *testing.T) {
		if payload := appendTextDelta(t, newStore(t), "PATH=/usr/local/bin"); !strings.Contains(payload, "/usr/local/bin") {
			t.Errorf("benign value clobbered: %s", payload)
		}
	})
}

func TestStoredSecretFormatsRedactedAtPersist(t *testing.T) {
	assertSecretsRedacted(t, []struct{ name, in, keep string }{
		{"aws access key", "aws_access_key_id = AKIAIOSFODNN7EXAMPLE", "AKIAIOSFODNN7EXAMPLE"}, // not-a-secret: synthetic fixture
		{"aws session key", "creds: ASIAIOSFODNN7EXAMPLE token", "ASIAIOSFODNN7EXAMPLE"},
		{"github classic pat", "GITHUB_TOKEN=ghp_0123456789abcdefghijklmnopqrstuvwxyzABCD", "ghp_0123456789abcdefghijklmnopqrstuvwxyzABCD"}, // not-a-secret: synthetic fixture
		{"github oauth token", "gho_0123456789abcdefghijklmnopqrstuvwxyzABC", "gho_0123456789abcdefghijklmnopqrstuvwxyzABC"},                // not-a-secret: synthetic fixture
		{"github fine-grained pat", "github_pat_11AAAAAAA0aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "github_pat_11AAAAAAA0aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{"bearer header", "Authorization: Bearer dGhpcyBpcyBhIHNlY3JldCB0b2tlbg==", "dGhpcyBpcyBhIHNlY3JldCB0b2tlbg=="},
		{"jwt triple", "id_token: eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N", "dozjgNryP4J3jVmNHl0w5N"}, // not-a-secret: synthetic fixture
	})
}

func TestHarnessKeyMaterialRedactedAtPersist(t *testing.T) {
	assertSecretsRedacted(t, []struct{ name, in, keep string }{
		{"passphrase", "GOFASTR_HARNESS_PASSPHRASE=correct-horse-battery-staple", "correct-horse-battery-staple"},
		{"machine key", "GOFASTR_HARNESS_MACHINE_KEY=8f14e45fceea167a5a36dedd4bea2543", "8f14e45fceea167a5a36dedd4bea2543"},
		{"environ block", "HOME=/root\x00GOFASTR_HARNESS_PASSPHRASE=correct-horse-battery-staple\x00PATH=/bin", "correct-horse-battery-staple"},
	})
}

func TestPEMKeyMaterialRedactedAtPersist(t *testing.T) {
	pem := "-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEAx1yQGcXVpZXI0ISEhISEhISEhISEhISEhISEhISEh\nkQ2h5Y9eZv7tG6fJ3n2cB8xW4vLpM1sK9dR7uT0eY5oP3iF8aD6sH4gU\n-----END RSA PRIVATE KEY-----" // not-a-secret: synthetic fixture
	payload := appendTextDelta(t, newStore(t), pem)
	for _, frag := range []string{"MIIEpAIBAAKCAQEAx1yQGcXVpZXI0ISEh", "kQ2h5Y9eZv7tG6fJ3n2cB8xW4vLpM1sK9dR7uT0eY5oP3iF8aD6sH4gU", "-----END RSA PRIVATE KEY-----"} {
		if strings.Contains(payload, frag) {
			t.Errorf("PEM material survived: %s", payload)
		}
	}
	if !strings.Contains(payload, "«redacted") {
		t.Errorf("missing redaction marker: %s", payload)
	}
}

func TestRedactedPayloadStaysDecodable(t *testing.T) {
	for _, shape := range []string{
		`OPENROUTER_API_KEY="sk-or-v1-0123456789abcdef0123456789abcdef"`, // not-a-secret: synthetic fixture
		`ZAI_API_KEY='4f8c2a1be9d7406fbc3a90fd11e2.aBcDeFgHiJkLmNoP'`,    // not-a-secret: synthetic fixture
		"Authorization: Bearer dGhpcyBpcyBhIHNlY3JldCB0b2tlbg== trailing",
		"-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEAx1yQ\n-----END RSA PRIVATE KEY-----",              // not-a-secret: synthetic fixture
		"id_token: eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N", // not-a-secret: synthetic fixture
	} {
		if payload := appendTextDelta(t, newStore(t), shape); !json.Valid([]byte(payload)) {
			t.Errorf("redaction corrupted JSON: %s", payload)
		}
	}
}

func TestRedactKeepsPayloadValidJSON(t *testing.T) {
	for _, tc := range []struct{ in, secret string }{
		{"ZAI_API_KEY=4f8cAbCdEfNoP", "4f8cAbCdEfNoP"},
		{`ZAI_API_KEY="4f8cAbCdEfNoPq" next`, "4f8cAbCdEfNoPq"}, // not-a-secret: redactor fixture
		{"line\nFOO_TOKEN=abcdef123456", "abcdef123456"},
	} {
		payload := appendTextDelta(t, newStore(t), tc.in)
		var got struct{ Text string }
		if !json.Valid([]byte(payload)) || json.Unmarshal([]byte(payload), &got) != nil || strings.Contains(got.Text, tc.secret) || !strings.Contains(got.Text, "«redacted:secret-assignment»") {
			t.Errorf("unexpected payload=%s text=%q", payload, got.Text)
		}
	}
}

func TestSecretKeyedJSONValueRedactedAtPersist(t *testing.T) {
	const secret = "4f8c2a1be9d7406fbc3a90fd11e2.aBcDeFgHiJkLmNoP"
	args, _ := json.Marshal(map[string]any{"cmd": "./deploy.sh", "env": map[string]string{"ZAI_API_KEY": secret, "REGION": "eu-west-1"}})
	s, sess := newStore(t), ids.NewSessionID()
	appendEvent(t, s, sess, 1, control.ToolCallStarted{CallID: ids.NewCallID(), Tool: "Bash", Args: args, Mutating: true}, time.Now(), "")
	got, err := s.EventsSince(context.Background(), sess, 0, 0)
	if err != nil || len(got) != 1 || strings.Contains(string(got[0].Payload), secret) || !strings.Contains(string(got[0].Payload), "eu-west-1") || !json.Valid(got[0].Payload) {
		t.Fatalf("unexpected result: got=%+v err=%v", got, err)
	}
}

func TestBareProviderKeyRedacted(t *testing.T) {
	key := "sk-ant-api03-" + strings.Repeat("Q", 32) // not-a-secret: synthetic fixture
	if payload := appendTextDelta(t, newStore(t), "the key is "+key+" ok"); strings.Contains(payload, key) {
		t.Errorf("bare provider key stored: %s", payload)
	}
}

func TestDefaultRedactorIsTheSharedList(t *testing.T) {
	for _, in := range []string{
		"key AKIAABCDEFGHIJKLMNOP here",                                         // nosecret: fake fixture
		"gho_" + strings.Repeat("b", 30) + " and sk-" + strings.Repeat("e", 20), // nosecret: fake fixture
		"export ZAI_API_KEY='" + strings.Repeat("f", 12) + "'",                  // nosecret: fake fixture
		"-----BEGIN RSA PRIVATE KEY-----\nMIIx\n-----END RSA PRIVATE KEY-----",  // nosecret: fake fixture
		"nothing secret",
	} {
		if got, want := (DefaultRedactor{}).Redact(in), secretpat.Redact(in, secretpat.Secrets, nil); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestKeyOperationsNameTheKeyOrFileThatIsWrong(t *testing.T) {
	dir, kek, recipient := t.TempDir(), makeKey(), makeKey()
	dbPath, out := filepath.Join(dir, "sessions.db"), filepath.Join(dir, "export.dek")
	garbled, future, stub := filepath.Join(dir, "garbled.dek"), filepath.Join(dir, "future.dek"), filepath.Join(dir, "stub.db")
	_, _, err := LoadOrCreateDEK(dbPath, kek)
	must(t, err)
	must(t, ExportDEK(dbPath, kek, recipient, out))
	must(t, os.WriteFile(garbled, []byte("not a header"), 0o600))
	must(t, os.WriteFile(future, []byte(`{"version":2}`), 0o600))
	must(t, os.WriteFile(stub+".enc", []byte("short"), 0o600))
	shortNonce, noNonce, damaged := filepath.Join(dir, "short.dek"), filepath.Join(dir, "bare.dek"), filepath.Join(dir, "damaged.db")
	must(t, os.WriteFile(shortNonce, []byte(`{"version":1,"nonce":"AAAA","wrapped":"AAAA"}`), 0o600))
	must(t, os.WriteFile(noNonce, []byte(`{"version":1}`), 0o600))
	must(t, os.WriteFile(damaged+".dek", []byte(`{"version":1,"nonce":"AAAA","wrapped":"AAAA"}`), 0o600))
	for _, tc := range []struct {
		name string
		run  func() error
		want string
	}{
		{"short KEK", func() error { _, _, err := LoadOrCreateDEK(dbPath, kek[:16]); return err }, "sqlite: KEK must be 32 bytes"},
		{"rotate from a short KEK", func() error { return RotateKEK(dbPath, kek[:16], makeKey()) }, "sqlite: KEK must be 32 bytes"},
		{"rotate from the wrong KEK", func() error { return RotateKEK(dbPath, makeKey(), makeKey()) }, "message authentication failed"},
		{"export to a short recipient key", func() error { return ExportDEK(dbPath, kek, recipient[:8], out) }, "sqlite: recipient key must be 32 bytes"},
		{"export under the wrong KEK", func() error { return ExportDEK(dbPath, makeKey(), recipient, out) }, "message authentication failed"},
		{"import a missing file", func() error { return ImportDEK(dbPath, filepath.Join(dir, "absent.dek"), recipient, kek) }, "absent.dek"},
		{"import with the wrong recipient key", func() error { return ImportDEK(dbPath, out, makeKey(), kek) }, "sqlite: ImportDEK unwrap: cipher: message authentication failed"},
		{"import a file that is no header", func() error { return ImportDEK(dbPath, garbled, recipient, kek) }, "sqlite: ImportDEK unwrap: invalid character"},
		{"import a newer header", func() error { return ImportDEK(dbPath, future, recipient, kek) }, "sqlite: DEK header version 2 not supported"},
		{"import a header with a short nonce", func() error { return ImportDEK(dbPath, shortNonce, recipient, kek) }, "sqlite: ImportDEK unwrap: sqlite: nonce is 3 bytes, want 12"},
		{"import a header with no nonce", func() error { return ImportDEK(dbPath, noNonce, recipient, kek) }, "sqlite: ImportDEK unwrap: sqlite: nonce is 0 bytes, want 12"},
		{"load a header with a short nonce", func() error { _, _, err := LoadOrCreateDEK(damaged, kek); return err }, "sqlite: nonce is 3 bytes, want 12"},
		{"rotate a header with a short nonce", func() error { return RotateKEK(damaged, kek, makeKey()) }, "sqlite: nonce is 3 bytes, want 12"},
		{"export a header with a short nonce", func() error { return ExportDEK(damaged, kek, recipient, out) }, "sqlite: nonce is 3 bytes, want 12"},
		{"open under a header with a short nonce", func() error { _, err := OpenWithKEK(damaged, kek); return err }, "sqlite: nonce is 3 bytes, want 12"},
		{"unknown mode", func() error { _, err := OpenEncrypted(stub, EncryptionMode(9), kek); return err }, "sqlite: unknown encryption mode 9"},
		{"truncated ciphertext", func() error { _, err := OpenEncrypted(stub, EncryptionAtRest, kek); return err }, "stub.db.enc: sqlite: encrypted file too short"},
	} {
		if err := tc.run(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one holding %q", tc.name, err, tc.want)
		}
	}
	dek, _, err := LoadOrCreateDEK(dbPath, kek)
	if err != nil || len(dek) != 32 {
		t.Errorf("after every refusal the KEK unwraps %d bytes, %v", len(dek), err)
	}
	for _, db := range []string{stub, damaged} {
		if _, err := os.Stat(db); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a refused open left %s behind: %v", filepath.Base(db), err)
		}
	}
}
