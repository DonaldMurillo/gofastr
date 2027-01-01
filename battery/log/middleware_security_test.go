package log

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/devmode"
	"github.com/DonaldMurillo/gofastr/internal/outputtest"
	"golang.org/x/term"
)

func TestAccessMiddlewareLogsRequest(t *testing.T) {
	sink := &memSink{}
	logger := slog.New(newFanoutHandler([]Sink{sink}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h := accessMiddleware(logger, false)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte("ok"))
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/things", nil))
	lines := sink.lines()
	mustIf(t, len(lines) != 1, "want 1 entry, got %d", len(lines))
	var got map[string]any
	mustNoErr(t, json.Unmarshal(lines[0], &got))
	mustIf(t, got["msg"] != "http.access" || got["status"].(float64) != 201 || got["bytes"].(float64) != 2 || got["method"] != "GET" || got["path"] != "/things", "got = %v", got)
}

func TestRecoveryMiddlewareLogsPanic(t *testing.T) {
	sink := &memSink{}
	logger := slog.New(newFanoutHandler([]Sink{sink}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h := recoveryMiddleware(SlogErrorReporter{Logger: logger})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	lines := sink.lines()
	mustIf(t, rec.Code != 500 || len(lines) != 1, "code=%d lines=%d", rec.Code, len(lines))
	mustIf(t, !bytes.Contains(lines[0], []byte("http.panic")) || !bytes.Contains(lines[0], []byte("boom")), "line = %s", lines[0])
}

func TestAccessLogKeepsStatusAfterHints(t *testing.T) {
	sink := &memSink{}
	logger := slog.New(newFanoutHandler([]Sink{sink}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	srv := httptest.NewServer(accessMiddleware(logger, false)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "ok")
	})))
	t.Cleanup(srv.Close)
	resp, err := srv.Client().Get(srv.URL + "/things")
	mustNoErr(t, err)
	resp.Body.Close()
	mustIf(t, resp.StatusCode != http.StatusCreated, "client got %d, want 201", resp.StatusCode)
	lines := sink.lines()
	mustIf(t, len(lines) != 1, "want 1 entry, got %d", len(lines))
	var got map[string]any
	mustNoErr(t, json.Unmarshal(lines[0], &got))
	mustIf(t, got["status"] != float64(http.StatusCreated), "logged status = %v", got["status"])
}

type sendfileRecorder struct {
	*httptest.ResponseRecorder
	readFrom bool
}

func (r *sendfileRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.readFrom = true
	return io.Copy(r.ResponseRecorder, src)
}

type failingFlushWriter struct{ http.ResponseWriter }

func (failingFlushWriter) FlushError() error { return io.ErrClosedPipe }

func TestAccessWriterLatchesOnFlush(t *testing.T) {
	rw := &countingResponseWriter{ResponseWriter: httptest.NewRecorder(), status: http.StatusOK}
	rw.Flush()
	rw.WriteHeader(http.StatusInternalServerError)
	mustIf(t, rw.status != http.StatusOK, "logged status %d after flush, want 200", rw.status)
}

func TestAccessWriterReportsFlushError(t *testing.T) {
	rw := &countingResponseWriter{ResponseWriter: failingFlushWriter{httptest.NewRecorder()}, status: http.StatusOK}
	mustIf(t, !errors.Is(rw.FlushError(), io.ErrClosedPipe), "FlushError want io.ErrClosedPipe")
	rw.WriteHeader(http.StatusInternalServerError)
	mustIf(t, rw.status != http.StatusOK, "logged status %d after failed flush, want 200", rw.status)
}

func TestAccessWriterKeepsReadFrom(t *testing.T) {
	inner := &sendfileRecorder{ResponseRecorder: httptest.NewRecorder()}
	rw := &countingResponseWriter{ResponseWriter: inner, status: http.StatusOK}
	const body = "file body"
	_, err := io.Copy(rw, io.LimitReader(strings.NewReader(body), int64(len(body))))
	mustNoErr(t, err)
	mustIf(t, !inner.readFrom || rw.bytes != int64(len(body)), "readFrom=%v bytes=%d", inner.readFrom, rw.bytes)
	rw.WriteHeader(http.StatusInternalServerError)
	mustIf(t, rw.status != http.StatusOK, "logged status %d after body, want 200", rw.status)
}

func TestAccessWriterEmptyReadFromDoesNotLatch200(t *testing.T) {
	rec := httptest.NewRecorder()
	rw := &countingResponseWriter{ResponseWriter: rec, status: http.StatusOK}
	type plainReader struct{ io.Reader }
	n, err := io.Copy(rw, plainReader{strings.NewReader("")})
	mustIf(t, err != nil || n != 0, "empty ReadFrom = (%d, %v)", n, err)
	rw.WriteHeader(http.StatusInternalServerError)
	mustIf(t, rw.status != http.StatusInternalServerError || rec.Code != http.StatusInternalServerError, "status = (%d, %d)", rw.status, rec.Code)
}

func TestAccessWriterReadFromPreservesHTMLContentTypeSniffing(t *testing.T) {
	rec := httptest.NewRecorder()
	rw := &countingResponseWriter{ResponseWriter: rec, status: http.StatusOK}
	type plainReader struct{ io.Reader }
	const html = "<!doctype html><html><body>hello</body></html>"
	n, err := io.Copy(rw, plainReader{strings.NewReader(html)})
	mustIf(t, err != nil || n != int64(len(html)), "ReadFrom HTML = (%d, %v)", n, err)
	mustIf(t, rec.Header().Get("Content-Type") != "text/html; charset=utf-8", "Content-Type = %q", rec.Header().Get("Content-Type"))
}

func TestRecoveryAfterStartCutsConnection(t *testing.T) {
	h := recoveryMiddleware(nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "partial")
		panic("mid-body bug")
	}))
	rec := httptest.NewRecorder()
	var v any
	func() {
		defer func() { v = recover() }()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	}()
	mustIf(t, v != http.ErrAbortHandler || rec.Body.String() != "partial", "recovered=%v body=%q", v, rec.Body.String())
}

func TestRecoveryInvalidCodeStill500(t *testing.T) {
	h := recoveryMiddleware(nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(0) }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	mustIf(t, rec.Code != http.StatusInternalServerError, "status %d, want 500", rec.Code)
}

func TestRecoveryMiddleware_ReportsToReporter(t *testing.T) {
	rep := &recordingReporter{}
	h := recoveryMiddleware(rep)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/things", nil))
	mustIf(t, rec.Code != http.StatusInternalServerError, "status = %d", rec.Code)
	rep.mu.Lock()
	defer rep.mu.Unlock()
	mustIf(t, len(rep.reports) != 1, "got %d reports", len(rep.reports))
	rp := rep.reports[0]
	mustLogIf(t, rp.Error != "boom" || !strings.Contains(rp.Stack, "goroutine") || rp.Method != http.MethodPost || rp.Path != "/things", "report = %+v", rp)
}

func TestRecoveryMiddleware_NilReporterIsSafe(t *testing.T) {
	h := recoveryMiddleware(nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	mustIf(t, rec.Code != http.StatusInternalServerError, "status = %d", rec.Code)
}

func TestSlogErrorReporter_PreservesPanicShape(t *testing.T) {
	sink := &memSink{}
	logger := slog.New(newFanoutHandler([]Sink{sink}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	SlogErrorReporter{Logger: logger}.Report(ErrorReport{
		Message: "http.panic", Error: "explode", Method: "POST", Path: "/things", Stack: "goroutine 1 [running]:\nmain.x",
	})
	found := false
	for _, line := range sink.lines() {
		var e map[string]any
		mustNoErr(t, json.Unmarshal(line, &e))
		if e["msg"] == "http.panic" && e["panic"] == "explode" {
			found = true
		}
	}
	mustIf(t, !found, "expected http.panic with panic=explode")
}

func TestHTTPErrorReporter_Delivers(t *testing.T) {
	var mu sync.Mutex
	var body []byte
	var got int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		body = append(body, b...)
		got++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	rep := NewHTTPErrorReporter(srv.URL, WebhookOpts{BatchSize: 1})
	rep.Report(ErrorReport{Message: "http.panic", Error: "boom", Method: "POST", Path: "/x"})
	_ = rep.Close()

	mu.Lock()
	defer mu.Unlock()
	mustIf(t, got == 0, "no POST received")
	var env struct {
		Entries []json.RawMessage `json:"entries"`
	}
	mustNoErr(t, json.Unmarshal(body, &env))
	mustIf(t, len(env.Entries) == 0, "empty entries envelope")
	var rep0 ErrorReport
	mustNoErr(t, json.Unmarshal(env.Entries[0], &rep0))
	mustLogIf(t, rep0.Error != "boom" || rep0.Message != "http.panic", "report = %+v", rep0)
}

func TestRecoveryReraisesAbortHandler(t *testing.T) {
	rep := &recordingReporter{}
	h := recoveryMiddleware(rep)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	rec := httptest.NewRecorder()
	defer func() {
		v := recover()
		mustIf(t, v != http.ErrAbortHandler, "recovered %v, want http.ErrAbortHandler", v)
		mustLogIf(t, len(rep.reports) != 0, "abort reported as panic: %+v", rep.reports)
		mustLogIf(t, rec.Code == http.StatusInternalServerError, "abort wrote 500")
	}()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	t.Fatal("recovery swallowed http.ErrAbortHandler")
}

func TestRecoveryMiddleware_ReportsCyclicPanicValue(t *testing.T) {
	rep := &recordingReporter{}
	h := recoveryMiddleware(rep)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		m := map[string]any{}
		m["self"] = m
		panic(m)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cyclic", nil))
	mustIf(t, rec.Code != http.StatusInternalServerError, "status = %d", rec.Code)
	rep.mu.Lock()
	defer rep.mu.Unlock()
	mustIf(t, len(rep.reports) != 1 || rep.reports[0].Error != "<map[string]interface {}>", "reports = %+v", rep.reports)
}

type hijackableWriter struct{ httptest.ResponseRecorder }

func (*hijackableWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) { return nil, nil, nil }

func TestAccessMiddlewarePreservesFlusher(t *testing.T) {
	var seen bool
	accessMiddleware(slog.New(slog.DiscardHandler), false)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, seen = w.(http.Flusher)
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/sse", nil))
	mustIf(t, !seen, "access middleware swallowed http.Flusher")
}

func TestAccessMiddlewarePreservesHijacker(t *testing.T) {
	var seen bool
	var hijackErr error
	accessMiddleware(slog.New(slog.DiscardHandler), false)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hj, ok := w.(http.Hijacker); ok {
			seen = true
			_, _, hijackErr = hj.Hijack()
		}
	})).ServeHTTP(&hijackableWriter{}, httptest.NewRequest("GET", "/ws", nil))
	mustIf(t, !seen || hijackErr != nil, "seen=%v hijackErr=%v", seen, hijackErr)
}

type deadlineRecorder struct {
	http.ResponseWriter
	writeDeadlineSet bool
}

func (d *deadlineRecorder) SetWriteDeadline(time.Time) error { d.writeDeadlineSet = true; return nil }

func TestAccessLogWriterUnwrapsForResponseController(t *testing.T) {
	base := &deadlineRecorder{ResponseWriter: httptest.NewRecorder()}
	var innerErr error
	accessMiddleware(slog.New(slog.DiscardHandler), false)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		innerErr = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Second))
	})).ServeHTTP(base, httptest.NewRequest(http.MethodGet, "/", nil))
	mustNoErr(t, innerErr)
	mustIf(t, !base.writeDeadlineSet, "deadline never reached underlying writer")
}

func TestLogMiddlewareForwardsFlushError(t *testing.T) {
	var flushErr error
	h := accessMiddleware(slog.New(slog.DiscardHandler), false)(recoveryMiddleware(nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		flushErr = http.NewResponseController(w).Flush()
	})))
	h.ServeHTTP(failingFlushWriter{httptest.NewRecorder()}, httptest.NewRequest(http.MethodGet, "/", nil))
	mustIf(t, flushErr != io.ErrClosedPipe, "Flush = %v, want io.ErrClosedPipe", flushErr)
}

func TestFileSinkParentDirDefaultModeIs0o700(t *testing.T) {
	requirePOSIXFileModes(t)
	dir := filepath.Join(t.TempDir(), "logs")
	s, err := FileSink(filepath.Join(dir, "app.log"), FileOpts{})
	mustNoErr(t, err)
	defer s.Close()
	info, err := os.Stat(dir)
	mustNoErr(t, err)
	mustIf(t, info.Mode().Perm() != 0o700, "SECURITY: [log-files] parent dir mode = %o, want 0700", info.Mode().Perm())
}

