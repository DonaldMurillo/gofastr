package middleware

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
)

// TestSampledLogging_SanitizesMethod ensures the production-recommended
// sampled logger percent-encodes CR/LF/ESC in r.Method on BOTH branches
// (the always-log error/slow path and the 1-in-N sampled path), matching
// LoggingFn. Forged control bytes must never reach the log stream raw.
func TestSampledLogging_SanitizesMethod(t *testing.T) {
	forge := func(t *testing.T, status int) {
		t.Helper()
		var buf strings.Builder
		logger := slog.New(slog.NewJSONHandler(&buf, nil))
		srv := SampledLoggingFn(2, time.Hour, func() *slog.Logger { return logger })(
			http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			}),
		)
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Method = "GE\r\nT\x1b]"
		srv.ServeHTTP(httptest.NewRecorder(), req)

		out := buf.String()
		// Raw control bytes must never appear.
		if strings.Contains(out, "GE\r\nT") || strings.Contains(out, "\x1b") {
			t.Fatalf("sampled logger emitted raw control bytes in method: %q", out)
		}
		// safeLogMethod percent-encodes the control bytes, so the method
		// must land as GE%0d%0aT%1b], NOT JSON-escaped \r\n (which a text
		// grep / naive log shipper would still render as a fake line).
		if !strings.Contains(out, "GE%0d%0aT%1b]") {
			t.Fatalf("sampled logger did not percent-encode control bytes in method (safeLogMethod not applied): %q", out)
		}
	}

	// status 500 -> always-log (error) branch.
	forge(t, http.StatusInternalServerError)
	// status 200 -> 1-in-N sampled branch (first request always logged).
	forge(t, http.StatusOK)
}

// TestLogging_SanitizesMethod ensures r.Method is percent-encoded the
// same way the URL path already is; CRLF / ESC in a forged method
// would otherwise paint fake log lines or terminal-escape mischief
// into operator tails.
func TestLogging_SanitizesMethod(t *testing.T) {
	var buf strings.Builder
	mw := LoggingWithWriter(&buf)
	srv := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Method = "GE\r\nT"
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	out := buf.String()
	if strings.Contains(out, "\r") || strings.Contains(out, "GE\\r\\nT") == false && strings.Contains(out, "GE%0d%0aT") == false {
		// Either escaped or percent-encoded is fine; raw CRLF is not.
		if strings.Contains(out, "GE\r\nT") {
			t.Fatalf("logger emitted raw CRLF method: %q", out)
		}
	}
}

// TestLogging_LogInjection verifies that request paths with newlines don't
// inject fake log entries. Attack: log forging via CRLF in URL path.
func TestLogging_LogInjection(t *testing.T) {
	var buf strings.Builder
	mw := LoggingWithWriter(&buf)
	srv := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/test%0d%0aFAKE-ENTRY:+error=system+compromised", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)

	logOutput := buf.String()
	if strings.Contains(logOutput, "FAKE-ENTRY") && !strings.Contains(logOutput, "/test%0d%0a") {
		t.Errorf("SECURITY: [logging] log injection possible — URL-decoded newline in log. Attack: log forging via CRLF in path.")
	}
}

// TestLogging_LongPathTruncated verifies that very long request paths
// don't produce huge log entries. Attack: log exhaustion via long URLs.
func TestLogging_LongPathTruncated(t *testing.T) {
	var buf strings.Builder
	mw := LoggingWithWriter(&buf)
	srv := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	longPath := "/" + strings.Repeat("A", 10000)
	req := httptest.NewRequest(http.MethodGet, longPath, nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)

	logOutput := buf.String()
	// If the full path appears, the logging sink does not bound the path
	// length; disk exhaustion via long URLs. (Recovery/timeout already
	// truncated; logging did not. See TestLogSinksScrubAndBound.)
	if strings.Contains(logOutput, strings.Repeat("A", 10000)) {
		t.Errorf("SECURITY: [logging] full 10KB path logged unbounded. Attack: disk exhaustion via long URLs.")
	}
}

