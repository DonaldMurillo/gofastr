package moduleproto

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

func mustNewCodec(t *testing.T, r io.Reader, w io.Writer, cap int) *Codec {
	t.Helper()
	c, err := NewCodec(r, w, cap)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func assertInvalidFrameJSON(t *testing.T, raw string) error {
	t.Helper()
	var f Frame
	err := json.Unmarshal([]byte(raw), &f)
	if err == nil {
		t.Fatalf("expected error for %s, got frame=%+v", raw, f)
	}
	return err
}

func TestFrameRejectsBadJSONRPC(t *testing.T) {
	cases := map[string]string{
		"missing":  `{"id":1,"method":"x"}`,
		"wrong":    `{"jsonrpc":"1.0","id":1,"method":"x"}`,
		"empty":    `{"jsonrpc":"","id":1,"method":"x"}`,
		"nonstart": `{"id":1,"method":"x","jsonrpc":null}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if err := assertInvalidFrameJSON(t, raw); !errors.Is(err, ErrInvalidFrame) {
				t.Fatalf("error not ErrInvalidFrame: %v", err)
			}
		})
	}
}

func TestFrameRejectsIDZero(t *testing.T) {
	err := assertInvalidFrameJSON(t, `{"jsonrpc":"2.0","id":0,"method":"x"}`)
	if !errors.Is(err, ErrInvalidFrame) || !strings.Contains(err.Error(), "id must be > 0") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestFrameRequestMarshalOmitsNilID(t *testing.T) {
	b, err := json.Marshal(NewRequest(7, "module.health", nil))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"id":7`) || !strings.Contains(string(b), `"method":"module.health"`) {
		t.Fatalf("request shape wrong: %s", b)
	}
	b2, err := json.Marshal(NewNotification("module.cancel", json.RawMessage(`{"request_id":"3"}`)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b2), `"id"`) {
		t.Fatalf("notification must not marshal id: %s", b2)
	}
}

func TestFrameResponseShape(t *testing.T) {
	b, err := json.Marshal(NewSuccessResponse(3, json.RawMessage(`{"ok":true}`)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"method"`) || !strings.Contains(string(b), `"id":3`) || !strings.Contains(string(b), `"result":{"ok":true}`) {
		t.Fatalf("success response shape wrong: %s", b)
	}
	b3, err := json.Marshal(NewErrorResponse(5, CodeInternalError, "boom", nil))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b3), `"error":{"code":-32603,"message":"boom"}`) {
		t.Fatalf("error response shape wrong: %s", b3)
	}
}

func TestFrameRejectsResponseNoResultOrError(t *testing.T) {
	assertInvalidFrameJSON(t, `{"jsonrpc":"2.0","id":1}`)
}

func TestFrameRejectsMethodWithResult(t *testing.T) {
	assertInvalidFrameJSON(t, `{"jsonrpc":"2.0","id":1,"method":"x","result":{"a":1}}`)
}

func TestFrameRejectsResponseMissingID(t *testing.T) {
	assertInvalidFrameJSON(t, `{"jsonrpc":"2.0","result":{"a":1}}`)
}

func TestResponseRejectsBothOutcomes(t *testing.T) {
	assertInvalidFrameJSON(t, `{"jsonrpc":"2.0","id":1,"result":null,"error":{"code":1,"message":"bad"}}`)
}

func TestNotificationRejectsNullID(t *testing.T) {
	assertInvalidFrameJSON(t, `{"jsonrpc":"2.0","id":null,"method":"ping"}`)
}

func TestNilSuccessResultEncodesNull(t *testing.T) {
	b, err := json.Marshal(NewSuccessResponse(1, nil))
	if err != nil {
		t.Fatal(err)
	}
	var f Frame
	if err = json.Unmarshal(b, &f); err != nil {
		t.Fatalf("constructor produced invalid response: %s %v", b, err)
	}
}

func TestFrameDiscriminationMethods(t *testing.T) {
	id := uint64(1)
	req := &Frame{JSONRPC: "2.0", ID: &id, Method: "x"}
	notif := &Frame{JSONRPC: "2.0", Method: "x"}
	resp := &Frame{JSONRPC: "2.0", ID: &id, Result: json.RawMessage(`{}`)}
	if !req.IsRequest() || req.IsNotification() || req.IsResponse() {
		t.Fatalf("request discrimination wrong: %+v", req)
	}
	if !notif.IsNotification() || notif.IsRequest() || notif.IsResponse() {
		t.Fatalf("notification discrimination wrong: %+v", notif)
	}
	if !resp.IsResponse() || resp.IsRequest() || resp.IsNotification() {
		t.Fatalf("response discrimination wrong: %+v", resp)
	}
}

func TestFrameLargeIDRoundTrips(t *testing.T) {
	const big = uint64(1)<<40 + 7
	b, err := json.Marshal(NewRequest(big, "x", nil))
	if err != nil {
		t.Fatal(err)
	}
	var got Frame
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.IDValue() != big {
		t.Fatalf("id round-trip mismatch: want %d got %d", big, got.IDValue())
	}
}

func TestEncodeFrameCapCountsTheFrameOnly(t *testing.T) {
	f := &Frame{JSONRPC: "2.0", Method: MethodHTTP, Params: json.RawMessage(`{"a":1}`)}
	body, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := EncodeFrame(f, len(body)); err != nil || string(got) != string(body) {
		t.Fatalf("exact cap: %q, %v", got, err)
	}
	var over *OvercapError
	if _, err := EncodeFrame(f, len(body)-1); !errors.As(err, &over) || over.Size != len(body) || over.Cap != len(body)-1 {
		t.Fatalf("one byte over cap: %v", err)
	}
	if _, err := EncodeFrame(nil, 100); !errors.Is(err, ErrInvalidFrame) {
		t.Fatalf("nil frame: %v, want ErrInvalidFrame", err)
	}
}

func TestCodecWriteReadRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	c := mustNewCodec(t, &buf, &buf, 0)
	if err := c.WriteFrame(NewRequest(42, "module.health", json.RawMessage(`{"verbose":true}`))); err != nil {
		t.Fatal(err)
	}
	out, err := c.ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	if !out.IsRequest() || out.IDValue() != 42 || out.Method != "module.health" {
		t.Fatalf("round-trip mismatch: %+v", out)
	}
}

func TestCodecWriteOvercapTerminal(t *testing.T) {
	var buf bytes.Buffer
	c := mustNewCodec(t, &buf, &buf, 32)
	err := c.WriteFrame(NewRequest(1, "module.health", json.RawMessage(`"`+strings.Repeat("x", 64)+`"`)))
	var oe *OvercapError
	if !errors.As(err, &oe) || oe.Cap != 32 || buf.Len() != 0 {
		t.Fatalf("err=%v oe=%+v bufLen=%d", err, oe, buf.Len())
	}
}

func TestCodecReadOvercapTerminal(t *testing.T) {
	var buf bytes.Buffer
	writeC := mustNewCodec(t, &buf, &buf, 0)
	if err := writeC.WriteFrame(NewRequest(1, "x", json.RawMessage(`"`+strings.Repeat("y", 512)+`"`))); err != nil {
		t.Fatal(err)
	}
	readC := mustNewCodec(t, &buf, nil, 64)
	_, err := readC.ReadFrame()
	if _, ok := errors.AsType[*OvercapError](err); !ok {
		t.Fatalf("expected *OvercapError, got %T: %v", err, err)
	}
}

func TestCodecRejectsOverScannerCap(t *testing.T) {
	if _, err := NewCodec(&bytes.Buffer{}, &bytes.Buffer{}, scannerMaxCap+1); err == nil {
		t.Fatal("expected construction failure")
	}
}

func TestCodecEnforcesJSONRPCRequired(t *testing.T) {
	c := mustNewCodec(t, strings.NewReader(`{"id":1,"method":"x"}`+"\n"), io.Discard, 0)
	if _, err := c.ReadFrame(); !errors.Is(err, ErrInvalidFrame) {
		t.Fatalf("expected ErrInvalidFrame, got %v", err)
	}
}

func TestCodecConcurrentWrites(t *testing.T) {
	var buf bytes.Buffer
	c := mustNewCodec(t, &buf, &buf, 0)
	const N = 64
	var wg sync.WaitGroup
	for i := 1; i <= N; i++ {
		wg.Go(func() {
			id := uint64(i)
			if err := c.WriteFrame(&Frame{JSONRPC: "2.0", ID: &id, Method: "ping"}); err != nil {
				t.Errorf("write %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	counter := mustNewCodec(t, bytes.NewReader(buf.Bytes()), io.Discard, 0)
	seen := 0
	for {
		_, err := counter.ReadFrame()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("decode failed at frame %d: %v", seen, err)
		}
		seen++
	}
	if seen != N {
		t.Fatalf("decoded %d frames, expected %d", seen, N)
	}
}

func TestCodecScannerTooLongTerminal(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteString(`{"jsonrpc":"2.0","id":1,"method":"x","params":"`)
	buf.Write(bytes.Repeat([]byte("z"), 5*1024*1024))
	buf.WriteString(`"}` + "\n")
	c := mustNewCodec(t, &buf, &bytes.Buffer{}, 0)
	_, err := c.ReadFrame()
	var oe *OvercapError
	if !errors.As(err, &oe) || oe.Size != -1 {
		t.Fatalf("expected *OvercapError{Size:-1}, got %v", err)
	}
}

func TestCodecNotificationRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	c := mustNewCodec(t, &buf, &buf, 0)
	if err := c.WriteFrame(NewNotification("module.cancel", json.RawMessage(`{"request_id":"7"}`))); err != nil {
		t.Fatal(err)
	}
	out, err := c.ReadFrame()
	if err != nil || !out.IsNotification() {
		t.Fatalf("notification round-trip: out=%+v err=%v", out, err)
	}
}

type scopeShortWriter struct{}

func (scopeShortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestCodecDetectsShortWrite(t *testing.T) {
	c := mustNewCodec(t, strings.NewReader(""), scopeShortWriter{}, 0)
	if err := c.WriteFrame(NewNotification("ping", nil)); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("error=%v", err)
	}
}

func TestCodecReadsExactStructuralLimit(t *testing.T) {
	prefix, suffix := `{"jsonrpc":"2.0","method":"ping","params":"`, `"}`
	raw := prefix + strings.Repeat("x", scannerMaxCap-len(prefix)-len(suffix)) + suffix
	c := mustNewCodec(t, strings.NewReader(raw+"\n"), &bytes.Buffer{}, scannerMaxCap)
	if _, err := c.ReadFrame(); err != nil {
		t.Fatal(err)
	}
}

type partialWriter struct{ calls int }

func (p *partialWriter) Write(b []byte) (int, error) {
	p.calls++
	if p.calls == 1 {
		return 1, errors.New("disk full")
	}
	return len(b), nil
}

func TestPartialWriteLatches(t *testing.T) {
	w := &partialWriter{}
	c := mustNewCodec(t, strings.NewReader(""), w, 0)
	if c.WriteFrame(NewNotification("ping", nil)) == nil {
		t.Fatal("partial write succeeded")
	}
	if c.WriteFrame(NewNotification("ping", nil)) == nil || w.calls != 1 {
		t.Fatalf("frame written after a partial one (writes=%d)", w.calls)
	}
}

func frameMethod(f *Frame) string {
	if f == nil {
		return ""
	}
	return f.Method
}

func TestReadFrameRejectsAmbiguousKeysRed(t *testing.T) {
	cases := []struct{ name, line string }{
		{"duplicate method keys pick the second dispatch target", `{"jsonrpc":"2.0","id":1,"method":"module.log","method":"module.permission","params":{}}`},
		{"case-folded Params/params keys pick the last spelling", `{"jsonrpc":"2.0","id":1,"method":"module.log","Params":{"level":"info"},"params":{"level":"debug"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := mustNewCodec(t, strings.NewReader(tc.line+"\n"), io.Discard, 0)
			if f, err := c.ReadFrame(); !errors.Is(err, ErrInvalidFrame) {
				t.Errorf("SECURITY: [moduleproto-frame-lenient] accepted %s: err=%v method=%q", tc.name, err, frameMethod(f))
			}
		})
	}
	t.Run("clean frame round-trips", func(t *testing.T) {
		var buf bytes.Buffer
		c := mustNewCodec(t, &buf, &buf, 0)
		if err := c.WriteFrame(NewRequest(7, "module.log", json.RawMessage(`{"verbose":true}`))); err != nil {
			t.Fatal(err)
		}
		out, err := c.ReadFrame()
		if err != nil || !out.IsRequest() || out.IDValue() != 7 || out.Method != "module.log" {
			t.Fatalf("clean round-trip failed: out=%+v err=%v", out, err)
		}
	})
}

func FuzzDecodeFrame(f *testing.F) {
	for _, s := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"x"}`,
		`{"jsonrpc":"2.0","id":0,"method":"x"}`,
		`{"jsonrpc":"1.0","id":1,"method":"x"}`,
		`{"jsonrpc":"2.0","method":"n"}`,
		`{"jsonrpc":"2.0","id":1,"result":{"a":1}}`,
		`{"jsonrpc":"2.0","id":1,"error":{"code":-1,"message":"x"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"x","result":{}}`,
		`{}`, `not-json`, ``,
		`{"jsonrpc":"2.0","id":18446744073709551615,"method":"x"}`,
		`{"jsonrpc":"2.0","id":-1,"method":"x"}`,
		`{"jsonrpc":"2.0","id":"string-id","method":"x"}`,
		`{"jsonrpc":"2.0","id":1,"method":"x","params":null}`,
		`{"jsonrpc":"2.0","id":1.5,"method":"x"}`,
		`{"jsonrpc":"2.0","id":[]}`,
		string(bytes.Repeat([]byte("a"), 1<<16)),
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		var fr Frame
		_ = json.Unmarshal([]byte(in), &fr)
		if fr.JSONRPC == "2.0" {
			if _, err := json.Marshal(fr); err != nil {
				t.Errorf("re-marshal failed for decoded frame: %v", err)
			}
		}
	})
}

func FuzzCodecReadLoop(f *testing.F) {
	for _, s := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"x"}` + "\n",
		`{"jsonrpc":"2.0","id":1,"method":"x"}` + "\n" + `{"jsonrpc":"2.0","id":2,"method":"y"}` + "\n",
		"not-json\n",
		`{"jsonrpc":"2.0","id":0,"method":"x"}` + "\n",
		"\n",
		`{"jsonrpc":"2.0","id":1`,
		`{"jsonrpc":"2.0","id":1,"method":"x","unknown":"field","extra":[1,2,3]}` + "\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		c, err := NewCodec(bytes.NewBufferString(in), &bytes.Buffer{}, 0)
		if err != nil {
			return
		}
		for range 64 {
			fr, err := c.ReadFrame()
			if err != nil {
				break
			}
			if fr == nil {
				t.Errorf("ReadFrame returned nil frame with nil error")
				break
			}
		}
	})
}

func TestRingSinkRetainsLastN(t *testing.T) {
	r := NewRingSink(8)
	r.Write([]byte("abcd"))
	r.Write([]byte("efgh"))
	r.Write([]byte("ijklmn"))
	if got := r.Tail(); !bytes.Equal(got, []byte("ghijklmn")) {
		t.Fatalf("Tail = %q, want %q", got, "ghijklmn")
	}
}

func TestRingSinkNeverBlocks(t *testing.T) {
	r := NewRingSink(64)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 1 << 16 {
			r.Write([]byte("abcdef"))
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RingSink.Write blocked")
	}
	if r.Len() > r.Cap() {
		t.Fatalf("ring exceeded cap: %d > %d", r.Len(), r.Cap())
	}
}

func TestRingSinkConcurrentSafe(t *testing.T) {
	r := NewRingSink(256)
	var wg sync.WaitGroup
	for g := range 16 {
		seed := 'A' + byte(g)
		wg.Go(func() {
			buf := bytes.Repeat([]byte{seed}, 64)
			for range 200 {
				r.Write(buf)
			}
		})
	}
	wg.Wait()
	if r.Len() > 256 {
		t.Fatalf("Len %d > Cap %d", r.Len(), r.Cap())
	}
}

func TestRingSinkDrainToEOF(t *testing.T) {
	r := NewRingSink(16)
	if err := r.Drain(bytes.NewReader([]byte("0123456789ABCDEF0123456789"))); err != nil {
		t.Fatalf("Drain err: %v", err)
	}
	if got := r.Tail(); !bytes.Equal(got, []byte("ABCDEF0123456789")) {
		t.Fatalf("Tail = %q, want %q", got, "ABCDEF0123456789")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestRingSinkDrainReadError(t *testing.T) {
	r := NewRingSink(64)
	if err := r.Drain(errReader{}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("wrong error: %v", err)
	}
}

func TestRingSinkReset(t *testing.T) {
	r := NewRingSink(16)
	r.Write([]byte("hello"))
	if r.Len() != 5 {
		t.Fatalf("Len = %d, want 5", r.Len())
	}
	r.Reset()
	if r.Len() != 0 || len(r.Tail()) != 0 {
		t.Fatalf("Reset did not clear ring: len=%d tail=%q", r.Len(), r.Tail())
	}
}