func TestFileSinkKeepsExistingParentMode(t *testing.T) {
	requirePOSIXFileModes(t)
	dir := filepath.Join(t.TempDir(), "shared")
	mustNoErr(t, os.Mkdir(dir, 0o755))
	mustNoErr(t, os.Chmod(dir, 0o755))
	s, err := FileSink(filepath.Join(dir, "app.log"), FileOpts{})
	mustNoErr(t, err)
	defer s.Close()
	info, err := os.Stat(dir)
	mustNoErr(t, err)
	mustIf(t, info.Mode().Perm() != 0o755, "existing parent mode = %o, want 0755", info.Mode().Perm())
}

func TestTailFileRejectsSymlinkPath(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target.log"), filepath.Join(dir, "app.log")
	mustNoErr(t, os.WriteFile(target, []byte(`{"msg":"secret","token":"top-secret"}`+"\n"), 0o600))
	mustNoErr(t, os.Symlink(target, link))
	entries, _, err := tailFile(t.Context(), link, 10, 1<<20, keepAll)
	mustIf(t, err == nil, "SECURITY: [log-tail] followed symlink: %#v", entries)
}

func TestMetricsHandlerCarriesNoStore(t *testing.T) {
	_, lp := newConsoleApp(t, Config{Sinks: []Sink{&memSink{}}})
	rec := httptest.NewRecorder()
	lp.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	mustIf(t, rec.Header().Get("Cache-Control") != "no-store", "Cache-Control = %q", rec.Header().Get("Cache-Control"))
}

func TestForwardedHeaderCapped(t *testing.T) {
	huge := strings.Repeat("a", 64<<10)
	for _, tc := range []struct {
		name     string
		trustXFF bool
		headers  map[string]string
	}{
		{"happy short xff", false, map[string]string{"X-Forwarded-For": "1.2.3.4"}},
		{"giant xff untrusted", false, map[string]string{"X-Forwarded-For": huge}},
		{"giant xff trusted", true, map[string]string{"X-Forwarded-For": huge + ", 9.9.9.9"}},
		{"giant x-real-ip trusted", true, map[string]string{"X-Real-IP": huge}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := driveAccessTrust(t, http.MethodGet, "/p", tc.headers, tc.trustXFF)
			mustIf(t, len(entry["forwarded_for"].(string)) > maxPathLen<<1, "forwarded_for exceeded cap")
			mustIf(t, len(entry["remote"].(string)) > maxPathLen<<1, "remote exceeded cap")
		})
	}
}

func TestAccessEntryScrubbedOfControlBytes(t *testing.T) {
	for _, tc := range []struct {
		name, target string
		hdr          map[string]string
	}{
		{"esc in path", "/%1b%5b31mFAKE-ANSI", nil},
		{"crlf in path", "/%0d%0aFAKE-ENTRY", nil},
		{"nul in path", "/%00null", nil},
		{"del in path", "/%7fdel", nil},
		{"tab in path", "/%09tab", nil},
		{"tab in xff", "/p", map[string]string{"X-Forwarded-For": "1.2.3.4\t5.6.7.8"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := driveAccess(t, "GET", tc.target, tc.hdr)
			for _, field := range []string{"method", "path", "request_id", "remote", "forwarded_for"} {
				s, _ := entry[field].(string)
				mustLogIf(t, hasRawC0(s), "SECURITY: [log-inject] %s.%s carries raw control: %q", tc.name, field, s)
			}
		})
	}
}

func TestConsoleSinkRendersNoControlBytes(t *testing.T) {
	entry := []byte(`{"time":"2026-01-01T00:00:00Z","level":"INFO","msg":"boom \u001b[31mred","k\\u001bx":"v\u001b[0m","plain":"ok"}`)
	var buf bytes.Buffer
	mustNoErr(t, ConsoleSink(ConsoleOpts{Writer: &buf}).Write(entry))
	out := buf.String()
	mustIf(t, !strings.Contains(out, "plain=ok") || hasRawC0(out), "console output = %q", out)
}

func TestAccessLogOmitsQueryString(t *testing.T) {
	entry := driveAccess(t, "GET", "/reset?token=S3CR3T&sig=abcd", nil)
	mustLogIf(t, entry["path"] != "/reset", "logged path = %q, want /reset", entry["path"])
	blob, _ := json.Marshal(entry)
	mustLogIf(t, strings.Contains(string(blob), "S3CR3T"), "query secret leaked: %s", blob)
}

func assertNoCtrl(t *testing.T, label, s string) {
	t.Helper()
	for i := range len(s) {
		if b := s[i]; b < 0x20 || b == 0x7f {
			t.Errorf("SECURITY: [log-ctrl] %s carries control byte 0x%02X at %d: %q", label, b, i, s)
			return
		}
	}
}

func TestRecoveryReportScrubbedOfCtrlBytes(t *testing.T) {
	rep := &recordingReporter{}
	h := recoveryMiddleware(rep)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom \x1b]0;pwn\x07 \x01") }))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/p%0d%0aq", nil))
	rep.mu.Lock()
	defer rep.mu.Unlock()
	mustIf(t, len(rep.reports) != 1, "got %d reports", len(rep.reports))
	assertNoCtrl(t, "ErrorReport.Error", rep.reports[0].Error)
	assertNoCtrl(t, "ErrorReport.Path", rep.reports[0].Path)
}

func TestSlogReporterScrubbedOfCtrlBytes(t *testing.T) {
	var buf bytes.Buffer
	SlogErrorReporter{Logger: slog.New(slog.NewJSONHandler(&buf, nil))}.Report(ErrorReport{
		Message: "http.panic", Error: "err \x1b]0;pwn\x07 \x0b\x0c end", Method: http.MethodGet, Path: "/x\r\ninjected",
	})
	var entry map[string]any
	mustNoErr(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry))
	for _, key := range []string{"panic", "path"} {
		v, ok := entry[key].(string)
		mustIf(t, !ok, "missing attr %q", key)
		assertNoCtrl(t, "http.panic."+key, v)
	}
}

func TestAccessLogPathIsTakenBeforeTheHandler(t *testing.T) {
	var buf bytes.Buffer
	accessMiddleware(slog.New(slog.NewJSONHandler(&buf, nil)), false)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		r.URL.Path = "/rewritten"
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/original", nil))
	var entry map[string]any
	mustNoErr(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry))
	mustIf(t, entry["path"] != "/original", "logged path = %v, want /original", entry["path"])
}

func TestAccessInvisibleCharsScrubbed(t *testing.T) {
	targets := []string{"/x%E2%80%AEadmin", "/x%C2%9B31m", "/x%C2%85entry", "/x%E2%80%8B"}
	t.Run("access entry path and forwarded_for", func(t *testing.T) {
		for _, target := range targets {
			entry := driveAccess(t, http.MethodGet, target, map[string]string{"X-Forwarded-For": "junk \u009bCSI\u202eRLO"})
			for _, field := range []string{"path", "forwarded_for"} {
				s, _ := entry[field].(string)
				mustLogIf(t, hasInvisibleLogChar(s), "SECURITY: [log-invisible] %s=%q", field, s)
			}
		}
	})
	t.Run("trusted xff flows into remote", func(t *testing.T) {
		entry := driveAccessTrust(t, http.MethodGet, "/p", map[string]string{"X-Forwarded-For": "1.2.3.4\u009b, 9.9.9.9"}, true)
		blob, _ := json.Marshal(entry)
		mustLogIf(t, hasInvisibleLogChar(string(blob)), "SECURITY: [log-invisible] trusted XFF: %s", blob)
	})
	t.Run("recovery ErrorReport error and path", func(t *testing.T) {
		rep := &recordingReporter{}
		h := recoveryMiddleware(rep)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom \u009b]0;pwn\u202e") }))
		for _, target := range targets {
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, target, nil))
		}
		rep.mu.Lock()
		defer rep.mu.Unlock()
		mustIf(t, len(rep.reports) == 0, "no reports recorded")
		for _, rp := range rep.reports {
			mustLogIf(t, hasInvisibleLogChar(rp.Error) || hasInvisibleLogChar(rp.Path), "SECURITY: [log-invisible] %+v", rp)
		}
	})
	t.Run("console sink renders attr values bare", func(t *testing.T) {
		for _, esc := range []string{`\u009b`, `\u0085`, `\u202e`, `\u200b`} {
			var buf bytes.Buffer
			mustNoErr(t, ConsoleSink(ConsoleOpts{Writer: &buf}).Write([]byte(`{"time":"2026-01-01T00:00:00Z","level":"INFO","msg":"ok","path":"/x`+esc+`x"}`)))
			mustLogIf(t, hasInvisibleLogChar(buf.String()), "SECURITY: [log-invisible] console %s: %q", esc, buf.String())
		}
	})
}

func TestFanoutRedStderrPreviewScrubbed(t *testing.T) {
	l := slog.New(newFanoutHandler([]Sink{failingSink{err: errors.New("disk full")}}, nil))
	got := []byte(outputtest.Stderr(t, func() {
		l.Info("order.created", "email", "alice\u202Eevil@example.com", "note", "x\u009B31m")
	}))
	mustIf(t, !bytes.Contains(got, []byte("disk full")) || !bytes.Contains(got, []byte("preview")), "stderr = %q", got)
	mustLogIf(t, bytes.ContainsRune(got, '\u202E'), "SECURITY: [log-preview-bidi] live U+202E in %q", got)
	mustLogIf(t, bytes.ContainsRune(got, '\u009B'), "SECURITY: [log-preview-bidi] live U+009B in %q", got)
}

func TestRemoteIgnoresClientXFFPrefix(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "10.0.0.1:5555"
	r.Header.Set("X-Forwarded-For", "198.51.100.1, 203.0.113.7")
	mustIf(t, remoteAddr(r, true) != "203.0.113.7", "remote = %q, want 203.0.113.7", remoteAddr(r, true))
}

func TestAccessLogAllForwardedLines(t *testing.T) {
	for _, first := range []string{"203.0.113.9", ""} {
		for _, trusted := range []bool{false, true} {
			var output bytes.Buffer
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = "192.0.2.1:5000"
			req.Header["X-Forwarded-For"] = []string{first, "198.51.100.7"}
			accessMiddleware(slog.New(slog.NewJSONHandler(&output, nil)), trusted)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})).ServeHTTP(httptest.NewRecorder(), req)
			var entry struct {
				Remote       string `json:"remote"`
				ForwardedFor string `json:"forwarded_for"`
			}
			mustNoErr(t, json.Unmarshal(output.Bytes(), &entry))
			wantRemote := req.RemoteAddr
			if trusted {
				wantRemote = "198.51.100.7"
			}
			mustLogIf(t, entry.Remote != wantRemote || entry.ForwardedFor != strings.Join(req.Header.Values("X-Forwarded-For"), ", "),
				"first=%q trusted=%v: remote=%q xff=%q", first, trusted, entry.Remote, entry.ForwardedFor)
		}
	}
}

var (
	_ Sink      = (*jsonSink)(nil)
	_ io.Closer = (*jsonSink)(nil)
)

func TestFanoutWritesToEverySink(t *testing.T) {
	a, b := &memSink{}, &memSink{}
	slog.New(newFanoutHandler([]Sink{a, b}, &slog.HandlerOptions{Level: slog.LevelDebug})).Info("hello", "k", 1)
	mustIf(t, len(a.lines()) != 1 || len(b.lines()) != 1, "a=%d b=%d, want 1 each", len(a.lines()), len(b.lines()))
	var rec map[string]any
	mustNoErr(t, json.Unmarshal(a.lines()[0], &rec))
	mustIf(t, rec["msg"] != "hello" || rec["k"].(float64) != 1, "entry = %v", rec)
}

func TestFanoutRespectsLevel(t *testing.T) {
	a := &memSink{}
	l := slog.New(newFanoutHandler([]Sink{a}, &slog.HandlerOptions{Level: slog.LevelWarn}))
	l.Info("nope")
	l.Warn("yes")
	mustIf(t, len(a.lines()) != 1, "level filter got %d entries", len(a.lines()))
}

func TestFanoutWithAttrsAndGroups(t *testing.T) {
	a := &memSink{}
	slog.New(newFanoutHandler([]Sink{a}, &slog.HandlerOptions{Level: slog.LevelDebug})).With("service", "api").WithGroup("req").Info("hit", "path", "/x")
	var rec map[string]any
	mustNoErr(t, json.Unmarshal(a.lines()[0], &rec))
	req, ok := rec["req"].(map[string]any)
	mustIf(t, rec["service"] != "api" || !ok || req["path"] != "/x", "entry = %v", rec)
}

func TestFanoutEnabledChecksLevel(t *testing.T) {
	h := newFanoutHandler([]Sink{&memSink{}}, &slog.HandlerOptions{Level: slog.LevelError})
	mustIf(t, h.Enabled(context.Background(), slog.LevelInfo), "Info should be disabled at LevelError")
	mustIf(t, !h.Enabled(context.Background(), slog.LevelError), "Error should be enabled")
}