// logSink is one middleware that logs a request-derived path/method
// attribute. async marks the sinks whose request log fires from a watcher
// goroutine after ServeHTTP returns (timeout), so a test must poll for the
// attribute instead of reading it synchronously.
type logSink struct {
	name    string
	handler http.Handler
	async   bool
}

// requestLogSinks returns every sink that logs a request-derived value.
// Shared by the log-injection property tests so a sink added to one is
// exercised by all of them.
func requestLogSinks() []logSink {
	return []logSink{
		{"logging", Logging()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})), false},
		{"recovery", Recovery()(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
			panic("boom")
		})), false},
		{"timeout", Timeout(50 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done() // wait for the deadline, then panic late
			panic("late")
		})), true},
	}
}

// TestLogSinksScrubAndBound pins the two halves of the log-injection
// property across EVERY sink that logs a request-derived value: control
// bytes must be scrubbed (r.URL.Path is percent-DECODED, so %0d%0a is a real
// CRLF) and the path must be length-bounded. Logging scrubbed but never
// truncated; recovery/timeout truncated but never scrubbed; each sink held
// only one half. This loops the property × surface so a new sink can't drift
// the same way.
func TestLogSinksScrubAndBound(t *testing.T) {
	cap := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, cap)

	sinks := requestLogSinks()

	// Distinct attack bytes: CR, LF, NUL, DEL.
	for _, sk := range sinks {
		t.Run(sk.name, func(t *testing.T) {
			for _, b := range []byte{'\r', '\n', 0x00, 0x7f} {
				cap.Reset()
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.URL.Path = "/test" + string(b) + "END"
				req.Method = "GE" + string(b) + "T"
				sk.handler.ServeHTTP(httptest.NewRecorder(), req)

				if sk.async {
					// The timed-out-handler log fires from a watcher goroutine.
					deadline := time.Now().Add(2 * time.Second)
					for time.Now().Before(deadline) && cap.Get("path") == "" {
						time.Sleep(5 * time.Millisecond)
					}
				}

				if got := cap.Get("path"); got == "" {
					t.Fatalf("byte=%#x: no path attribute captured", b)
				} else if strings.ContainsRune(got, rune(b)) {
					t.Errorf("byte=%#x: raw control byte reached path log attr %q", b, got)
				}
				if got := cap.Get("method"); strings.ContainsRune(got, rune(b)) {
					t.Errorf("byte=%#x: raw control byte reached method log attr %q", b, got)
				}
			}

			// Length bound: a 10 KB path must not land in full.
			cap.Reset()
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.URL.Path = "/" + strings.Repeat("A", 10000)
			sk.handler.ServeHTTP(httptest.NewRecorder(), req)
			if sk.async {
				deadline := time.Now().Add(2 * time.Second)
				for time.Now().Before(deadline) && cap.Get("path") == "" {
					time.Sleep(5 * time.Millisecond)
				}
			}
			if strings.Contains(cap.Get("path"), strings.Repeat("A", 10000)) {
				t.Errorf("10KB path logged unbounded: %d bytes", len(cap.Get("path")))
			}
		})
	}
}

// TestScrubControlBytes_FullC0Range pins that EVERY C0 control byte
// (0x00–0x1F) and DEL (0x7F) is percent-encoded by
// textsafe.ScrubControlBytes.
// The fast-path probe is a ContainsAny allow-list over a byte set; if it
// omits any byte the encoder loop would catch, a string carrying ONLY that
// byte bypasses the encoder and is returned raw, so a lone SOH (0x01) or
// FS (0x1c) reached the log attribute verbatim. Property: no raw C0/DEL
// byte survives scrubbing, for every byte in the range.
func TestScrubControlBytes_FullC0Range(t *testing.T) {
	for b := range byte(0x20) {
		out := textsafe.ScrubControlBytes("x" + string(b) + "y")
		if strings.ContainsRune(out, rune(b)) {
			t.Errorf("byte %#02x reached output raw: %q", b, out)
		}
	}
	out := textsafe.ScrubControlBytes("x" + string(byte(0x7f)) + "y")
	if strings.ContainsRune(out, rune(byte(0x7f))) {
		t.Errorf("byte 0x7f (DEL) reached output raw: %q", out)
	}
}

