package log

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/outputtest"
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