func TestFanoutStderrFallbackOnSinkError(t *testing.T) {
	l := slog.New(newFanoutHandler([]Sink{failingSink{err: errors.New("disk on fire")}}, nil))
	got := outputtest.Stderr(t, func() { l.Info("hello", "k", "v") })
	mustIf(t, !strings.Contains(got, "disk on fire") || !strings.Contains(got, "preview"), "stderr = %q", got)
}

func TestHandlerNestsGroupsLikeSlog(t *testing.T) {
	strip := slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) == 0 && a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}
	for name, chain := range map[string]func(slog.Handler) *slog.Logger{
		"group then attr": func(h slog.Handler) *slog.Logger { return slog.New(h).WithGroup("req").With("user_id", 7) },
		"nested groups":   func(h slog.Handler) *slog.Logger { return slog.New(h).WithGroup("a").WithGroup("b") },
		"attr group attr group": func(h slog.Handler) *slog.Logger {
			return slog.New(h).With("svc", "api").WithGroup("req").With("id", 1).WithGroup("db")
		},
	} {
		var want bytes.Buffer
		chain(slog.NewJSONHandler(&want, &strip)).Info("hi", "k", "v")
		sink := &memSink{}
		chain(newFanoutHandler([]Sink{sink}, &strip)).Info("hi", "k", "v")
		lines := sink.lines()
		mustIf(t, len(lines) != 1, "%s: got %d entries", name, len(lines))
		mustLogIf(t, string(lines[0]) != strings.TrimRight(want.String(), "\n"), "%s:\n got  %s\n want %s", name, lines[0], want.String())
	}
}

func TestFileSinkAppendsLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	s, err := FileSink(path, FileOpts{})
	mustNoErr(t, err)
	for _, line := range []string{`{"a":1}`, `{"b":2}`, `{"c":3}`} {
		mustNoErr(t, s.Write([]byte(line)))
	}
	mustNoErr(t, s.Close())
	got, err := os.ReadFile(path)
	mustNoErr(t, err)
	mustIf(t, string(got) != "{\"a\":1}\n{\"b\":2}\n{\"c\":3}\n", "got %q", got)
}

func TestFileSinkRotatesOnSize(t *testing.T) {
	dir := t.TempDir()
	s, err := FileSink(filepath.Join(dir, "app.log"), FileOpts{MaxSize: 20, MaxBackups: 3})
	mustNoErr(t, err)
	for range 4 {
		mustNoErr(t, s.Write([]byte("xxxxxxxxxx")))
	}
	mustNoErr(t, s.Close())
	entries, err := os.ReadDir(dir)
	mustNoErr(t, err)
	hasBackup := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "app.log.") {
			hasBackup = true
		}
	}
	mustIf(t, !hasBackup, "expected rotated backup in %v", entries)
}

func TestFileSinkRespectsMaxBackups(t *testing.T) {
	dir := t.TempDir()
	s, err := FileSink(filepath.Join(dir, "app.log"), FileOpts{MaxSize: 10, MaxBackups: 2})
	mustNoErr(t, err)
	for range 20 {
		_ = s.Write([]byte("xxxxxxxxxx"))
	}
	mustNoErr(t, s.Close())
	entries, _ := os.ReadDir(dir)
	count := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "app.log.") {
			count++
		}
	}
	mustIf(t, count > 2, "expected <=2 backups, got %d", count)
}

func TestDefaultFileSinkUsesXDG(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	s, err := DefaultFileSink("myapp", FileOpts{})
	mustNoErr(t, err)
	mustNoErr(t, s.Write([]byte(`{"k":1}`)))
	mustNoErr(t, s.Close())
	_, err = os.Stat(filepath.Join(dir, "myapp", "server.log"))
	mustNoErr(t, err)
}

func TestFileSinkDefaultModeIs0o600(t *testing.T) {
	requirePOSIXFileModes(t)
	path := filepath.Join(t.TempDir(), "perm.log")
	s, err := FileSink(path, FileOpts{})
	mustNoErr(t, err)
	defer s.Close()
	info, err := os.Stat(path)
	mustNoErr(t, err)
	mustLogIf(t, info.Mode().Perm() != 0o600, "file mode = %o, want 0600", info.Mode().Perm())
}

func TestFileSinkRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.log")
	mustNoErr(t, os.WriteFile(target, []byte("attacker"), 0o600))
	link := filepath.Join(dir, "app.log")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, err := FileSink(link, FileOpts{})
	mustIf(t, err == nil, "FileSink opened symlinked log path")
}

func TestFileSinkWriteAfterClose(t *testing.T) {
	s, err := FileSink(filepath.Join(t.TempDir(), "app.log"), FileOpts{})
	mustNoErr(t, err)
	mustNoErr(t, s.Close())
	mustIf(t, s.Write([]byte(`{"a":1}`)) != ErrSinkClosed, "Write after Close did not return ErrSinkClosed")
	mustNoErr(t, s.Close())
}

func TestFileSinkFlushesAndRotatesBeforeWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	s, err := FileSink(path, FileOpts{MaxSize: 25, MaxBackups: 3})
	mustNoErr(t, err)
	defer s.Close()
	for i := range 4 {
		mustNoErr(t, s.Write([]byte("0123456789")))
		info, err := os.Stat(path)
		mustNoErr(t, err)
		want := int64(11 * (i%2 + 1))
		mustIf(t, info.Size() != want, "after write %d size=%d, want %d", i+1, info.Size(), want)
	}
}

func findBackupContaining(t *testing.T, dir, needle string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	mustNoErr(t, err)
	found := ""
	for _, e := range entries {
		suffix, ok := strings.CutPrefix(e.Name(), "app.log.")
		if !ok {
			continue
		}
		if n, err := strconv.Atoi(suffix); err != nil || strconv.Itoa(n) != suffix {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		mustNoErr(t, err)
		if strings.Contains(string(b), needle) {
			mustIf(t, found != "", "%s in both %s and %s", needle, found, e.Name())
			found = e.Name()
		}
	}
	return found
}

func TestRotationTreatsZeroPaddedBackupsAsForeign(t *testing.T) {
	dir := t.TempDir()
	foreign, one := filepath.Join(dir, "app.log.01"), filepath.Join(dir, "app.log.1")
	mustNoErr(t, os.WriteFile(foreign, []byte("foreign-tool-backup"), 0o600))
	mustNoErr(t, os.WriteFile(one, []byte("backup-one"), 0o600))

	s, err := FileSink(filepath.Join(dir, "app.log"), FileOpts{MaxSize: 20, MaxBackups: 5})
	mustNoErr(t, err)
	for range 4 {
		mustNoErr(t, s.Write([]byte("xxxxxxxxxx")))
	}
	mustNoErr(t, s.Close())
	got, err := os.ReadFile(foreign)
	mustNoErr(t, err)
	mustIf(t, string(got) != "foreign-tool-backup", "app.log.01 content = %q", got)
	mustIf(t, findBackupContaining(t, dir, "backup-one") == "", "backup-one vanished during rotation")
}

func TestJSONSinkWritesOneJSONObjectPerLine(t *testing.T) {
	var buf bytes.Buffer
	s := JSONSink(JSONOpts{Writer: &buf})
	entries := [][]byte{
		fanoutEntry(t, "app.start", "app", "myapp", "go", "go1.24.1"),
		fanoutEntry(t, "http.access", "method", "GET", "path", "/users/1", "status", 200),
		fanoutEntry(t, "http.panic", "panic", "nil pointer dereference", "status", 500),
	}
	for _, e := range entries {
		mustNoErr(t, s.Write(e))
	}
	lines := splitLines(t, buf.String())
	mustIf(t, len(lines) != len(entries), "got %d lines, want %d", len(lines), len(entries))
	for i, ln := range lines {
		var m map[string]any
		mustNoErr(t, json.Unmarshal([]byte(ln), &m))
		for _, key := range []string{"time", "level", "msg"} {
			_, ok := m[key]
			mustLogIf(t, !ok, "line %d missing %q", i, key)
		}
	}
}

func TestJSONSinkPassesEntriesThroughVerbatim(t *testing.T) {
	var buf bytes.Buffer
	s := JSONSink(JSONOpts{Writer: &buf})
	raw := fanoutEntry(t, "http.access", "method", "GET", "path", "/users/1")
	entry := make([]byte, len(raw), len(raw)+8)
	copy(entry, raw)
	mustNoErr(t, s.Write(entry))
	mustIf(t, buf.String() != string(raw)+"\n", "sink re-encoded entry")
	for i, b := range entry[len(entry):cap(entry)] {
		mustIf(t, b != 0, "Write mutated backing array at %d", i)
	}
}

func TestJSONSinkDefaultWriterIsStdout(t *testing.T) {
	s := JSONSink(JSONOpts{}).(*jsonSink)
	mustIf(t, s.w != os.Stdout, "nil Writer = %v, want os.Stdout", s.w)
}

func TestJSONSinkRespectsLevelsThroughFanout(t *testing.T) {
	var buf bytes.Buffer
	l := slog.New(newFanoutHandler([]Sink{JSONSink(JSONOpts{Writer: &buf})}, nil))
	l.Debug("debug.dropped", "detail", "x")
	l.Info("info.kept", "app", "myapp")
	l.Error("error.kept")

	lines := splitLines(t, buf.String())
	mustIf(t, len(lines) != 2, "got %d lines, want 2", len(lines))
	var levels []string
	for _, ln := range lines {
		var m map[string]any
		mustNoErr(t, json.Unmarshal([]byte(ln), &m))
		levels = append(levels, m["level"].(string))
	}
	mustIf(t, levels[0] != "INFO" || levels[1] != "ERROR", "levels = %v", levels)
}

func TestJSONSinkAttrsSurviveThroughFanout(t *testing.T) {
	var buf bytes.Buffer
	slog.New(newFanoutHandler([]Sink{JSONSink(JSONOpts{Writer: &buf})}, nil)).Info(
		"http.access", "method", "GET", "path", "/users/1", "status", 200, "dur_ms", 12.5)
	lines := splitLines(t, buf.String())
	mustIf(t, len(lines) != 1, "got %d lines, want 1", len(lines))
	var m map[string]any
	mustNoErr(t, json.Unmarshal([]byte(lines[0]), &m))
	for k, want := range map[string]any{"method": "GET", "path": "/users/1", "status": float64(200), "dur_ms": 12.5} {
		mustLogIf(t, m[k] != want, "attr %q = %v, want %v", k, m[k], want)
	}
}

func TestJSONSinkWriteAfterClose(t *testing.T) {
	var buf bytes.Buffer
	s := JSONSink(JSONOpts{Writer: &buf})
	mustNoErr(t, s.Close())
	mustIf(t, !errors.Is(s.Write(fanoutEntry(t, "app.stop")), ErrSinkClosed), "Write after Close want ErrSinkClosed")
	mustNoErr(t, s.Close())
	mustIf(t, buf.Len() != 0, "closed sink wrote %d bytes", buf.Len())
}

func TestJSONSinkDoesNotCloseOwnedWriter(t *testing.T) {
	w := &closeTrackingWriter{}
	mustNoErr(t, JSONSink(JSONOpts{Writer: w}).Close())
	mustIf(t, w.closed, "sink closed a writer it does not own")
}

func TestJSONSinkWriteErrorPropagates(t *testing.T) {
	boom := errors.New("boom")
	err := JSONSink(JSONOpts{Writer: errWriter{err: boom}}).Write(fanoutEntry(t, "app.start"))
	mustIf(t, !errors.Is(err, boom), "Write = %v, want %v", err, boom)
}

func TestJSONSinkConcurrentWritesDoNotInterleave(t *testing.T) {
	var buf bytes.Buffer
	s := JSONSink(JSONOpts{Writer: &buf})
	const goroutines, perGoroutine = 8, 25
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Go(func() {
			for i := range perGoroutine {
				var e bytes.Buffer
				slog.New(slog.NewJSONHandler(&e, nil)).Info("concurrent.entry", "g", g, "i", i)
				mustLogIf(t, s.Write(bytes.TrimRight(e.Bytes(), "\n")) != nil, "Write failed")
			}
		})
	}
	wg.Wait()
	lines := splitLines(t, buf.String())
	mustIf(t, len(lines) != goroutines*perGoroutine, "got %d lines", len(lines))
	seen := map[string]bool{}
	for i, ln := range lines {
		var m map[string]any
		mustNoErr(t, json.Unmarshal([]byte(ln), &m))
		key := fmt.Sprintf("%v|%v|%v", m["msg"], m["g"], m["i"])
		mustIf(t, seen[key], "duplicate entry %q at line %d", key, i)
		seen[key] = true
	}
}

func TestConsoleSinkColorizesByLevel(t *testing.T) {
	var buf bytes.Buffer
	s := sinkFor(&buf, true)
	for _, e := range []struct{ level, want string }{
		{`"DEBUG"`, "\x1b[90m"}, {`"INFO"`, "\x1b[34m"}, {`"WARN"`, "\x1b[33m"}, {`"ERROR"`, "\x1b[31m"},
	} {
		buf.Reset()
		mustNoErr(t, s.Write([]byte(`{"time":"2026-06-17T14:32:07.412Z","level":`+e.level+`,"msg":"x"}`)))
		mustIf(t, !strings.Contains(buf.String(), e.want), "level %s missing ANSI %q in %q", e.level, e.want, buf.String())
	}
}