// TestLogSinks_BoundMethod pins the third log-injection axis the path
// already had: the HTTP method (attacker-controlled, net/http accepts any
// RFC 7230 token) must be length-bounded in every request-log sink, or a
// forged 10 KB method string lands in the log whole. Recovery/Logging both
// logged it unbounded after the path got its cap.
func TestLogSinks_BoundMethod(t *testing.T) {
	cap := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, cap)

	sinks := requestLogSinks()

	const huge = 10000
	for _, sk := range sinks {
		t.Run(sk.name, func(t *testing.T) {
			cap.Reset()
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Method = strings.Repeat("X", huge)
			sk.handler.ServeHTTP(httptest.NewRecorder(), req)
			if sk.async {
				deadline := time.Now().Add(2 * time.Second)
				for time.Now().Before(deadline) && cap.Get("method") == "" {
					time.Sleep(5 * time.Millisecond)
				}
			}
			got := cap.Get("method")
			if got == "" {
				t.Fatalf("no method attribute captured")
			}
			if len(got) > maxRecoveryMethodLen {
				t.Errorf("method not bounded to maxRecoveryMethodLen (%d): got %d bytes", maxRecoveryMethodLen, len(got))
			}
		})
	}
}

// TestTraceSpanBoundsRequestValues is the span sink's share of the bound:
// Tracing scrubbed the method and path but never truncated them, so a
// forged max-length method or URL landed whole in the span name and in the
// http.method and http.target attributes. Same caps as the log sinks.
func TestTraceSpanBoundsRequestValues(t *testing.T) {
	for _, shape := range []struct {
		name, method, path string
	}{
		{"ordinary", http.MethodGet, "/orders/1"},
		{"long path", http.MethodGet, "/" + strings.Repeat("A", 10000)},
		{"long method", strings.Repeat("X", 10000), "/"},
		{"CR then long path", http.MethodGet, "/x\r" + strings.Repeat("A", 10000)},
	} {
		t.Run(shape.name, func(t *testing.T) {
			got := recordSpanRequestValues(t, shape.method, shape.path)
			if shape.name == "ordinary" {
				// The name is "HTTP " + method + " " + route.
				if got.name != "HTTP GET unmatched" || got.method != http.MethodGet || got.target != "/orders/1" {
					t.Fatalf("ordinary request: name=%q method=%q target=%q", got.name, got.method, got.target)
				}
				return
			}
			assertSpanRequestValuesBounded(t, got)
		})
	}
}

// spanRequestValues is a recorded span's name and its http.method,
// http.target and http.route attributes.
type spanRequestValues struct {
	name, method, target, route string
}

// recordSpanRequestValues sends method and path through Tracing and
// returns the one span it records.
func recordSpanRequestValues(t *testing.T, method, path string) spanRequestValues {
	t.Helper()
	rec := spanRecordingTracer(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Method, req.URL.Path = method, path
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	Tracing()(ok).ServeHTTP(httptest.NewRecorder(), req)
	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("spans recorded = %d, want 1", len(spans))
	}
	out := spanRequestValues{name: spans[0].Name()}
	for _, kv := range spans[0].Attributes() {
		switch string(kv.Key) {
		case "http.method":
			out.method = kv.Value.Emit()
		case "http.target":
			out.target = kv.Value.Emit()
		case "http.route":
			out.route = kv.Value.Emit()
		}
	}
	return out
}