func TestConsoleSinkNoColorIsPlainText(t *testing.T) {
	var buf bytes.Buffer
	mustNoErr(t, sinkFor(&buf, false).Write([]byte(`{"time":"2026-06-17T14:32:07.412Z","level":"INFO","msg":"app.start","app":"myapp"}`)))
	got := buf.String()
	mustIf(t, strings.Contains(got, "\x1b["), "no-color emitted ANSI: %q", got)
	for _, want := range []string{"14:32:07.412", "INFO", "app.start", "app=myapp"} {
		mustIf(t, !strings.Contains(got, want), "missing %q in %q", want, got)
	}
}

func TestConsoleSinkPreservesAttrOrder(t *testing.T) {
	var buf bytes.Buffer
	mustNoErr(t, sinkFor(&buf, false).Write([]byte(`{"time":"2026-06-17T14:32:07.412Z","level":"INFO","msg":"m","zebra":"1","alpha":"2","mango":"3"}`)))
	got := buf.String()
	iz, ia, im := strings.Index(got, "zebra"), strings.Index(got, "alpha"), strings.Index(got, "mango")
	mustIf(t, iz < 0 || ia < 0 || im < 0 || !(iz < ia && ia < im), "attr order wrong in %q", got)
}

func TestConsoleSinkQuotesValuesWithSpaces(t *testing.T) {
	var buf bytes.Buffer
	mustNoErr(t, sinkFor(&buf, false).Write([]byte(`{"time":"2026-06-17T14:32:07.412Z","level":"ERROR","msg":"http.panic","stack":"goroutine 1 [running]:\nmain.x"}`)))
	got := buf.String()
	mustIf(t, !strings.Contains(got, `stack="goroutine 1 [running]:\nmain.x"`) || strings.Count(got, "\n") != 1, "got %q", got)
}

func TestConsoleSinkBareSimpleValues(t *testing.T) {
	var buf bytes.Buffer
	mustNoErr(t, sinkFor(&buf, false).Write([]byte(`{"time":"2026-06-17T14:32:07.412Z","level":"INFO","msg":"m","status":200,"ok":true,"name":"alice"}`)))
	for _, want := range []string{"status=200", "ok=true", "name=alice"} {
		mustIf(t, !strings.Contains(buf.String(), want), "missing %q in %q", want, buf.String())
	}
}

func TestConsoleSinkMalformedJSONFallsBack(t *testing.T) {
	var buf bytes.Buffer
	mustNoErr(t, sinkFor(&buf, false).Write([]byte("not json at all")))
	mustIf(t, buf.String() != "not json at all\n", "got %q", buf.String())
}

func TestConsoleSinkWriteAfterClose(t *testing.T) {
	var buf bytes.Buffer
	s := sinkFor(&buf, false)
	mustNoErr(t, s.Close())
	mustIf(t, s.Write([]byte(`{"level":"INFO","msg":"x"}`)) != ErrSinkClosed, "Write after Close want ErrSinkClosed")
}

func TestConsoleSinkOneLinePerEntry(t *testing.T) {
	var buf bytes.Buffer
	s := sinkFor(&buf, false)
	for range 3 {
		mustNoErr(t, s.Write([]byte(`{"time":"2026-06-17T14:32:07.412Z","level":"INFO","msg":"m","i":0}`)))
	}
	mustIf(t, strings.Count(buf.String(), "\n") != 3, "newlines = %d, want 3", strings.Count(buf.String(), "\n"))
}

func TestShouldColorRespectsNoColorEnv(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	mustIf(t, shouldColor(os.Stderr), "shouldColor=true with NO_COLOR=1")
	t.Setenv("NO_COLOR", "")
	if shouldColor(os.Stderr) {
		if termIsTTY() {
			t.Skip("stderr is a TTY")
		}
		t.Fatal("shouldColor=true under non-TTY")
	}
}

func TestEscapersPinPreMergeOutputs(t *testing.T) {
	var (
		bs   = "\x5c"
		dq   = "\x22"
		fffd = string([]rune{0xfffd})
		c1   = string([]rune{0x80, 0x85, 0x9b, 0x9f})
		bidi = string([]rune{0x200e, 0x202e, 0x2066, 0x2069, 0x2060, 0xfeff})
		flag = "\U0001f3f4\U000e0067\U000e0062\U000e0077\U000e006c\U000e0073\U000e007f"
		mix  = "q=" + dq + "x" + dq + bs + "n" + bs + bs + " " + string([]rune{0x202e}) + " \x9b"
	)
	u := func(hex string) string { return bs + "u" + hex }
	escFlag := "\U0001f3f4" + u("e0067") + u("e0062") + u("e0077") + u("e006c") + u("e0073") + u("e007f")
	for _, tc := range []struct{ name, in, wantPlain, wantQuoted string }{
		{"plain", "hello", "hello", dq + "hello" + dq},
		{"spaces", "two words", "two words", dq + "two words" + dq},
		{"equals", "key=value", "key=value", dq + "key=value" + dq},
		{"quotes", "say " + dq + "hi" + dq, "say " + dq + "hi" + dq, dq + "say " + bs + dq + "hi" + bs + dq + dq},
		{"backslash", "a" + bs + "b", "a" + bs + "b", dq + "a" + bs + bs + "b" + dq},
		{"short escapes", "a b\x0ac\x0dd\x09e", "a b" + bs + "nc" + bs + "rd" + bs + "te", dq + "a b" + bs + "nc" + bs + "rd" + bs + "te" + dq},
		{"c0", "\x00\x01\x02\x1b\x1f", u("0000") + u("0001") + u("0002") + u("001b") + u("001f"), dq + u("0000") + u("0001") + u("0002") + u("001b") + u("001f") + dq},
		{"del", "\x7f", u("007f"), dq + u("007f") + dq},
		{"c1 controls", c1, u("0080") + u("0085") + u("009b") + u("009f"), dq + u("0080") + u("0085") + u("009b") + u("009f") + dq},
		{"bidi and zero width", bidi, u("200e") + u("202e") + u("2066") + u("2069") + u("2060") + u("feff"), dq + u("200e") + u("202e") + u("2066") + u("2069") + u("2060") + u("feff") + dq},
		{"invalid utf8", "bad\xff\xfe bytes\x80", "bad\xff\xfe bytes\x80", dq + "bad" + fffd + fffd + " bytes" + fffd + dq},
		{"subdivision flag", flag, flag, dq + escFlag + dq},
		{"subdivision flag and tab", flag + "\t", escFlag + bs + "t", dq + escFlag + bs + "t" + dq},
		{"mixed", mix, "q=" + dq + "x" + dq + bs + "n" + bs + bs + " " + u("202e") + " " + fffd, dq + "q=" + bs + dq + "x" + bs + dq + bs + bs + "n" + bs + bs + bs + bs + " " + u("202e") + " " + fffd + dq},
	} {
		mustLogIf(t, escapeUnsafe(tc.in) != tc.wantPlain, "%s: escapeUnsafe = %q, want %q", tc.name, escapeUnsafe(tc.in), tc.wantPlain)
		mustLogIf(t, quoteTerminalSafe(tc.in) != tc.wantQuoted, "%s: quoteTerminalSafe = %q, want %q", tc.name, quoteTerminalSafe(tc.in), tc.wantQuoted)
	}
}

func TestConsoleColorsThroughTheDevLoopsPipe(t *testing.T) {
	if termIsTTY() {
		t.Skip("stderr is a terminal here")
	}
	t.Setenv("NO_COLOR", "")
	t.Setenv("GOFASTR_ENV", "")
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv(devmode.TerminalEnv, "1")
	mustLogIf(t, !shouldColor(os.Stderr), "stderr should color under dev terminal hint")
	// Not os.Stdout: under go test -json that is the same file as os.Stderr.
	other, err := os.Open(os.DevNull)
	mustNoErr(t, err)
	defer other.Close()
	mustLogIf(t, shouldColor(other), "hint is stderr only")
	t.Setenv("NO_COLOR", "1")
	mustLogIf(t, shouldColor(os.Stderr), "NO_COLOR must win over hint")
	t.Setenv("NO_COLOR", "")
	t.Setenv("GOFASTR_DEV", "")
	mustLogIf(t, shouldColor(os.Stderr), "hint applies only under gofastr dev")
}

func TestInitConsoleOnAttachesSink(t *testing.T) {
	_, p := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, Console: ConsoleOn, DisableLifecycleEvents: true})
	mustIf(t, !hasConsoleSink(p), "ConsoleOn: no *consoleSink attached")
}

func TestInitConsoleOffSkipsSink(t *testing.T) {
	_, p := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, Console: ConsoleOff, DisableLifecycleEvents: true})
	mustIf(t, hasConsoleSink(p), "ConsoleOff: *consoleSink attached")
}

func TestInitConsoleAutoRespectsNoColor(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	_, p := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, DisableLifecycleEvents: true})
	mustIf(t, hasConsoleSink(p), "ConsoleAuto + NO_COLOR attached *consoleSink")
}

func TestConsoleSinkNeutralizesMsgKeyAndFallback(t *testing.T) {
	const csi, rlo = "\u009b", "\u202e"
	for name, entry := range map[string]string{
		"msg":       `{"time":"2026-06-17T14:32:07.412Z","level":"INFO","msg":"login ` + csi + `31m` + rlo + `x"}`,
		"key":       `{"time":"2026-06-17T14:32:07.412Z","level":"INFO","msg":"m","k` + csi + rlo + `":"v"}`,
		"time":      `{"time":"bad` + csi + rlo + `","level":"INFO","msg":"m"}`,
		"level":     `{"time":"2026-06-17T14:32:07.412Z","level":"IN` + csi + rlo + `","msg":"m"}`,
		"malformed": `not json ` + csi + rlo + "\x1b[2J",
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			mustNoErr(t, sinkFor(&buf, false).Write([]byte(entry)))
			out := strings.TrimSuffix(buf.String(), "\n")
			mustLogIf(t, textsafe.ContainsUnsafe(out), "console line carries live unsafe rune: %q", out)
		})
	}
}

func TestConsoleSinkMsgReadsAsText(t *testing.T) {
	var buf bytes.Buffer
	mustNoErr(t, sinkFor(&buf, false).Write([]byte(`{"level":"INFO","msg":"said \"hi\""}`)))
	mustLogIf(t, !strings.Contains(buf.String(), `said "hi"`), "msg rendered as JSON text: %q", buf.String())
}

type nestedValuer string

func (v nestedValuer) LogValue() slog.Value { return slog.GroupValue(slog.String("inner", string(v))) }

func TestConsoleSinkEscapesNestedValues(t *testing.T) {
	const bad = "a\x00\x1b[31m\n\x7f\u0085\u009b2J\u200b\u202e\u2028\U000e0041z"
	for name, args := range map[string][]any{
		"group value":     {slog.Group("req", "ua", bad)},
		"group key":       {slog.Group("req", bad, "v")},
		"error in group":  {slog.Group("req", "err", errors.New(bad))},
		"valuer in group": {slog.Group("req", "who", nestedValuer(bad))},
		"slice":           {"tags", []string{"ok", bad}},
		"map value":       {"hdr", map[string]string{"k": bad}},
		"map key":         {"hdr", map[string]string{bad: "v"}},
	} {
		t.Run(name, func(t *testing.T) {
			line := consoleLine(t, args...)
			mustLogIf(t, textsafe.ContainsUnsafe(line), "unsafe rune in %q", line)
			mustLogIf(t, !strings.Contains(line, `\u009b`) || !strings.Contains(line, `\u202e`), "lost escaped runes: %q", line)
		})
	}
}

func TestConsoleSinkReplacesRawC1Bytes(t *testing.T) {
	mustLogIf(t, strings.Contains(consoleLine(t, "raw", json.RawMessage("[\"\x9b2J\"]")), "\x9b"), "json.RawMessage put raw C1 byte on console")
	var buf bytes.Buffer
	mustNoErr(t, sinkFor(&buf, false).Write([]byte("not json \x9b2J")))
	mustLogIf(t, strings.Contains(buf.String(), "\x9b"), "malformed entry put raw C1 byte on console")
}

func TestConsoleSinkKeepsNestedTextAsIs(t *testing.T) {
	const flag = "\U0001f3f4\U000e0067\U000e0062\U000e0077\U000e006c\U000e0073\U000e007f"
	line := consoleLine(t, slog.Group("g", "s", `say "hé" \ 日本 `+flag, "n", 7), "l", []any{1.5, true, nil})
	want := `g={"s":"say \"hé\" \\ 日本 ` + flag + `","n":7} l=[1.5,true,null]`
	mustLogIf(t, !strings.HasSuffix(line, want), "console line = %q, want suffix %q", line, want)
}

func TestConsoleMalformedEntryIsEscaped(t *testing.T) {
	var buf bytes.Buffer
	mustNoErr(t, sinkFor(&buf, false).Write([]byte("not json \x1b[2J\u202e")))
	mustIf(t, strings.ContainsAny(buf.String(), "\x1b\u202e"), "malformed entry reached terminal raw: %q", buf.String())
}

func TestRingSinkAppendsUnderCap(t *testing.T) {
	r := NewRingSink(3)
	for i := byte('A'); i <= byte('C'); i++ {
		mustNoErr(t, r.Write([]byte{i}))
	}
	got := r.Snapshot()
	mustIf(t, len(got) != 3, "len = %d, want 3", len(got))
	for i, want := range []byte{'A', 'B', 'C'} {
		mustLogIf(t, got[i][0] != want, "got[%d]=%q want %q", i, got[i], want)
	}
}

func TestRingSinkWrapsAtCap(t *testing.T) {
	r := NewRingSink(3)
	for i := byte('A'); i <= byte('E'); i++ {
		_ = r.Write([]byte{i})
	}
	got := r.Snapshot()
	mustIf(t, len(got) != 3, "len = %d, want 3", len(got))
	for i, want := range []byte{'C', 'D', 'E'} {
		mustLogIf(t, got[i][0] != want, "got[%d]=%q want %q", i, got[i], want)
	}
}

func TestRingSinkWriteAfterClose(t *testing.T) {
	r := NewRingSink(2)
	mustNoErr(t, r.Close())
	mustIf(t, r.Write([]byte("x")) != ErrSinkClosed, "Write after Close want ErrSinkClosed")
	mustNoErr(t, r.Close())
}

func TestRingSinkSnapshotDecoded(t *testing.T) {
	r := NewRingSink(4)
	for _, s := range []string{`{"msg":"a","level":"INFO"}`, `{"msg":"b","level":"ERROR"}`, `not json`, `{"msg":"c","level":"INFO"}`} {
		_ = r.Write([]byte(s))
	}
	got := r.SnapshotDecoded()
	mustIf(t, len(got) != 3, "len = %d, want 3", len(got))
	mustLogIf(t, got[0]["msg"] != "a" || got[2]["msg"] != "c", "out of order: %v", got)
}

func TestLogToolsKeepBigIntegers(t *testing.T) {
	_, p := newLogMCPApp(t)
	p.logger.Info("big.entry", "user_id", int64(9007199254740993))
	res, err := p.toolRecent(context.Background(), map[string]any{})
	mustNoErr(t, err)
	b, err := json.Marshal(res)
	mustNoErr(t, err)
	mustLogIf(t, !strings.Contains(string(b), `"user_id":9007199254740993`), "log_recent = %s", b)

	path := filepath.Join(t.TempDir(), "app.log")
	mustNoErr(t, os.WriteFile(path, []byte(`{"msg":"big.entry","user_id":9007199254740993,"status":200}`+"\n"), 0o600))
	entries, _, err := tailFile(t.Context(), path, 10, 1<<20, keepAll)
	mustIf(t, err != nil || len(entries) != 1, "tailFile = %v, %v", entries, err)
	b, _ = json.Marshal(entries[0])
	mustLogIf(t, !strings.Contains(string(b), `"user_id":9007199254740993`), "tailed entry = %s", b)
	mustLogIf(t, entries[0]["status"] != float64(200), "status = %T %v", entries[0]["status"], entries[0]["status"])
}

func TestDecodedEntryKeepsTheRecordsOwnFields(t *testing.T) {
	for _, addSource := range []bool{false, true} {
		ring := NewRingSink(4)
		logger := slog.New(slog.NewJSONHandler(sinkWriter{ring}, &slog.HandlerOptions{AddSource: addSource}))
		logger.Info("booked", "time", "tomorrow", "level", 3, "msg", map[string]any{"a": 1}, "source", "phone", "room", "b")
		logger.WithGroup("order").Warn("late", "time", "noon")
		got := ring.SnapshotDecoded()
		mustIf(t, len(got) != 2, "AddSource %v: %d entries, want 2", addSource, len(got))
		_, err := time.Parse(time.RFC3339, fmt.Sprint(got[0]["time"]))
		mustLogIf(t, err != nil || got[0]["level"] != "INFO" || got[0]["msg"] != "booked", "AddSource %v: %v", addSource, got[0])
		srcKey := "source"
		if addSource {
			srcKey = "attr.source"
		}
		bad := got[0]["attr.time"] != "tomorrow" || fmt.Sprint(got[0]["attr.level"]) != "3" || got[0]["attr.msg"] == nil || got[0][srcKey] != "phone" || got[0]["room"] != "b"
		mustLogIf(t, bad, "AddSource %v: attr lost: %v", addSource, got[0])
		_, renamed := got[1]["attr.time"]
		mustLogIf(t, renamed || got[1]["msg"] != "late", "AddSource %v: grouped attr renamed: %v", addSource, got[1])
	}
}

func TestDecodedEntryLosesNoAttribute(t *testing.T) {
	const line = `{"time":"T","level":"INFO","msg":"same","msg":"same","level":9007199254740993,"attr.time":"explicit","time":"mine"}`
	got := decodeLogEntry([]byte(line))
	want := map[string]string{"time": "T", "level": "INFO", "msg": "same", "attr.msg": "same", "attr.level": "9007199254740993", "attr.time": "explicit", "attr.attr.time": "mine"}
	for name, val := range want {
		mustLogIf(t, fmt.Sprint(got[name]) != val, "%s = %v, want %s", name, got[name], val)
	}
	mustLogIf(t, len(got) != len(want), "decoded %v", got)
	for _, bad := range []string{`{"msg":"a",}`, `{"msg":"a"} {}`, `{"time":"T","msg":"cut`, `null`, `[]`, `"msg"`} {
		mustLogIf(t, decodeLogEntry([]byte(bad)) != nil, "%s decoded non-nil", bad)
	}
	noMsg := decodeLogEntry([]byte(` { "time" : "T" , "time" : "mine" , "user" : 1 } `))
	mustLogIf(t, noMsg["time"] != "T" || noMsg["attr.time"] != "mine" || len(noMsg) != 3, "noMsg = %v", noMsg)
}

func TestRingSinkOnlyWithMCP(t *testing.T) {
	for _, mcp := range []bool{false, true} {
		p := New(Config{Sinks: []Sink{discardSink{}}, Console: ConsoleOff, EnableMCP: mcp})
		sinks, err := p.buildSinks(framework.NewApp(), p.cfg)
		mustNoErr(t, err)
		mustLogIf(t, (p.ring != nil) != mcp || len(sinks) != map[bool]int{false: 1, true: 2}[mcp], "EnableMCP=%v ring=%v sinks=%d", mcp, p.ring != nil, len(sinks))
	}
}

func TestReadLineCappedAppliesLimitAtEOF(t *testing.T) {
	for _, term := range []string{"", "\n"} {
		for _, size := range []int{5, 6} {
			line, over, err := readLineCapped(bufio.NewReader(strings.NewReader(strings.Repeat("x", size)+term)), 5)
			mustIf(t, err != nil && !errors.Is(err, io.EOF), "err = %v", err)
			mustLogIf(t, (line == nil) != (size > 5) || over != (size > 5), "size=%d term=%q line=%q over=%v", size, term, line, over)
		}
	}
}

func TestTailFileSkipsOverlongLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.log")
	content := `{"msg":"before"}` + "\n" + `{"msg":"huge","blob":"` + strings.Repeat("x", 2<<20) + `"}` + "\n" + `{"msg":"after1"}` + "\n" + `{"msg":"after2"}` + "\n"
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o600))
	entries, _, err := tailFileWithWindow(t.Context(), path, 10, int64(len(content)), keepAll)
	mustNoErr(t, err)
	var msgs []string
	for _, e := range entries {
		m, _ := e["msg"].(string)
		msgs = append(msgs, m)
	}
	mustLogIf(t, strings.Join(msgs, ",") != "before,after1,after2", "entries = %q", strings.Join(msgs, ","))
}

func TestTailFileStopsWhenTheCallerIsGone(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for name, content := range map[string]string{
		"whole line":          `{"msg":"a"}` + "\n",
		"one unfinished line": strings.Repeat("x", 3<<20),
	} {
		path := filepath.Join(t.TempDir(), "server.log")
		mustNoErr(t, os.WriteFile(path, []byte(content), 0o600))
		_, _, err := tailFile(ctx, path, 1, 2<<20, keepAll)
		mustLogIf(t, !errors.Is(err, context.Canceled), "%s: err = %v", name, err)
	}
}

func TestTailFileNamesALongLineAtTheEnd(t *testing.T) {
	for name, tc := range map[string]struct {
		last string
		want bool
	}{
		"long and unfinished": {strings.Repeat("x", 2<<20), true},
		"long and finished":   {strings.Repeat("x", 2<<20) + "\n", true},
		"short, unfinished":   {`{"msg":"b"}`, false},
		"no last line":        {"", false},
	} {
		path := filepath.Join(t.TempDir(), "server.log")
		mustNoErr(t, os.WriteFile(path, []byte(`{"msg":"a"}`+"\n"+tc.last), 0o600))
		_, left, err := tailFile(t.Context(), path, 10, 4<<20, keepAll)
		mustLogIf(t, err != nil || left.overlong != tc.want, "%s: left=%+v err=%v", name, left, err)
	}
}

func TestTailWindowStartsAtCompleteLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.jsonl")
	const first, last = "{\"id\":1}\n", "{\"id\":2}\n"
	mustNoErr(t, os.WriteFile(path, []byte(first+last), 0o600))
	got, _, err := tailFileWithWindow(t.Context(), path, 1, int64(len(last)), keepAll)
	mustIf(t, err != nil || len(got) != 1, "tail = %v, %v", got, err)
}

func TestReadLineCappedRejectsOverlongUnterminatedLine(t *testing.T) {
	line, _, err := readLineCapped(bufio.NewReader(strings.NewReader("12345")), 4)
	mustIf(t, line != nil || !errors.Is(err, io.EOF), "line=%q err=%v", line, err)
}

func TestDecodedLogsSkipNullEntries(t *testing.T) {
	const data = "null\n{\"id\":1}\n"
	path := filepath.Join(t.TempDir(), "log.jsonl")
	mustNoErr(t, os.WriteFile(path, []byte(data), 0o600))
	got, _, err := tailFile(t.Context(), path, 2, 1<<20, keepAll)
	mustLogIf(t, err != nil || len(got) != 1 || got[0] == nil, "tail = %v, %v", got, err)
	ring := NewRingSink(2)
	for _, line := range strings.Split(strings.TrimSpace(data), "\n") {
		mustNoErr(t, ring.Write([]byte(line)))
	}
	snap := ring.SnapshotDecoded()
	mustIf(t, len(snap) != 1 || snap[0] == nil, "snapshot = %v", snap)
}

func TestDefaultFileSinkDeployShape(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ephemeral := deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}
	shared := deploy.Shape{Replicas: 2, Disk: deploy.Shared}

	_, fileOnly := newConsoleApp(t, Config{Console: ConsoleOff})
	got := fileOnly.CheckDeployShape(ephemeral)
	mustIf(t, len(got) != 1 || got[0].Refuse, "fileOnly ephemeral: %+v", got)
	mustIf(t, len(fileOnly.CheckDeployShape(deploy.Shape{Replicas: 1, Disk: deploy.Persistent})) != 0, "fileOnly persistent")

	_, withConsole := newConsoleApp(t, Config{Console: ConsoleOn})
	mustIf(t, len(withConsole.CheckDeployShape(ephemeral)) != 0, "console on ephemeral")
	got = withConsole.CheckDeployShape(shared)
	mustIf(t, len(got) != 1 || got[0].Refuse, "shared disk: %+v", got)
	mustIf(t, len(withConsole.CheckDeployShape(deploy.Shape{Replicas: 2, Disk: deploy.Persistent})) != 0, "persistent replicas")

	_, ownSink := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, Console: ConsoleOff})
	for _, shape := range []deploy.Shape{ephemeral, shared} {
		mustIf(t, len(ownSink.CheckDeployShape(shape)) != 0, "own sink on %v", shape)
	}
}

func mustNoErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustIf(t testing.TB, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Fatalf(format, args...)
	}
}

func mustLogIf(t testing.TB, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Errorf(format, args...)
	}
}

func waitUntil(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for !cond() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}

type memSink struct {
	mu      sync.Mutex
	entries [][]byte
	closed  bool
}

func (m *memSink) Write(entry []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, append([]byte(nil), entry...))
	return nil
}

func (m *memSink) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	return nil
}

func (m *memSink) lines() [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]byte, len(m.entries))
	for i, e := range m.entries {
		out[i] = append([]byte(nil), e...)
	}
	return out
}

type failingSink struct{ err error }