// assertSpanRequestValuesBounded fails when the span carries more of the
// request's method or path than the log sinks keep, or a raw control byte.
func assertSpanRequestValuesBounded(t *testing.T, got spanRequestValues) {
	t.Helper()
	// The name is "HTTP " + method + " " + route.
	if n := len(got.name) - len("HTTP ") - len(" ") - len(got.route); n > maxRecoveryMethodLen {
		t.Errorf("SECURITY: [trace-bound] span name carries %d bytes of the request method (cap %d)",
			n, maxRecoveryMethodLen)
	}
	if len(got.method) > maxRecoveryMethodLen {
		t.Errorf("SECURITY: [trace-bound] span attribute http.method carries %d bytes of a request method; "+
			"the log sinks cap it at %d. Attack: a forged max-length method lands whole in every span the collector stores",
			len(got.method), maxRecoveryMethodLen)
	}
	if len(got.target) > maxRecoveryPathLen {
		t.Errorf("SECURITY: [trace-bound] span attribute http.target carries %d bytes of a request path; "+
			"the log sinks cap it at %d. Attack: a forged max-length URL lands whole in every span the collector stores",
			len(got.target), maxRecoveryPathLen)
	}
	if strings.ContainsAny(got.method+got.target+got.name, "\r\n") {
		t.Errorf("SECURITY: [trace-bound] raw control byte reached the span: method=%q target=%q", got.method, got.target)
	}
}

// TestRecovery_EncodeBeforeTruncate pins the order: the panic value is
// control-byte-encoded FIRST and only then length-bounded. The reverse
// (truncate-then-encode) lets the encoded form blow past the cap: N bytes
// of \r truncate to N bytes, then each encodes to %0d (3 bytes), yielding
// 3N bytes in the log, and can also split a %xx encoding at the cut. The
// property: the logged "error" attribute never exceeds maxRecoveryPanicLen,
// even when every byte expands on encoding.
func TestRecovery_EncodeBeforeTruncate(t *testing.T) {
	cap := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, cap)

	h := Recovery()(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		panic(strings.Repeat("\r", maxRecoveryPanicLen))
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	h.ServeHTTP(httptest.NewRecorder(), req)

	got := cap.Get("error")
	if got == "" {
		t.Fatalf("no error attribute captured")
	}
	if len(got) > maxRecoveryPanicLen {
		t.Errorf("encoded error exceeded cap: got %d bytes, max %d (encode-then-truncate violated)", len(got), maxRecoveryPanicLen)
	}
}

// TestTimeout_EncodeBeforeTruncate is the timeout-sink twin of
// TestRecovery_EncodeBeforeTruncate. PR #199 fixed recovery.go to
// control-byte-encode FIRST and only then length-bound, but the sibling
// slog.Error in timeout.go's late-panic watcher kept the reverse order
// (truncate-then-encode): N bytes of \r truncate to N bytes, then each
// encodes to %0d (3 bytes), yielding 3N bytes in the log, blowing past
// maxRecoveryPanicLen. The property: the logged "error" attribute never
// exceeds maxRecoveryPanicLen, even when every byte expands on encoding.
func TestTimeout_EncodeBeforeTruncate(t *testing.T) {
	cap := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, cap)

	h := Timeout(50 * time.Millisecond)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // wait for the deadline, then panic late
		panic(strings.Repeat("\r", maxRecoveryPanicLen))
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	h.ServeHTTP(httptest.NewRecorder(), req)

	// The late-panic log fires from a watcher goroutine after the 504.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && cap.Get("error") == "" {
		time.Sleep(5 * time.Millisecond)
	}

	got := cap.Get("error")
	if got == "" {
		t.Fatalf("no error attribute captured (late-panic watcher did not fire)")
	}
	if len(got) > maxRecoveryPanicLen {
		t.Errorf("encoded error exceeded cap: got %d bytes, max %d (timeout encodes AFTER truncating)", len(got), maxRecoveryPanicLen)
	}
}