func (f failingSink) Write([]byte) error { return f.err }
func (f failingSink) Close() error       { return nil }

type discardSink struct{}

func (discardSink) Write([]byte) error { return nil }
func (discardSink) Close() error       { return nil }

type sinkWriter struct{ sink Sink }

func (w sinkWriter) Write(p []byte) (int, error) { return len(p), w.sink.Write(p) }

type errWriter struct{ err error }

func (w errWriter) Write([]byte) (int, error) { return 0, w.err }

type closeTrackingWriter struct {
	bytes.Buffer
	closed bool
}

func (w *closeTrackingWriter) Close() error { w.closed = true; return nil }

type recordingReporter struct {
	mu      sync.Mutex
	reports []ErrorReport
}

func (r *recordingReporter) Report(rep ErrorReport) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reports = append(r.reports, rep)
}

func keepAll(map[string]any) bool { return true }

func fanoutEntry(t *testing.T, msg string, args ...any) []byte {
	t.Helper()
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info(msg, args...)
	return bytes.TrimRight(buf.Bytes(), "\n")
}

func splitLines(t *testing.T, s string) []string {
	t.Helper()
	mustIf(t, s != "" && !strings.HasSuffix(s, "\n"), "output lacks trailing newline: %q", s)
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func sinkFor(w *bytes.Buffer, color bool) *consoleSink {
	on := color
	return ConsoleSink(ConsoleOpts{Writer: w, Color: &on}).(*consoleSink)
}

func consoleLine(t *testing.T, args ...any) string {
	t.Helper()
	var buf bytes.Buffer
	slog.New(newFanoutHandler([]Sink{sinkFor(&buf, false)}, nil)).Info("m", args...)
	return strings.TrimSuffix(buf.String(), "\n")
}

func termIsTTY() bool { return term.IsTerminal(int(os.Stderr.Fd())) }

func hasConsoleSink(p *Plugin) bool {
	h := p.handler.Load()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.sinks {
		if _, ok := s.(*consoleSink); ok {
			return true
		}
	}
	return false
}

func newConsoleApp(t *testing.T, cfg Config) (*framework.App, *Plugin) {
	t.Helper()
	p := New(cfg)
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "test"}))
	app.RegisterPlugin(p)
	mustNoErr(t, app.InitPlugins())
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })
	return app, p
}

func newLogMCPApp(t *testing.T) (*framework.App, *Plugin) {
	t.Helper()
	t.Setenv("GOFASTR_DEV", "")
	t.Setenv("GOFASTR_DEV_MCP", "0")
	return newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, EnableMCP: true, AllowMCPMutation: true, Level: slog.LevelInfo})
}

type roleUser struct{ roles []string }

func (u roleUser) GetRoles() []string { return u.roles }

func callLogTool(app *framework.App, ctx context.Context, name, args string) *mcp.RPCError {
	return app.MCP.HandleRequest(ctx, mcp.Request{
		JSONRPC: "2.0", ID: 1, Method: "tools/call",
		Params: json.RawMessage(`{"name":"` + name + `","arguments":` + args + `}`),
	}).Error
}

func driveAccess(t *testing.T, method, target string, hdr map[string]string) map[string]any {
	t.Helper()
	return driveAccessTrust(t, method, target, hdr, false)
}

func driveAccessTrust(t *testing.T, method, target string, hdr map[string]string, trustXFF bool) map[string]any {
	t.Helper()
	var buf bytes.Buffer
	h := accessMiddleware(slog.New(slog.NewJSONHandler(&buf, nil)), trustXFF)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(method, target, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	h.ServeHTTP(httptest.NewRecorder(), req)
	var entry map[string]any
	mustNoErr(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry))
	return entry
}

func hasRawC0(s string) bool {
	for i := range len(s) {
		if (s[i] < 0x20 && s[i] != '\t' && s[i] != '\n') || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func hasInvisibleLogChar(s string) bool {
	for _, r := range s {
		switch {
		case r >= 0x80 && r <= 0x9F, r >= 0x200B && r <= 0x200F, r == 0xFEFF, r == 0x2060,
			r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
			return true
		}
	}
	return false
}

func okWebhookServer(t *testing.T, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if hits != nil {
			hits.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestWebhookBatchesAndPosts(t *testing.T) {
	var mu sync.Mutex
	var captured [][]json.RawMessage
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var body struct {
			Entries []json.RawMessage `json:"entries"`
		}
		mustLogIf(t, json.NewDecoder(r.Body).Decode(&body) != nil, "decode failed")
		mu.Lock()
		captured = append(captured, body.Entries)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 3, BatchInterval: time.Hour})
	want := []string{`{"i":0}`, `{"i":1}`, `{"i":2}`}
	var entry []byte
	for _, line := range want {
		entry = append(entry[:0], line...)
		mustNoErr(t, s.Write(entry))
	}
	waitUntil(2*time.Second, func() bool { return hits.Load() > 0 })
	mustNoErr(t, s.Close())
	mustIf(t, hits.Load() != 1, "hits = %d, want 1", hits.Load())
	mu.Lock()
	defer mu.Unlock()
	mustIf(t, len(captured) != 1 || len(captured[0]) != len(want), "batches = %v", captured)
	for i, line := range want {
		mustLogIf(t, string(captured[0][i]) != line, "entry %d = %s, want %s", i, captured[0][i], line)
	}
}

func TestWebhookFlushesOnInterval(t *testing.T) {
	var hits atomic.Int32
	srv := okWebhookServer(t, &hits)
	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1000, BatchInterval: 100 * time.Millisecond})
	_ = s.Write([]byte(`{"k":1}`))
	ok := waitUntil(2*time.Second, func() bool { return hits.Load() > 0 })
	_ = s.Close()
	mustIf(t, !ok, "expected interval flush")
}

func TestWebhookCloseFlushesPending(t *testing.T) {
	var hits atomic.Int32
	srv := okWebhookServer(t, &hits)
	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1000, BatchInterval: time.Hour})
	for range 5 {
		_ = s.Write([]byte(`{"k":1}`))
	}
	_ = s.Close()
	mustIf(t, hits.Load() != 1, "close should flush pending; hits=%d", hits.Load())
}

func TestWebhookCloseIsRaceSafe(t *testing.T) {
	s := WebhookSink(okWebhookServer(t, nil).URL, WebhookOpts{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			defer func() { _ = recover() }()
			_ = s.Close()
		})
	}
	wg.Wait()
	mustNoErr(t, s.Close())
}

func TestWebhookWriteAfterClose(t *testing.T) {
	s := WebhookSink(okWebhookServer(t, nil).URL, WebhookOpts{})
	mustNoErr(t, s.Close())
	mustIf(t, s.Write([]byte(`{"a":1}`)) != ErrSinkClosed, "Write after Close want ErrSinkClosed")
	mustNoErr(t, s.Close())
}

func TestWebhookWriteRacingCloseRefuses(t *testing.T) {
	s := WebhookSink(okWebhookServer(t, nil).URL, WebhookOpts{}).(*webhookSink)
	s.mu.Lock()
	wrote := make(chan error, 1)
	go func() { wrote <- s.Write([]byte(`{"a":1}`)) }()
	time.Sleep(20 * time.Millisecond)
	s.closeOnce.Do(func() { close(s.closed) })
	s.mu.Unlock()
	mustLogIf(t, <-wrote != ErrSinkClosed, "Write racing Close want ErrSinkClosed")
	_ = s.Close()
}

func TestWebhookCloseInterruptsRetry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer srv.Close()
	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1, BatchInterval: time.Hour, MaxRetries: 20, Timeout: 100 * time.Millisecond})
	_ = s.Write([]byte(`{"k":1}`))
	time.Sleep(50 * time.Millisecond)
	closed, start := make(chan struct{}), time.Now()
	go func() { _ = s.Close(); close(closed) }()
	select {
	case <-closed:
		mustIf(t, time.Since(start) > 2*time.Second, "Close took %v", time.Since(start))
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not interrupt retry")
	}
}

func blockingWebhookSink(t *testing.T, timeout time.Duration) *webhookSink {
	t.Helper()
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-block
		w.WriteHeader(http.StatusOK)
	}))
	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1000, BatchInterval: time.Hour, QueueSize: 2, Timeout: timeout, MaxRetries: 0}).(*webhookSink)
	t.Cleanup(func() { _ = s.Close(); close(block); srv.Close() })
	return s
}

func TestWebhookDroppedCounterAdvances(t *testing.T) {
	s := blockingWebhookSink(t, 20*time.Millisecond)
	for range 50 {
		_ = s.Write([]byte(`{"k":1}`))
	}
	mustIf(t, s.Dropped() == 0, "Dropped() == 0 after overfilling QueueSize=2")
}

func TestWebhookDropsOldestWhenQueueFull(t *testing.T) {
	s := blockingWebhookSink(t, 50*time.Millisecond)
	done := make(chan struct{})
	go func() {
		for range 100 {
			_ = s.Write([]byte(`{"k":1}`))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Write blocked when queue full")
	}
}

func TestWebhookRefusesRedirects(t *testing.T) {
	var leaked, hits atomic.Int32
	other := okWebhookServer(t, &leaked)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1, BatchInterval: time.Hour, Headers: map[string]string{"X-API-Key": "k"}})
	_ = s.Write([]byte(`{"i":1}`))
	waitUntil(2*time.Second, func() bool { return hits.Load() > 0 })
	_ = s.Close()
	mustIf(t, hits.Load() == 0, "webhook never posted")
	mustIf(t, leaked.Load() != 0, "redirect target got %d requests", leaked.Load())
}

func TestWebhookNoRetryOn4xx(t *testing.T) {
	for _, code := range []int{http.StatusMultipleChoices, http.StatusUnauthorized, http.StatusRequestEntityTooLarge, 499} {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(code)
		}))
		s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1, BatchInterval: time.Hour, MaxRetries: 3})
		_ = s.Write([]byte(`{"i":1}`))
		waitUntil(2*time.Second, func() bool { return hits.Load() > 0 })
		time.Sleep(600 * time.Millisecond)
		_ = s.Close()
		srv.Close()
		mustLogIf(t, hits.Load() != 1, "status %d: posted %d times, want 1", code, hits.Load())
	}
}

func TestWebhookRetriesOn5xx(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1, BatchInterval: time.Hour, MaxRetries: 3})
	_ = s.Write([]byte(`{"i":1}`))
	waitUntil(3*time.Second, func() bool { return hits.Load() >= 2 })
	_ = s.Close()
	mustIf(t, hits.Load() != 2, "posted %d times, want 2", hits.Load())
}

func TestWebhookContentTypeIsForcedWhateverTheKeyCase(t *testing.T) {
	got := make(chan http.Header, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case got <- r.Header.Clone():
		default:
		}
	}))
	defer srv.Close()
	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1, Headers: map[string]string{"content-type": "text/plain", "x-source": "app"}})
	_ = s.Write([]byte(`{"i":1}`))
	select {
	case h := <-got:
		mustLogIf(t, !slices.Equal(h.Values("Content-Type"), []string{"application/json"}), "Content-Type = %q", h.Values("Content-Type"))
		mustLogIf(t, h.Get("X-Source") != "app", "X-Source = %q", h.Get("X-Source"))
	case <-time.After(5 * time.Second):
		t.Fatal("no batch arrived")
	}
	mustNoErr(t, s.Close())
}

func TestWebhookGiveUpWarningHidesURLCredential(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	mustNoErr(t, err)
	addr := ln.Addr().String()
	_ = ln.Close()
	const pathSecret, querySecret = "XXpathSecretXX", "XXquerySecretXX"
	url := "http://" + addr + "/services/T000/B000/" + pathSecret + "?token=" + querySecret

	var ws *webhookSink
	got := outputtest.Stderr(t, func() {
		s := WebhookSink(url, WebhookOpts{BatchSize: 1, BatchInterval: 10 * time.Millisecond, MaxRetries: 1, Timeout: time.Second})
		ws = s.(*webhookSink)
		mustNoErr(t, s.Write([]byte(`{"msg":"x"}`)))
		waitUntil(5*time.Second, func() bool { return ws.GaveUp() > 0 })
		_ = s.Close()
	})
	mustIf(t, ws.GaveUp() == 0 || !strings.Contains(got, "gave up"), "stderr = %q", got)
	for _, secret := range []string{pathSecret, querySecret} {
		mustLogIf(t, strings.Contains(got, secret), "warning leaked %q: %q", secret, got)
	}
	mustLogIf(t, !strings.Contains(got, addr), "warning missing host %q: %q", addr, got)
}

func TestWebhookRequestBuildErrorHidesURL(t *testing.T) {
	const secret = "XXsecretXX"
	s := &webhookSink{url: "http://example.invalid/" + secret + "\x7f", opts: WebhookOpts{Method: "POST", Timeout: time.Second}}
	err := s.postOnce([]byte(`{}`))
	mustIf(t, err == nil, "expected request-build error")
	mustLogIf(t, strings.Contains(err.Error(), secret), "request-build error leaked URL: %q", err.Error())
}

type panicTransport struct{}

func (panicTransport) RoundTrip(*http.Request) (*http.Response, error) {
	panic("host transport exploded")
}

func TestWebhookClientPanicContained(t *testing.T) {
	s := WebhookSink("http://receiver.invalid/hook", WebhookOpts{
		BatchSize: 1, BatchInterval: time.Hour, HTTPClient: &http.Client{Transport: panicTransport{}},
	})
	ws := s.(*webhookSink)
	ws.warnInterval = time.Hour
	ws.lastWarnAt.Store(time.Now().UnixNano())
	mustNoErr(t, s.Write([]byte(`{"i":1}`)))
	waitUntil(2*time.Second, func() bool { return ws.GaveUp() > 0 })
	mustIf(t, ws.GaveUp() != 1, "GaveUp = %d, want 1", ws.GaveUp())
	mustNoErr(t, s.Close())
}

func TestDevLoopAutoEnablesMCPTools(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	app, _ := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}})
	got := map[string]bool{}
	for _, tool := range app.MCP.ListTools() {
		got[tool.Name] = true
	}
	for _, want := range []string{"log_recent", "log_filter", "log_metrics", "log_set_level"} {
		mustLogIf(t, !got[want], "dev loop did not auto-enable %q", want)
	}
}

type devtoolsAccessCase struct {
	name, dev, tool, args, header string
	explicit, logged              bool
}

func runDevtoolsAccessCase(t *testing.T, tc devtoolsAccessCase) {
	t.Helper()
	t.Setenv("GOFASTR_DEV", tc.dev)
	t.Setenv("GOFASTR_ENV", "")
	t.Setenv("GOFASTR_DEV_MCP", "")
	ring := NewRingSink(10)
	app, _ := newConsoleApp(t, Config{Sinks: []Sink{ring}, Console: ConsoleOff, EnableMCP: tc.explicit, MCPGate: func(context.Context) error { return nil }})
	app.Router().Post("/mcp", app.MCP.ServeSSE("/mcp"))
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tc.tool+`","arguments":`+cmp.Or(tc.args, `{"level":"INFO"}`)+`}}`))
	req.Host = "localhost"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if tc.header != "" {
		req.Header.Set("X-Gofastr-Devtools", tc.header)
	}
	res := httptest.NewRecorder()
	app.Router().ServeHTTP(res, req)
	mustIf(t, tc.tool == "log_filter" && strings.Contains(res.Body.String(), "entries") == (tc.args != ""), "call answered %d %s", res.Code, res.Body)
	logged := slices.ContainsFunc(ring.SnapshotDecoded(), func(e map[string]any) bool { return e["msg"] == "http.access" })
	mustLogIf(t, logged != tc.logged, "logged = %v, want %v", logged, tc.logged)
}

func TestAccessLogLeavesOutDevtoolsReadsInDev(t *testing.T) {
	for _, tc := range []devtoolsAccessCase{
		{name: "the panel reads the log", dev: "1", tool: "log_filter", header: "1"},
		{name: "another MCP client reads the log", dev: "1", tool: "log_filter", logged: true},
		{name: "the panel's read fails", dev: "1", tool: "log_filter", args: `{"since_ts":"yesterday"}`, header: "1", logged: true},
		{name: "the header on a call that changes the level", dev: "1", tool: "log_set_level", header: "1", logged: true},
		{name: "the header on a call of another tool", dev: "1", tool: "log_metrics", header: "1", logged: true},
		{name: "the header on a tool that does not exist", dev: "1", tool: "nope", header: "1", logged: true},
		{name: "outside dev", tool: "log_filter", header: "1", explicit: true, logged: true},
	} {
		t.Run(tc.name, func(t *testing.T) { runDevtoolsAccessCase(t, tc) })
	}
}

func TestNoDevNoMCPToolsOnZeroConfig(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "")
	app, _ := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}})
	for _, tool := range app.MCP.ListTools() {
		mustIf(t, tool.Name == "log_recent" || tool.Name == "log_set_level", "zero Config registered %s", tool.Name)
	}
}

func TestMCPToolsCarryListingHints(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	const read = `{"readOnlyHint":true,"destructiveHint":false,"idempotentHint":true,"openWorldHint":false}`
	const toggle = `{"readOnlyHint":false,"destructiveHint":false,"idempotentHint":true,"openWorldHint":false}`
	want := map[string]string{"log_recent": read, "log_filter": read, "log_metrics": read, "log_set_level": toggle}
	app, _ := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}})
	got := map[string]string{}
	for _, tool := range app.MCP.ListTools() {
		raw, _ := json.Marshal(tool.Annotations)
		got[tool.Name] = string(raw)
	}
	for name, hints := range want {
		mustLogIf(t, got[name] != hints, "%s: annotations %s, want %s", name, got[name], hints)
	}
}

func callToolNoPanic(t *testing.T, name string, fn func(context.Context, map[string]any) (any, error), params map[string]any) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("SECURITY: [crash] %s panicked on %v: %v", name, params, r)
		}
	}()
	_, _ = fn(context.Background(), params)
}

func TestMCPArgsAdversarialNoPanic(t *testing.T) {
	_, p := newLogMCPApp(t)
	p.logger.Info("seed.entry", "path", "/x")
	shapes := []map[string]any{
		{"limit": 1e308}, {"limit": 9.3e18}, {"limit": "50"}, {"limit": []any{1}},
		{"limit": -1}, {"limit": 0.5}, {"level": 7}, {"level": []string{"ERROR"}},
		{"msg": 42}, {"historical": "true"}, {"request_id": false},
		{"since_ts": 1.7e9}, {"until_ts": []string{"x"}},
	}
	for _, tool := range []struct {
		name string
		fn   func(context.Context, map[string]any) (any, error)
	}{{"log_recent", p.toolRecent}, {"log_filter", p.toolFilter}, {"log_set_level", p.toolSetLevel}} {
		for _, params := range shapes {
			callToolNoPanic(t, tool.name, tool.fn, params)
		}
	}
	res, err := p.toolRecent(context.Background(), map[string]any{"limit": 1e308})
	if err == nil {
		entries, _ := res.(map[string]any)["entries"].([]map[string]any)
		mustLogIf(t, len(entries) > p.ring.Cap(), "SECURITY: [resource] limit 1e308 returned %d > cap %d", len(entries), p.ring.Cap())
	}
}

func TestFilterTimestampTypeConfusionErr(t *testing.T) {
	_, p := newLogMCPApp(t)
	p.logger.Info("e1")
	for name, v := range map[string]any{"since_ts": 1767225600, "until_ts": 1767225600.5} {
		_, err := p.toolFilter(context.Background(), map[string]any{name: v})
		mustLogIf(t, err == nil, "SECURITY: [validation] %s=%v silently ignored", name, v)
	}
	_, err := p.toolFilter(context.Background(), map[string]any{"since_ts": "yesterday"})
	mustLogIf(t, err == nil, "malformed since_ts string did not error")
}

func TestSetLevelRefusesUnauthenticatedCaller(t *testing.T) {
	app, p := newLogMCPApp(t)
	before := p.level.Level()
	err := callLogTool(app, context.Background(), "log_set_level", `{"level":"DEBUG"}`)
	mustIf(t, err == nil, "SECURITY: [authz] log_set_level ran unauthenticated")
	mustLogIf(t, !strings.Contains(err.Message, "not found"), "wrong refusal: %q", err.Message)
	mustLogIf(t, p.level.Level() != before, "level changed despite refusal")
}

func TestSetLevelHiddenFromUnauthenticatedList(t *testing.T) {
	app, _ := newLogMCPApp(t)
	resp := app.MCP.HandleRequest(context.Background(), mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
	blob, _ := json.Marshal(resp.Result)
	mustLogIf(t, strings.Contains(string(blob), "log_set_level") || strings.Contains(string(blob), "log_recent"), "SECURITY: [disclosure] listed to anon: %s", blob)

	authed := app.MCP.HandleRequest(handler.SetUser(context.Background(), roleUser{roles: []string{"admin"}}), mcp.Request{JSONRPC: "2.0", ID: 2, Method: "tools/list"})
	authedBlob, _ := json.Marshal(authed.Result)
	mustLogIf(t, !strings.Contains(string(authedBlob), "log_recent"), "read-only tools vanished for admin")
}

func TestDevImpliedSetLevelStaysUngated(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	app, _ := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}})
	mustIf(t, callLogTool(app, context.Background(), "log_set_level", `{"level":"DEBUG"}`) != nil, "dev-implied log_set_level refused")
}

func TestExplicitMutationStaysGatedUnderDev(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	app, _ := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, EnableMCP: true, AllowMCPMutation: true})
	mustIf(t, callLogTool(app, context.Background(), "log_set_level", `{"level":"DEBUG"}`) == nil, "explicit log_set_level ran unauthenticated under dev")
}

func TestLogReadToolsRefuseAnonCaller(t *testing.T) {
	app, _ := newLogMCPApp(t)
	for _, tc := range []struct{ name, args string }{
		{"log_recent", `{"level":"DEBUG"}`}, {"log_filter", `{"level":"DEBUG"}`}, {"log_metrics", `{}`},
	} {
		err := callLogTool(app, context.Background(), tc.name, tc.args)
		mustLogIf(t, err == nil || !strings.Contains(err.Message, "not found"), "SECURITY: [authz] %s err=%v", tc.name, err)
	}
	list := app.MCP.HandleRequest(context.Background(), mcp.Request{JSONRPC: "2.0", ID: 2, Method: "tools/list"})
	blob, _ := json.Marshal(list.Result)
	for _, name := range []string{"log_recent", "log_filter", "log_metrics"} {
		mustLogIf(t, strings.Contains(string(blob), name), "SECURITY: [disclosure] %s listed to anon", name)
	}
	admin := handler.SetUser(context.Background(), roleUser{roles: []string{"admin"}})
	mustLogIf(t, callLogTool(app, admin, "log_recent", `{}`) != nil, "log_recent refused admin")
}

func TestLogFilterSurfacesHistoricalReadError(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "real.log"), filepath.Join(dir, "link.log")
	mustNoErr(t, os.WriteFile(target, []byte(`{"msg":"x"}`+"\n"), 0o600))
	mustNoErr(t, os.Symlink(target, link))
	p := &Plugin{ring: NewRingSink(4), resolvedFilePath: link}
	_, err := p.toolFilter(context.Background(), map[string]any{"historical": true})
	mustIf(t, err == nil || !strings.Contains(err.Error(), "refuses symlink"), "err = %v, want symlink refusal", err)
}

func TestLogToolsRequireAdmin(t *testing.T) {
	app, p := newLogMCPApp(t)
	before := p.level.Level()
	member := handler.SetUser(context.Background(), roleUser{roles: []string{"member"}})
	admin := handler.SetUser(context.Background(), roleUser{roles: []string{"admin"}})
	for _, tool := range []string{"log_recent", "log_filter", "log_metrics"} {
		mustLogIf(t, callLogTool(app, member, tool, `{}`) == nil, "SECURITY: %s ran for member", tool)
		mustLogIf(t, callLogTool(app, admin, tool, `{}`) != nil, "%s refused admin", tool)
	}
	mustLogIf(t, callLogTool(app, member, "log_set_level", `{"level":"DEBUG"}`) == nil, "log_set_level ran for member")
	mustIf(t, p.level.Level() != before, "member changed level")
	mustLogIf(t, callLogTool(app, admin, "log_set_level", `{"level":"DEBUG"}`) != nil, "log_set_level refused admin")
}

func TestLogMCPGateOverridesRole(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "")
	t.Setenv("GOFASTR_DEV_MCP", "0")
	app, _ := newConsoleApp(t, Config{
		Sinks: []Sink{discardSink{}}, EnableMCP: true, AllowMCPMutation: true, Level: slog.LevelInfo,
		MCPGate: framework.MCPRequireRole("ops"),
	})
	admin := handler.SetUser(context.Background(), roleUser{roles: []string{"admin"}})
	ops := handler.SetUser(context.Background(), roleUser{roles: []string{"ops"}})
	for tool, args := range map[string]string{"log_recent": `{}`, "log_set_level": `{"level":"WARN"}`} {
		mustLogIf(t, callLogTool(app, admin, tool, args) == nil, "%s admitted admin under ops gate", tool)
		mustLogIf(t, callLogTool(app, ops, tool, args) != nil, "%s refused ops under ops gate", tool)
	}
}

func TestLogMCPGateHoldsInDev(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "")
	app, _ := newConsoleApp(t, Config{
		Sinks: []Sink{discardSink{}}, EnableMCP: true, Level: slog.LevelInfo,
		MCPGate: framework.MCPRequireRole("ops"),
	})
	member := handler.SetUser(context.Background(), roleUser{roles: []string{"member"}})
	ops := handler.SetUser(context.Background(), roleUser{roles: []string{"ops"}})
	for _, tool := range []string{"log_recent", "log_filter", "log_metrics"} {
		mustLogIf(t, callLogTool(app, member, tool, `{}`) == nil, "SECURITY: %s skipped MCPGate in dev", tool)
		mustLogIf(t, callLogTool(app, ops, tool, `{}`) != nil, "%s refused ops in dev", tool)
	}
	implied, _ := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, Level: slog.LevelInfo, MCPGate: framework.MCPRequireRole("ops")})
	mustLogIf(t, callLogTool(implied, context.Background(), "log_recent", `{}`) != nil, "dev-implied log_recent refused dev agent")
}

func TestLogMCPToolsRefuseTenantAdmin(t *testing.T) {
	app, p := newLogMCPApp(t)
	platformAdmin := handler.SetUser(context.Background(), roleUser{roles: []string{"admin"}})
	tenantAdmin := tenant.SetTenantID(platformAdmin, "acme")
	for tool, args := range map[string]string{"log_recent": `{}`, "log_filter": `{}`, "log_metrics": `{}`, "log_set_level": `{"level":"DEBUG"}`} {
		mustLogIf(t, callLogTool(app, tenantAdmin, tool, args) == nil, "SECURITY: %s allowed tenant admin", tool)
		mustLogIf(t, callLogTool(app, platformAdmin, tool, args) != nil, "%s refused platform admin", tool)
	}
	mustIf(t, p.level.Level() != slog.LevelDebug, "platform admin did not change level; got %v", p.level.Level())
}

func TestExplicitReadToolsStayGatedInDev(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "")
	app, _ := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, EnableMCP: true, Level: slog.LevelInfo})
	anon := context.Background()
	member := handler.SetUser(anon, roleUser{roles: []string{"member"}})
	admin := handler.SetUser(anon, roleUser{roles: []string{"admin"}})
	for _, tool := range []string{"log_recent", "log_filter", "log_metrics"} {
		mustLogIf(t, callLogTool(app, anon, tool, `{}`) == nil, "SECURITY: %s ran unauth under dev", tool)
		mustLogIf(t, callLogTool(app, member, tool, `{}`) == nil, "SECURITY: %s ran for member under dev", tool)
		mustLogIf(t, callLogTool(app, admin, tool, `{}`) != nil, "%s refused admin under dev", tool)
	}
	implied, _ := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, Level: slog.LevelInfo})
	implied.MCP.UnregisterDevImpliedTools()
	assertDevImpliedLogToolsWithdrawn(t, implied)
}

func assertDevImpliedLogToolsWithdrawn(t *testing.T, app *framework.App) {
	t.Helper()
	anon := context.Background()
	resp := app.MCP.HandleRequest(anon, mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
	mustIf(t, resp.Error != nil, "tools/list: %v", resp.Error)
	raw, err := json.Marshal(resp.Result)
	mustNoErr(t, err)
	var list struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	mustNoErr(t, json.Unmarshal(raw, &list))
	forbidden := map[string]bool{"log_recent": true, "log_filter": true, "log_metrics": true, "log_set_level": true}
	for _, tool := range list.Tools {
		mustLogIf(t, forbidden[tool.Name], "SECURITY: %s stayed listed after UnregisterDevImpliedTools", tool.Name)
	}
	mustLogIf(t, callLogTool(app, anon, "log_metrics", `{}`) == nil, "SECURITY: log_metrics answered after withdraw")
}

func TestLogFilterWindowAndLevelNarrowEntries(t *testing.T) {
	entry := map[string]any{"time": "2026-05-20T12:00:00Z", "level": "WARN", "msg": "payment failed", "path": "/pay", "request_id": "r1"}
	for name, c := range map[string]struct {
		params map[string]any
		entry  map[string]any
		want   bool
	}{
		"no filter":                  {map[string]any{}, entry, true},
		"since before the entry":     {map[string]any{"since_ts": "2026-05-20T11:59:59Z"}, entry, true},
		"since after the entry":      {map[string]any{"since_ts": "2026-05-20T12:00:01Z"}, entry, false},
		"until after the entry":      {map[string]any{"until_ts": "2026-05-20T12:00:00.5Z"}, entry, true},
		"until before the entry":     {map[string]any{"until_ts": "2026-05-20T11:00:00Z"}, entry, false},
		"an empty since is no bound": {map[string]any{"since_ts": ""}, map[string]any{"msg": "no time"}, true},
		"a window and no time":       {map[string]any{"since_ts": "2026-05-20T11:00:00Z"}, map[string]any{"msg": "no time"}, false},
		"a window and a bad time":    {map[string]any{"until_ts": "2026-05-21T00:00:00Z"}, map[string]any{"time": "noon"}, false},
		"level at the entry's":       {map[string]any{"level": "warning"}, entry, true},
		"level above the entry's":    {map[string]any{"level": "error"}, entry, false},
		"a level it does not know":   {map[string]any{"level": "loud"}, entry, true},
		"another request":            {map[string]any{"request_id": "r2"}, entry, false},
		"a path it does not hold":    {map[string]any{"path": "/refund"}, entry, false},
	} {
		f, err := entryFilterFrom(c.params)
		mustNoErr(t, err)
		mustLogIf(t, f.match(c.entry) != c.want, "%s: match = %v, want %v", name, !c.want, c.want)
	}
}

type failingBody struct {
	*httptest.ResponseRecorder
	keep int
}

func (f failingBody) Write(p []byte) (int, error) {
	if f.keep < 0 {
		return 0, io.ErrClosedPipe
	}
	return f.keep, nil
}

type dataWithErr struct {
	data string
	err  error
}

func (d *dataWithErr) Read(p []byte) (int, error) {
	n := copy(p, d.data)
	d.data = d.data[n:]
	return n, d.err
}

func TestAccessWriterReadFromCountsWhatReachedTheClient(t *testing.T) {
	for name, c := range map[string]struct {
		keep   int
		status int
		src    io.Reader
		n      int64
		err    error
	}{
		"after a status the copy is counted": {0, http.StatusCreated, strings.NewReader("made"), 4, nil},
		"a reader that fails at once":        {0, 0, &dataWithErr{err: io.ErrUnexpectedEOF}, 0, io.ErrUnexpectedEOF},
		"data that ends with its last read":  {0, 0, &dataWithErr{data: "tail", err: io.EOF}, 4, nil},
		"data cut off by an error":           {0, 0, &dataWithErr{data: "part", err: io.ErrUnexpectedEOF}, 4, io.ErrUnexpectedEOF},
		"a client that is gone":              {-1, 0, strings.NewReader("lost"), 0, io.ErrClosedPipe},
		"a client that takes less":           {3, 0, strings.NewReader("lost"), 3, io.ErrShortWrite},
	} {
		rec := httptest.NewRecorder()
		rw := &countingResponseWriter{ResponseWriter: rec, status: http.StatusOK}
		if c.keep != 0 {
			rw.ResponseWriter = failingBody{rec, c.keep}
		}
		if c.status != 0 {
			rw.WriteHeader(c.status)
		}
		n, err := rw.ReadFrom(c.src)
		mustLogIf(t, n != c.n || err != c.err || rw.bytes != c.n, "%s: ReadFrom = %d, %v with %d bytes counted; want %d, %v", name, n, err, rw.bytes, c.n, c.err)
	}
}

type pushingWriter struct {
	http.ResponseWriter
	pushed string
}

func (p *pushingWriter) Push(target string, _ *http.PushOptions) error { p.pushed = target; return nil }

func TestAccessWriterPushAndHijackNeedAWriterThatCan(t *testing.T) {
	plain := &countingResponseWriter{ResponseWriter: httptest.NewRecorder()}
	conn, buf, err := plain.Hijack()
	mustIf(t, conn != nil || buf != nil || !errors.Is(err, http.ErrNotSupported), "Hijack on a recorder = %v, %v, %v", conn, buf, err)
	mustIf(t, !errors.Is(plain.Push("/app.css", nil), http.ErrNotSupported), "Push on a recorder did not report ErrNotSupported")
	under := &pushingWriter{ResponseWriter: httptest.NewRecorder()}
	mustNoErr(t, (&countingResponseWriter{ResponseWriter: under}).Push("/app.css", nil))
	mustIf(t, under.pushed != "/app.css", "the writer was pushed %q", under.pushed)
}

func TestRemoteAddrReadsForwardingHeadersOnlyWhenTrusted(t *testing.T) {
	for name, c := range map[string]struct {
		trust       bool
		header, val string
		want        string
	}{
		"untrusted X-Real-IP":       {false, "X-Real-IP", "203.0.113.9", "10.0.0.1:5555"},
		"trusted X-Real-IP":         {true, "X-Real-IP", "203.0.113.9", "203.0.113.9"},
		"trusted X-Real-IP, junk":   {true, "X-Real-IP", "not an address", "10.0.0.1:5555"},
		"trusted X-Forwarded, junk": {true, "X-Forwarded-For", "203.0.113.7, not an address", "10.0.0.1:5555"},
		"trusted, no header":        {true, "X-Unrelated", "203.0.113.9", "10.0.0.1:5555"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "10.0.0.1:5555"
		r.Header.Set(c.header, c.val)
		mustLogIf(t, remoteAddr(r, c.trust) != c.want, "%s: remote = %q, want %q", name, remoteAddr(r, c.trust), c.want)
	}
}

func TestStateDirAndFileSinksNameWhatTheyNeed(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir, err := stateDir("notes")
	mustIf(t, err != nil || dir != filepath.Join(home, ".local", "state", "notes"), "stateDir = %q, %v", dir, err)
	_, err = stateDir("")
	mustIf(t, err == nil || !strings.Contains(err.Error(), "non-empty app name"), "stateDir of no app = %v", err)
	sink, err := DefaultFileSink("", FileOpts{})
	mustIf(t, sink != nil || err == nil || !strings.Contains(err.Error(), "non-empty app name"), "DefaultFileSink of no app = %v, %v", sink, err)

	blocker := filepath.Join(home, "a-file")
	mustNoErr(t, os.WriteFile(blocker, nil, 0o600))
	under := filepath.Join(blocker, "logs", "server.log")
	sink, err = FileSink(under, FileOpts{})
	mustIf(t, sink != nil || err == nil || !strings.HasPrefix(err.Error(), "log: mkdir "), "FileSink under a file = %v, %v", sink, err)
	defer func() {
		err, _ := recover().(error)
		mustIf(t, err == nil || !strings.HasPrefix(err.Error(), "log: mkdir "), "MustFileSink under a file panicked with %v", err)
	}()
	MustFileSink(under, FileOpts{})
}

func TestSlogErrorReporterDefaultsItsMessageAndNamesTheRoute(t *testing.T) {
	sink := &memSink{}
	logger := slog.New(newFanoutHandler([]Sink{sink}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	SlogErrorReporter{Logger: logger}.Report(ErrorReport{Error: "explode", Route: "GET /things/{id}"})
	SlogErrorReporter{Logger: logger}.Report(ErrorReport{Message: "job.panic", Error: "explode"})
	SlogErrorReporter{}.Report(ErrorReport{Error: "nowhere to go"})
	lines := sink.lines()
	mustIf(t, len(lines) != 2, "%d lines logged, want 2", len(lines))
	var first, second map[string]any
	mustNoErr(t, json.Unmarshal(lines[0], &first))
	mustNoErr(t, json.Unmarshal(lines[1], &second))
	mustIf(t, first["msg"] != "http.panic" || first["route"] != "GET /things/{id}" || first["level"] != "ERROR", "first = %v", first)
	_, hasRoute := second["route"]
	mustIf(t, second["msg"] != "job.panic" || hasRoute, "second = %v", second)
	var none *HTTPErrorReporter
	mustNoErr(t, none.Close())
	stack := CaptureStack()
	mustIf(t, !strings.Contains(stack, "TestSlogErrorReporterDefaultsItsMessageAndNamesTheRoute") || len(stack) > maxStackLen, "CaptureStack = %d bytes without this test's frame", len(stack))
}

func TestConsoleSinkFallsBackOnWhatIsNotARecord(t *testing.T) {
	for _, line := range []string{`[1,2]`, `{"msg":"cut`, `{"msg":"x",`, `{"msg":}`} {
		var buf bytes.Buffer
		mustNoErr(t, sinkFor(&buf, false).Write([]byte(line)))
		mustLogIf(t, buf.String() != line+"\n", "%s rendered as %q", line, buf.String())
	}
	var buf bytes.Buffer
	mustNoErr(t, sinkFor(&buf, false).Write([]byte(`{"time":"2026-06-17T14:32:07.412Z","level":7,"msg":"m","empty":"","eq":"a=b"}`)))
	for _, want := range []string{" 7 ", `empty=""`, `eq="a=b"`} {
		mustLogIf(t, !strings.Contains(buf.String(), want), "missing %q in %q", want, buf.String())
	}
}
