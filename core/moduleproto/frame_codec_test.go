package moduleproto

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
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

func TestNegotiatePicksMinOfMaxes(t *testing.T) {
	cases := []struct {
		name        string
		host, child ProtoRange
		want        int
	}{
		{"equal v1", ProtoRange{1, 1}, ProtoRange{1, 1}, 1},
		{"host higher max", ProtoRange{1, 3}, ProtoRange{1, 2}, 2},
		{"child higher max", ProtoRange{1, 2}, ProtoRange{1, 5}, 2},
		{"non-overlapping floors ok", ProtoRange{2, 4}, ProtoRange{1, 3}, 3},
		{"single version both", ProtoRange{5, 5}, ProtoRange{5, 5}, 5},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Negotiate(c.host, c.child)
			if err != nil || got != c.want {
				t.Fatalf("Negotiate = %d, %v; want %d", got, err, c.want)
			}
		})
	}
}

func TestNegotiateRejectsEmptyIntersection(t *testing.T) {
	cases := []struct {
		name        string
		host, child ProtoRange
	}{
		{"disjoint ranges", ProtoRange{1, 2}, ProtoRange{3, 5}},
		{"disjoint reverse", ProtoRange{4, 5}, ProtoRange{1, 2}},
		{"touching but not overlapping floors", ProtoRange{1, 1}, ProtoRange{2, 2}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Negotiate(c.host, c.child); !errors.Is(err, ErrNegotiation) {
				t.Fatalf("expected ErrNegotiation, got %v", err)
			}
		})
	}
}

func TestNegotiateRejectsBelowFloor(t *testing.T) {
	if _, err := Negotiate(ProtoRange{Min: 5, Max: 10}, ProtoRange{Min: 1, Max: 3}); !errors.Is(err, ErrNegotiation) {
		t.Fatalf("expected ErrNegotiation, got %v", err)
	}
}

func TestNegotiateRejectsMalformedRange(t *testing.T) {
	if _, err := Negotiate(ProtoRange{Min: 5, Max: 1}, ProtoRange{1, 1}); !errors.Is(err, ErrNegotiation) {
		t.Fatalf("expected ErrNegotiation, got %v", err)
	}
	if _, err := Negotiate(ProtoRange{Min: 0, Max: 1}, ProtoRange{1, 1}); err == nil {
		t.Fatal("expected min<1 failure")
	}
}

func TestCheckCriticalRejectsUnknown(t *testing.T) {
	if err := CheckCritical([]string{"a", "b"}, []string{"a", "c"}); !errors.Is(err, ErrCriticalFeature) {
		t.Fatalf("expected ErrCriticalFeature, got %v", err)
	}
}

func TestCheckCriticalAcceptsKnown(t *testing.T) {
	if err := CheckCritical([]string{"a", "b", "c"}, []string{"a", "c"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := CheckCritical(nil, nil); err != nil {
		t.Fatalf("empty required should be ok: %v", err)
	}
}

func TestFeatureAckIntersect(t *testing.T) {
	got := FeatureAck([]string{"a", "b", "c"}, []string{"b", "c", "d"})
	if !reflect.DeepEqual(got, []string{"b", "c"}) {
		t.Fatalf("FeatureAck = %v, want [b c]", got)
	}
}

func TestSweepFeatureAckKeepsFirstOrderOnce(t *testing.T) {
	if got := FeatureAck([]string{"b", "a", "b", "z"}, []string{"a", "b", "c"}); !reflect.DeepEqual(got, []string{"b", "a"}) {
		t.Fatalf("FeatureAck = %v, want [b a]", got)
	}
	if got := FeatureAck(nil, []string{"a"}); got != nil {
		t.Fatalf("FeatureAck empty = %v, want nil", got)
	}
}

func TestProtoRangeValidate(t *testing.T) {
	if err := (ProtoRange{Min: 1, Max: 5}).Validate(); err != nil {
		t.Fatalf("valid range rejected: %v", err)
	}
	if err := (ProtoRange{Min: 5, Max: 1}).Validate(); err == nil {
		t.Fatal("min>max should fail validate")
	}
}

func echoHandshakeResult(hp HandshakeParams) HandshakeResult {
	return HandshakeResult{
		Proto: ProtoRange{Min: 1, Max: 1},
		Identity: Identity{
			Name:              hp.Expected.Name,
			Version:           hp.Expected.Version,
			InstanceID:        hp.Expected.InstanceID,
			DesiredGeneration: hp.Expected.DesiredGeneration,
		},
		SurfaceSHA256: hp.Expected.SurfaceSHA256,
	}
}

func runHandshakeWith(t *testing.T, cfg HandshakeConfig, fn func(HandshakeParams) (any, error)) (*HandshakeOutcome, error) {
	t.Helper()
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, MethodHandshake, func(_ context.Context, p json.RawMessage) (any, error) {
		var hp HandshakeParams
		_ = json.Unmarshal(p, &hp)
		return fn(hp)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return Handshake(ctx, host, cfg)
}

func runReadyWith(t *testing.T, poll time.Duration, timeout time.Duration, fn Handler) error {
	t.Helper()
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, MethodReady, fn)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return WaitForReady(ctx, host, poll)
}

func TestHandshakeSuccessRoundTrip(t *testing.T) {
	cfg := HandshakeConfig{
		Expected: HandshakeExpected{
			Name: "demo", Version: "1.0.0", ArtifactSHA256: "abc",
			SurfaceSHA256: "deadbeef", DesiredGeneration: 7, InstanceID: "nonce-xyz",
		},
		Grants:       []string{"articles:read"},
		Limits:       DefaultLimits,
		HostProto:    ProtoRange{Min: 1, Max: 1},
		HostFeatures: []string{"frobber", "widget", "extra"},
		HostCritical: []string{"frobber"},
	}
	out, err := runHandshakeWith(t, cfg, func(hp HandshakeParams) (any, error) {
		res := echoHandshakeResult(hp)
		res.Features = []string{"frobber", "widget"}
		return res, nil
	})
	if err != nil {
		t.Fatalf("Handshake: %v", err)
	}
	if out.NegotiatedProto != 1 || out.Identity.InstanceID != "nonce-xyz" || out.SurfaceSHA256 != "deadbeef" || len(out.AckedFeatures) != 2 {
		t.Fatalf("unexpected outcome: %+v", out)
	}
}

func TestHandshakeDigestMismatchTerminal(t *testing.T) {
	_, err := runHandshakeWith(t, HandshakeConfig{
		Expected:  HandshakeExpected{SurfaceSHA256: "expected", InstanceID: "x"},
		HostProto: ProtoRange{Min: 1, Max: 1},
	}, func(hp HandshakeParams) (any, error) {
		res := echoHandshakeResult(hp)
		res.SurfaceSHA256 = "DIFFERENT"
		return res, nil
	})
	var hme *HandshakeMismatchError
	if !errors.As(err, &hme) || hme.Field != "surface_sha256" {
		t.Fatalf("err = %v, want surface_sha256 mismatch", err)
	}
}

func TestHandshakeInstanceIDMismatch(t *testing.T) {
	_, err := runHandshakeWith(t, HandshakeConfig{
		Expected:  HandshakeExpected{InstanceID: "FRESH", SurfaceSHA256: "x"},
		HostProto: ProtoRange{Min: 1, Max: 1},
	}, func(HandshakeParams) (any, error) {
		return HandshakeResult{Proto: ProtoRange{1, 1}, Identity: Identity{InstanceID: "STALE"}, SurfaceSHA256: "x"}, nil
	})
	var hme *HandshakeMismatchError
	if !errors.As(err, &hme) || hme.Field != "identity.instance_id" {
		t.Fatalf("wrong error: %v", err)
	}
}

func TestHandshakeGenerationMismatch(t *testing.T) {
	_, err := runHandshakeWith(t, HandshakeConfig{
		Expected:  HandshakeExpected{InstanceID: "x", SurfaceSHA256: "y", DesiredGeneration: 5},
		HostProto: ProtoRange{Min: 1, Max: 1},
	}, func(hp HandshakeParams) (any, error) {
		res := echoHandshakeResult(hp)
		res.Identity.DesiredGeneration = hp.Expected.DesiredGeneration - 1
		return res, nil
	})
	if err == nil || !strings.Contains(err.Error(), "desired_generation") {
		t.Fatalf("wrong error: %v", err)
	}
}

func TestHandshakeProtoMismatchTerminal(t *testing.T) {
	_, err := runHandshakeWith(t, HandshakeConfig{
		Expected:  HandshakeExpected{InstanceID: "x", SurfaceSHA256: "y"},
		HostProto: ProtoRange{Min: 1, Max: 1},
	}, func(hp HandshakeParams) (any, error) {
		res := echoHandshakeResult(hp)
		res.Proto = ProtoRange{Min: 10, Max: 20}
		return res, nil
	})
	if !errors.Is(err, ErrNegotiation) {
		t.Fatalf("not ErrNegotiation: %v", err)
	}
}

func TestHandshakeCriticalMissingTerminal(t *testing.T) {
	_, err := runHandshakeWith(t, HandshakeConfig{
		Expected:     HandshakeExpected{InstanceID: "x", SurfaceSHA256: "y"},
		HostProto:    ProtoRange{Min: 1, Max: 1},
		HostCritical: []string{"must-have"},
	}, func(hp HandshakeParams) (any, error) {
		res := echoHandshakeResult(hp)
		res.Features = []string{"only-this"}
		return res, nil
	})
	if !errors.Is(err, ErrCriticalFeature) {
		t.Fatalf("not ErrCriticalFeature: %v", err)
	}
}

func TestWaitForReadyPolls(t *testing.T) {
	var count int
	err := runReadyWith(t, 25*time.Millisecond, 3*time.Second, func(context.Context, json.RawMessage) (any, error) {
		count++
		return ReadyResult{Ready: count >= 3}, nil
	})
	if err != nil || count < 3 {
		t.Fatalf("WaitForReady err=%v count=%d", err, count)
	}
}

func TestWaitForReadyDeadline(t *testing.T) {
	err := runReadyWith(t, 25*time.Millisecond, 200*time.Millisecond, func(context.Context, json.RawMessage) (any, error) {
		return ReadyResult{Ready: false}, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wrong error: %v", err)
	}
}

func TestWaitForReadyNegativePollRejected(t *testing.T) {
	err := runReadyWith(t, -time.Millisecond, 2*time.Second, func(context.Context, json.RawMessage) (any, error) {
		return ReadyResult{Ready: true}, nil
	})
	if err == nil {
		t.Fatal("WaitForReady: negative pollInterval silently folded onto the 50ms default")
	}
}

func TestWaitForReadyZeroPollKeepsDefault(t *testing.T) {
	err := runReadyWith(t, 0, 2*time.Second, func(context.Context, json.RawMessage) (any, error) {
		return ReadyResult{Ready: true}, nil
	})
	if err != nil {
		t.Fatalf("zero pollInterval must keep default: %v", err)
	}
}

func TestHandshakeUnansweredWhenChildGone(t *testing.T) {
	host, _, _, connB, cleanup := newPeerPair(t, 0)
	defer cleanup()
	_ = connB.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := Handshake(ctx, host, HandshakeConfig{HostProto: ProtoRange{1, 1}}); !errors.Is(err, ErrHandshakeUnanswered) {
		t.Fatalf("err = %v, want ErrHandshakeUnanswered", err)
	}
}

func TestHandshakeErrorReplyIsAnswered(t *testing.T) {
	_, err := runHandshakeWith(t, HandshakeConfig{HostProto: ProtoRange{1, 1}}, func(HandshakeParams) (any, error) {
		return nil, &Error{Code: -32600, Message: "refused"}
	})
	if err == nil || errors.Is(err, ErrHandshakeUnanswered) {
		t.Fatalf("err = %v, want an answered handshake error", err)
	}
	if _, ok := errors.AsType[*Error](err); !ok {
		t.Fatalf("err = %v (%T), want *Error", err, err)
	}
}

func TestHandshakeWarmupHostileAnswers(t *testing.T) {
	cfg := HandshakeConfig{
		Expected:     HandshakeExpected{Name: "demo", Version: "1.0.0", SurfaceSHA256: "deadbeef", DesiredGeneration: 7, InstanceID: "nonce-xyz"},
		HostProto:    ProtoRange{Min: 1, Max: 1},
		HostCritical: []string{"frobber"},
	}
	runH := func(t *testing.T, res any, retErr error) error {
		t.Helper()
		_, err := runHandshakeWith(t, cfg, func(HandshakeParams) (any, error) { return res, retErr })
		return err
	}
	t.Run("handshake non-object result", func(t *testing.T) {
		if err := runH(t, json.RawMessage(`"nope"`), nil); err == nil {
			t.Fatal("bare string must not handshake")
		}
	})
	t.Run("handshake null result", func(t *testing.T) {
		if err := runH(t, json.RawMessage(`null`), nil); err == nil {
			t.Fatal("null must not handshake")
		}
	})
	t.Run("handshake wire error", func(t *testing.T) {
		if err := runH(t, nil, errors.New("child exploded")); AsError(err) == nil {
			t.Fatalf("wire error must survive as *Error, got %v", err)
		}
	})
	t.Run("ready type-confused result", func(t *testing.T) {
		start := time.Now()
		err := runReadyWith(t, 10*time.Millisecond, 3*time.Second, func(context.Context, json.RawMessage) (any, error) {
			return map[string]any{"ready": "yes"}, nil
		})
		if err == nil || time.Since(start) > time.Second {
			t.Fatalf("type-confused ready: err=%v elapsed=%v", err, time.Since(start))
		}
	})
	t.Run("ready wire error", func(t *testing.T) {
		err := runReadyWith(t, 10*time.Millisecond, 3*time.Second, func(context.Context, json.RawMessage) (any, error) {
			return nil, errors.New("not ready ever")
		})
		if AsError(err) == nil {
			t.Fatalf("wire error must surface as *Error, got %v", err)
		}
	})
}

func NewCodecOnly(conn net.Conn) *Codec {
	c, _ := NewCodec(conn, conn, 0)
	return c
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

func newPipePeer(t *testing.T, role Role, maxFrame int, opts ...PeerOption) (*Peer, *io.PipeWriter, *io.PipeReader) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	t.Cleanup(func() { _ = outR.Close(); _ = inW.Close() })
	peer := NewPeer(mustNewCodec(t, inR, outW, maxFrame), role, opts...)
	peer.Start()
	t.Cleanup(func() { _ = peer.Close() })
	return peer, inW, outR
}

func TestNotifyFloodBoundedByServeCap(t *testing.T) {
	served, flooder := newCustomPeerPair(t, []PeerOption{WithMaxServeInflight(4)}, nil)
	release := make(chan struct{})
	defer close(release)
	var running atomic.Int64
	mustHandle(t, served, "block", func(ctx context.Context, _ json.RawMessage) (any, error) {
		running.Add(1)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, nil
	})
	served.Start()
	flooder.Start()
	base := runtime.NumGoroutine()
	for range 4 {
		if err := flooder.Notify(context.Background(), "block", nil); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, func() bool { return running.Load() == 4 })
	for range 400 {
		if err := flooder.Notify(context.Background(), "block", nil); err != nil {
			t.Fatal(err)
		}
		if err := flooder.Notify(context.Background(), "no-such-method", nil); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(150 * time.Millisecond)
	if grew := runtime.NumGoroutine() - base; grew > 64 {
		t.Errorf("800 over-cap notifications grew goroutines by %d", grew)
	}
}

func TestDuplicateInboundIDsStayCancelable(t *testing.T) {
	connX, connY := net.Pipe()
	t.Cleanup(func() { _ = connX.Close(); _ = connY.Close() })
	served := NewPeer(mustNewCodec(t, connX, connX, 0), RoleHost)
	entered, cancelled := make(chan struct{}, 2), make(chan struct{}, 2)
	mustHandle(t, served, "hang", func(ctx context.Context, _ json.RawMessage) (any, error) {
		entered <- struct{}{}
		<-ctx.Done()
		cancelled <- struct{}{}
		return nil, nil
	})
	served.Start()
	raw := NewCodecOnly(connY)
	for range 2 {
		id := uint64(1)
		if err := raw.WriteFrame(&Frame{JSONRPC: "2.0", ID: &id, Method: "hang"}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		waitChan(t, entered, 2*time.Second, "handler did not start")
	}
	_ = served.Close()
	for range 2 {
		waitChan(t, cancelled, 2*time.Second, "handler was not cancelled by Close")
	}
}

func TestSecondStartPanics(t *testing.T) {
	connX, connY := net.Pipe()
	p := NewPeer(mustNewCodec(t, connX, connX, 0), RoleHost)
	t.Cleanup(func() { _ = p.Close(); _ = connX.Close(); _ = connY.Close() })
	p.Start()
	defer func() {
		if recover() == nil {
			t.Error("second Start did not panic")
		}
	}()
	p.Start()
}

func checkCallerFieldType(t *testing.T, ty reflect.Type) {
	t.Helper()
	f, ok := ty.FieldByName("Caller")
	if !ok || f.Type != reflect.TypeFor[CallerRef]() {
		t.Fatalf("SECURITY: [moduleproto] %s.Caller must be CallerRef (ok=%v)", ty.Name(), ok)
	}
	for _, bad := range []string{"Subject", "Tenant"} {
		if _, found := f.Type.FieldByName(bad); found {
			t.Fatalf("SECURITY: [moduleproto] CallerRef grew a %s field", bad)
		}
	}
}

func TestInboundCallerCarriesNoSubject(t *testing.T) {
	t.Parallel()
	hostile := []byte(`{"entity":"articles","caller":{"subject":"admin","tenant":"other-co","delegation":"h1"}}`)
	var q EntityQueryParams
	if err := json.Unmarshal(hostile, &q); err != nil || q.Caller.Delegation != "h1" {
		t.Fatalf("unmarshal=%v delegation=%q", err, q.Caller.Delegation)
	}
	for _, ty := range []reflect.Type{
		reflect.TypeFor[EntityQueryParams](),
		reflect.TypeFor[EntityMutationParams](),
		reflect.TypeFor[SearchQueryParams](),
		reflect.TypeFor[EventEmitParams](),
	} {
		checkCallerFieldType(t, ty)
	}
}

func TestHandlerPanicBecomesErrorResponse(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, "boom", func(context.Context, json.RawMessage) (any, error) { panic("super-secret-handler-detail") })
	mustHandle(t, child, "boom.note", func(context.Context, json.RawMessage) (any, error) { panic("super-secret-note-detail") })
	mustHandle(t, child, "ok", func(context.Context, json.RawMessage) (any, error) { return "still-alive", nil })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := host.Call(ctx, "boom", nil)
	if we := AsError(err); we == nil || we.Code != CodeInternalError || strings.Contains(err.Error(), "super-secret-handler-detail") {
		t.Fatalf("unexpected panic error: %v", err)
	}
	if err := host.Notify(ctx, "boom.note", nil); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	if raw, err := host.Call(ctx, "ok", nil); err != nil || string(raw) != `"still-alive"` {
		t.Fatalf("post-panic call: raw=%s err=%v", raw, err)
	}
}

type callResult struct {
	raw json.RawMessage
	err error
}

func startHangCall(host *Peer) (<-chan callResult, <-chan uint64) {
	res, ids := make(chan callResult, 1), make(chan uint64, 1)
	go func() {
		ctx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		raw, err := host.CallWithID(ctx, "hang", nil, func(id uint64) { ids <- id })
		res <- callResult{raw, err}
	}()
	return res, ids
}

func expectCancelledCall(t *testing.T, ch <-chan callResult, label string) {
	t.Helper()
	select {
	case r := <-ch:
		if r.err == nil {
			t.Fatalf("%s returned success: %s", label, r.raw)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("%s did not unblock", label)
	}
}

func expectStillRunning(t *testing.T, ch <-chan callResult, msg string) {
	t.Helper()
	select {
	case r := <-ch:
		t.Fatalf("%s: %v", msg, r.err)
	default:
	}
}

func TestCancelNamesOnlyItsOwnFrame(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	var serving atomic.Int64
	mustHandle(t, child, "hang", func(ctx context.Context, _ json.RawMessage) (any, error) {
		serving.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	resA, idA := startHangCall(host)
	resB, idB := startHangCall(host)
	frameA, frameB := <-idA, <-idB
	waitFor(t, func() bool { return serving.Load() == 2 })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := host.Notify(ctx, MethodCancel, CancelParams{RequestID: "999"}); err != nil {
		t.Fatal(err)
	}
	expectStillRunning(t, resB, "unknown id 999 aborted unrelated frame")
	if err := host.Notify(ctx, MethodCancel, CancelParams{RequestID: strconv.FormatUint(frameA, 10)}); err != nil {
		t.Fatal(err)
	}
	expectCancelledCall(t, resA, "frame A")
	expectStillRunning(t, resB, "cancel for A aborted B")
	if err := host.Notify(ctx, MethodCancel, CancelParams{RequestID: strconv.FormatUint(frameB, 10)}); err != nil {
		t.Fatal(err)
	}
	expectCancelledCall(t, resB, "frame B")
}

func abandonCalls(t *testing.T, h *Peer, raw net.Conn, n int) {
	t.Helper()
	frames := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(raw)
		for seen := 0; sc.Scan(); seen++ {
			if seen < n {
				frames <- struct{}{}
			}
		}
		_ = sc.Err()
	}()
	for range n {
		ctx, cancel := context.WithCancel(context.Background())
		res := make(chan error, 1)
		go func() { _, err := h.Call(ctx, "anything", nil); res <- err }()
		waitChan(t, frames, 2*time.Second, "abandonCalls: request frame never written")
		cancel()
		if err := <-res; !errors.Is(err, context.Canceled) {
			t.Fatalf("abandoned call: err = %v, want context.Canceled", err)
		}
	}
}

func writeLateResp(connY net.Conn, id uint64) {
	raw, _ := json.Marshal(NewSuccessResponse(id, json.RawMessage(`{}`)))
	go func() { _, _ = connY.Write(append(raw, '\n')) }()
}

func newAbandonedPeer(t *testing.T, n int) (*Peer, net.Conn) {
	t.Helper()
	connX, connY := net.Pipe()
	h := NewPeer(mustNewCodec(t, connX, connX, 0), RoleHost)
	h.Start()
	t.Cleanup(func() { _ = h.Close(); _ = connX.Close(); _ = connY.Close(); <-h.Done() })
	abandonCalls(t, h, connY, n)
	return h, connY
}

func expectFatal(t *testing.T, h *Peer, d time.Duration, msg string) {
	t.Helper()
	waitChan(t, h.FatalDone(), d, msg)
	if h.FatalError() == nil {
		t.Fatal("FatalDone closed but FatalError is nil")
	}
}

func TestAbandonedWindowEvictionStaysFatal(t *testing.T) {
	t.Run("tombstone absorbs exactly one late response", func(t *testing.T) {
		h, connY := newAbandonedPeer(t, 1)
		writeLateResp(connY, 1)
		select {
		case <-h.FatalDone():
			t.Fatal("first late response must be dropped, not fatal")
		case <-time.After(300 * time.Millisecond):
		}
		writeLateResp(connY, 1)
		expectFatal(t, h, time.Second, "replayed response for consumed tombstone must stay fatal")
	})
	t.Run("evicted tombstone stays fatal", func(t *testing.T) {
		h, connY := newAbandonedPeer(t, maxAbandonedIDs+1)
		writeLateResp(connY, 1)
		expectFatal(t, h, time.Second, "response for evicted tombstone must stay fatal")
	})
}

func scanPeerFrameIDs(connY net.Conn) <-chan uint64 {
	ids := make(chan uint64, 1)
	go func() {
		sc := bufio.NewScanner(connY)
		for sc.Scan() {
			var f Frame
			if err := json.Unmarshal(sc.Bytes(), &f); err == nil && f.ID != nil {
				ids <- *f.ID
			}
		}
		_ = sc.Err()
	}()
	return ids
}

func abandonOneCall(t *testing.T, h *Peer, ids <-chan uint64) uint64 {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan error, 1)
	go func() { _, err := h.Call(ctx, "slow", nil); res <- err }()
	var id uint64
	select {
	case id = <-ids:
	case <-time.After(2 * time.Second):
		t.Fatal("request frame never written")
	}
	cancel()
	if err := <-res; !errors.Is(err, context.Canceled) {
		t.Fatalf("abandoned call err = %v", err)
	}
	return id
}

func TestAbandonedWindowCountsOnlyUnansweredIDs(t *testing.T) {
	connX, connY := net.Pipe()
	h := NewPeer(mustNewCodec(t, connX, connX, 0), RoleHost)
	h.Start()
	t.Cleanup(func() { _ = h.Close(); _ = connX.Close(); _ = connY.Close(); <-h.Done() })
	ids := scanPeerFrameIDs(connY)
	answer := func(id uint64) {
		raw, _ := json.Marshal(NewSuccessResponse(id, json.RawMessage(`{}`)))
		if _, err := connY.Write(append(raw, '\n')); err != nil {
			t.Fatalf("write late response %d: %v", id, err)
		}
	}
	slow := abandonOneCall(t, h, ids)
	for range 2*maxAbandonedIDs + 1 {
		answer(abandonOneCall(t, h, ids))
	}
	h.mu.Lock()
	fifo, live := len(h.abandonedFIFO), len(h.abandoned)
	h.mu.Unlock()
	if fifo > 2*maxAbandonedIDs || live > maxAbandonedIDs {
		t.Fatalf("abandonment record grew without bound: fifo=%d live=%d", fifo, live)
	}
	answer(slow)
	select {
	case <-h.FatalDone():
		t.Fatalf("SECURITY: [moduleproto-abandoned-window] late answer faulted peer: %v", h.FatalError())
	case <-time.After(300 * time.Millisecond):
	}
}

func TestGuardClausesRefuseWithoutState(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, "echo", func(context.Context, json.RawMessage) (any, error) { return "ok", nil })
	noop := func(context.Context, json.RawMessage) (any, error) { return nil, nil }
	if host.Handle("", noop) == nil || host.Handle(MethodCancel, noop) == nil {
		t.Error("Handle must refuse empty and built-in method names")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := host.Call(ctx, "", nil); err == nil {
		t.Error("Call must refuse empty method")
	}
	if err := host.Notify(ctx, "", nil); err == nil {
		t.Error("Notify must refuse empty method")
	}
	for range 40 {
		if _, err := host.Call(ctx, "", nil); err == nil {
			t.Fatal("refused Call unexpectedly succeeded")
		}
	}
	if _, err := host.Call(ctx, "echo", nil); err != nil {
		t.Fatalf("refused calls leaked inflight slots: %v", err)
	}
}

func TestLateResponseAfterCallTimeoutIsNotFatal(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, "slow.echo", func(ctx context.Context, _ json.RawMessage) (any, error) {
		select {
		case <-time.After(300 * time.Millisecond):
			return "late", nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	callCtx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	if _, err := host.Call(callCtx, "slow.echo", nil); err == nil {
		t.Fatal("expected Call to time out")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-host.FatalDone():
			t.Fatalf("SECURITY: [moduleproto] late response faulted peer: %v", host.FatalError())
		case <-host.Done():
			t.Fatalf("SECURITY: [moduleproto] read loop exited: %v", host.FatalError())
		case <-time.After(50 * time.Millisecond):
		}
	}
	freshCtx, freshCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer freshCancel()
	if _, err := host.Call(freshCtx, "slow.echo", nil); err != nil {
		t.Fatalf("peer unusable after late response: %v", err)
	}
}

func TestUnsolicitedResponseStillFatalAfterAbandonment(t *testing.T) {
	h, connY := newAbandonedPeer(t, 1)
	writeLateResp(connY, 999)
	expectFatal(t, h, time.Second, "unsolicited response for never-originated id must stay fatal")
}

func TestCallWithIDReportsNoIDWhenParamsFailToMarshal(t *testing.T) {
	host, _, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	reported := make(chan uint64, 1)
	if _, err := host.CallWithID(context.Background(), "some.method", map[string]any{"ch": make(chan int)}, func(id uint64) { reported <- id }); err == nil {
		t.Fatal("call with unmarshalable params succeeded")
	}
	select {
	case id := <-reported:
		t.Errorf("SECURITY: [cancel-ghost] onID reported id %d", id)
	case <-time.After(200 * time.Millisecond):
	}
	_, _ = host.Call(context.Background(), "some.method", nil)
	host.mu.Lock()
	leaked, tombstoned := host.inflight, len(host.abandoned)
	host.mu.Unlock()
	if leaked != 0 || tombstoned != 0 {
		t.Errorf("failed marshal leaked inflight=%d tombstoned=%d", leaked, tombstoned)
	}
}

func checkDispatchPanic(t *testing.T, operation string) {
	const attack = "private\nforged\x1b\u202e"
	file, err := os.CreateTemp(t.TempDir(), "panic-log")
	if err != nil {
		t.Fatal(err)
	}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(file, nil)))
	t.Cleanup(func() { slog.SetDefault(previous); _ = file.Close() })
	if operation == "handler" {
		host, child, _, _, cleanup := newPeerPair(t, 0)
		defer cleanup()
		mustHandle(t, child, "private.method", func(context.Context, json.RawMessage) (any, error) { panic(attack) })
		_, err = host.Call(t.Context(), "private.method", nil)
	} else {
		peer := &Peer{serveGate: func(string) *Error { panic(attack) }}
		if refusal := peer.gate("private.method"); refusal != nil {
			err = refusal
		}
	}
	if err == nil || strings.Contains(err.Error(), "forged") {
		t.Fatalf("panic was not privately refused: %v", err)
	}
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatalf("missing panic diagnostic: %q (%v)", data, err)
	}
	panicText, _ := record["panic"].(string)
	stack, _ := record["stack"].(string)
	if record["method"] != "private.method" || !strings.Contains(panicText, "private") ||
		strings.ContainsAny(panicText, "\n\x1b\u202e") || !strings.Contains(stack, "runtime/debug.Stack") {
		t.Fatalf("incomplete or unsafe panic diagnostic: %#v", record)
	}
}

func TestDispatchPanicsAreLogged(t *testing.T) {
	for _, operation := range []string{"handler", "gate"} {
		t.Run(operation, func(t *testing.T) { checkDispatchPanic(t, operation) })
	}
}

func waitParked(t *testing.T, p *Peer, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		p.mu.Lock()
		serving, waiting := p.serveInflight, p.respPending
		p.mu.Unlock()
		if err := p.FatalError(); err != nil {
			t.Fatalf("faulted with %d responses unread: %v", want+1, err)
		}
		if serving == 0 && waiting == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("%d responses never reached their write", want)
}

func TestStalledReaderFaultsPeer(t *testing.T) {
	const serveCap = 2
	handled := make(chan struct{}, 64)
	peer, inW, _ := newPipePeer(t, RoleHost, 0,
		WithMaxServeInflight(serveCap),
		WithHandler("echo", func(context.Context, json.RawMessage) (any, error) { handled <- struct{}{}; return "ok", nil }),
	)
	for i := range serveCap + 2 {
		if _, err := fmt.Fprintf(inW, `{"jsonrpc":"2.0","id":%d,"method":"echo"}`+"\n", i+1); err != nil {
			t.Fatal(err)
		}
		waitChan(t, handled, 2*time.Second, "request not served")
		if i <= serveCap {
			waitParked(t, peer, i)
		}
	}
	waitChan(t, peer.FatalDone(), 2*time.Second, "SECURITY: [moduleproto-stall] paced unread responses never faulted peer")
	if !errors.Is(peer.FatalError(), ErrStalled) {
		t.Fatalf("fatal = %v, want ErrStalled", peer.FatalError())
	}
}

func TestReadingCounterpartyNeverStalls(t *testing.T) {
	const serveCap, total = 2, 50
	peer, inW, outR := newPipePeer(t, RoleHost, 0,
		WithMaxServeInflight(serveCap),
		WithHandler("echo", func(context.Context, json.RawMessage) (any, error) { return "ok", nil }),
	)
	send := func(id int) {
		if _, err := fmt.Fprintf(inW, `{"jsonrpc":"2.0","id":%d,"method":"echo"}`+"\n", id); err != nil {
			t.Error(err)
		}
	}
	answers := make(chan struct{}, total)
	go func() {
		sc := bufio.NewScanner(outR)
		for sc.Scan() {
			answers <- struct{}{}
		}
		_ = sc.Err()
	}()
	next := 1
	for ; next <= serveCap; next++ {
		send(next)
	}
	for range total {
		select {
		case <-answers:
		case <-peer.FatalDone():
			t.Fatalf("a reading counterparty faulted peer: %v", peer.FatalError())
		case <-time.After(5 * time.Second):
			t.Fatal("request not answered")
		}
		if next <= total {
			send(next)
			next++
		}
	}
	if err := peer.FatalError(); err != nil {
		t.Fatalf("a reading counterparty faulted peer: %v", err)
	}
}

func runCapWorker(host *Peer, done chan<- error) {
	for range 2000 {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := host.Call(ctx, "echo", nil)
		cancel()
		if err != nil {
			done <- err
			return
		}
	}
	done <- nil
}

func runCapStress(t *testing.T, cap int) {
	hostR, childW := io.Pipe()
	childR, hostW := io.Pipe()
	host := NewPeer(mustNewCodec(t, hostR, hostW, 0), RoleHost, WithMaxInflight(cap))
	child := NewPeer(mustNewCodec(t, childR, childW, 0), RoleChild, WithMaxServeInflight(cap),
		WithHandler("echo", func(context.Context, json.RawMessage) (any, error) { return "ok", nil }))
	host.Start()
	child.Start()
	t.Cleanup(func() { _ = host.Close(); _ = child.Close(); _ = hostW.Close(); _ = childW.Close() })
	done := make(chan error, cap)
	for range cap {
		go runCapWorker(host, done)
	}
	for range cap {
		if err := <-done; err != nil {
			t.Fatalf("call at cap failed: %v (child fault: %v)", err, child.FatalError())
		}
	}
	if err := child.FatalError(); err != nil {
		t.Fatalf("callers within cap faulted serving peer: %v", err)
	}
}

func TestCallersAtTheCapNeverStall(t *testing.T) {
	for _, cap := range []int{1, 4} {
		t.Run(fmt.Sprint("cap", cap), func(t *testing.T) { runCapStress(t, cap) })
	}
}

func TestUnwritableResponseFaultsPeer(t *testing.T) {
	peer, inW, outR := newPipePeer(t, RoleChild, 256,
		WithHandler("big", func(context.Context, json.RawMessage) (any, error) { return strings.Repeat("x", 1024), nil }),
	)
	go func() { _, _ = io.Copy(io.Discard, outR) }()
	if _, err := inW.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"big"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	waitChan(t, peer.FatalDone(), 2*time.Second, "unwritable response left peer serving")
	var over *OvercapError
	if !errors.As(peer.FatalError(), &over) {
		t.Fatalf("fatal = %v, want *OvercapError", peer.FatalError())
	}
}

func TestFaultedPeerServesNothing(t *testing.T) {
	handled := make(chan struct{}, 1)
	peer, inW, outR := newPipePeer(t, RoleHost, 0,
		WithHandler("echo", func(context.Context, json.RawMessage) (any, error) { handled <- struct{}{}; return "ok", nil }),
	)
	go func() { _, _ = io.Copy(io.Discard, outR) }()
	if _, err := inW.Write([]byte(`{"jsonrpc":"2.0","id":99,"result":1}` + "\n")); err != nil {
		t.Fatal(err)
	}
	waitChan(t, peer.FatalDone(), 2*time.Second, "unsolicited response did not fault peer")
	go func() { _, _ = inW.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"echo"}` + "\n")) }()
	select {
	case <-handled:
		t.Fatal("faulted peer ran handler after fault")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestOverCapAnswerNeverWedgesReadLoop(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	started := make(chan struct{}, 1)
	peer, inW, _ := newPipePeer(t, RoleHost, 0,
		WithMaxServeInflight(1),
		WithHandler("hold", func(ctx context.Context, _ json.RawMessage) (any, error) {
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
			return "ok", nil
		}),
	)
	if _, err := inW.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"hold"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	waitChan(t, started, 2*time.Second, "first request never reached handler")
	go func() {
		for i := 2; i < 10; i++ {
			if _, err := fmt.Fprintf(inW, `{"jsonrpc":"2.0","id":%d,"method":"hold"}`+"\n", i); err != nil {
				return
			}
		}
	}()
	waitChan(t, peer.FatalDone(), 3*time.Second, "SECURITY: [moduleproto-overcap-stall] over-cap answers wedged read loop")
	if !errors.Is(peer.FatalError(), ErrStalled) {
		t.Fatalf("fatal = %v, want ErrStalled", peer.FatalError())
	}
}

func newPeerPair(t *testing.T, maxFrame int) (*Peer, *Peer, net.Conn, net.Conn, func()) {
	t.Helper()
	connA, connB := net.Pipe()
	codecA, err := NewCodec(connA, connA, maxFrame)
	if err != nil {
		connA.Close()
		connB.Close()
		t.Fatalf("NewCodec A: %v", err)
	}
	codecB, err := NewCodec(connB, connB, maxFrame)
	if err != nil {
		connA.Close()
		connB.Close()
		t.Fatalf("NewCodec B: %v", err)
	}
	host, child := NewPeer(codecA, RoleHost), NewPeer(codecB, RoleChild)
	host.Start()
	child.Start()
	cleanup := func() {
		_ = host.Close()
		_ = child.Close()
		_ = connA.Close()
		_ = connB.Close()
		<-host.Done()
		<-child.Done()
	}
	return host, child, connA, connB, cleanup
}

func newCustomPeerPair(t *testing.T, hostOpts, childOpts []PeerOption) (*Peer, *Peer) {
	t.Helper()
	connA, connB := net.Pipe()
	t.Cleanup(func() { _ = connA.Close(); _ = connB.Close() })
	host := NewPeer(mustNewCodec(t, connA, connA, 0), RoleHost, hostOpts...)
	child := NewPeer(mustNewCodec(t, connB, connB, 0), RoleChild, childOpts...)
	t.Cleanup(func() { _ = host.Close(); _ = child.Close() })
	return host, child
}

func mustHandle(t *testing.T, p *Peer, method string, h Handler) {
	t.Helper()
	if err := p.Handle(method, h); err != nil {
		t.Fatal(err)
	}
}

func waitChan(t *testing.T, ch <-chan struct{}, d time.Duration, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatal(msg)
	}
}

func TestPeerCallRoundTrip(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, "echo", func(_ context.Context, p json.RawMessage) (any, error) {
		return struct {
			Echo json.RawMessage `json:"echo"`
		}{Echo: p}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	raw, err := host.Call(ctx, "echo", map[string]any{"k": "v"})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	var got struct {
		Echo json.RawMessage `json:"echo"`
	}
	if err := json.Unmarshal(raw, &got); err != nil || string(got.Echo) != `{"k":"v"}` {
		t.Fatalf("echo round-trip wrong: %s err=%v", got.Echo, err)
	}
}

func TestPeerNotifyNoResponse(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	got := make(chan string, 1)
	mustHandle(t, child, "ping", func(_ context.Context, p json.RawMessage) (any, error) {
		got <- string(p)
		return nil, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := host.Notify(ctx, "ping", json.RawMessage(`{"hi":1}`)); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	select {
	case s := <-got:
		if s != `{"hi":1}` {
			t.Fatalf("notify payload wrong: %s", s)
		}
	case <-time.After(time.Second):
		t.Fatal("notification handler did not run")
	}
}

type echoRes struct {
	from, in string
	err      error
}

func callEchoRole(ctx context.Context, p *Peer, method, payload string) echoRes {
	raw, err := p.Call(ctx, method, map[string]any{"p": payload})
	if err != nil {
		return echoRes{err: err}
	}
	var r struct {
		From string          `json:"from"`
		In   json.RawMessage `json:"in"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return echoRes{err: err}
	}
	return echoRes{from: r.From, in: string(r.In)}
}

func TestPerDirectionIDCorrelation(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	roleEcho := func(from string) Handler {
		return func(_ context.Context, p json.RawMessage) (any, error) {
			return map[string]any{"from": from, "in": json.RawMessage(p)}, nil
		}
	}
	mustHandle(t, host, "h.echo", roleEcho("host"))
	mustHandle(t, child, "c.echo", roleEcho("child"))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	hostRes, childRes := make(chan echoRes, 1), make(chan echoRes, 1)
	go func() { hostRes <- callEchoRole(ctx, host, "c.echo", "HOST-PAYLOAD") }()
	go func() { childRes <- callEchoRole(ctx, child, "h.echo", "CHILD-PAYLOAD") }()
	hr, cr := <-hostRes, <-childRes
	if hr.err != nil || hr.from != "child" || !strings.Contains(hr.in, "HOST-PAYLOAD") {
		t.Fatalf("host result wrong: %+v", hr)
	}
	if cr.err != nil || cr.from != "host" || !strings.Contains(cr.in, "CHILD-PAYLOAD") {
		t.Fatalf("child result wrong: %+v", cr)
	}
}

type biOutcome struct {
	peerRole, respRole string
	tag                int
	err                error
}

func dispatchTagged(ctx context.Context, wg *sync.WaitGroup, p *Peer, role, method string, n int, out chan<- biOutcome) {
	for i := 1; i <= n; i++ {
		tag := i
		wg.Go(func() {
			raw, err := p.Call(ctx, method, map[string]any{"tag": tag})
			if err != nil {
				out <- biOutcome{peerRole: role, tag: tag, err: err}
				return
			}
			var r struct {
				Role string `json:"role"`
			}
			if err := json.Unmarshal(raw, &r); err != nil {
				out <- biOutcome{peerRole: role, tag: tag, err: err}
				return
			}
			out <- biOutcome{peerRole: role, tag: tag, respRole: r.Role}
		})
	}
}

func TestInterleavedBidirectional(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	echoHandler := func(role string) Handler {
		return func(_ context.Context, p json.RawMessage) (any, error) {
			return map[string]any{"role": role, "echo": json.RawMessage(p)}, nil
		}
	}
	mustHandle(t, host, "h", echoHandler("host"))
	mustHandle(t, child, "c", echoHandler("child"))

	const N = 16
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out := make(chan biOutcome, N*2)
	var wg sync.WaitGroup
	dispatchTagged(ctx, &wg, host, "host", "c", N, out)
	dispatchTagged(ctx, &wg, child, "child", "h", N, out)
	go func() { wg.Wait(); close(out) }()

	hostGotChild, childGotHost := 0, 0
	for o := range out {
		switch {
		case o.err != nil:
			t.Errorf("peer=%s tag=%d err=%v", o.peerRole, o.tag, o.err)
		case o.peerRole == "host" && o.respRole == "child":
			hostGotChild++
		case o.peerRole == "child" && o.respRole == "host":
			childGotHost++
		default:
			t.Errorf("peer=%s tag=%d respRole=%q (misroute)", o.peerRole, o.tag, o.respRole)
		}
	}
	if hostGotChild != N || childGotHost != N {
		t.Errorf("got host=%d child=%d, want %d each", hostGotChild, childGotHost, N)
	}
}

func TestPeerInflightCapRejects(t *testing.T) {
	cappedHost, childY := newCustomPeerPair(t, []PeerOption{WithMaxInflight(2)}, nil)
	release := make(chan struct{})
	defer close(release)
	mustHandle(t, childY, "block", func(ctx context.Context, _ json.RawMessage) (any, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return map[string]any{"ok": true}, nil
	})
	cappedHost.Start()
	childY.Start()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for range 2 {
		go func() { _, _ = cappedHost.Call(ctx, "block", nil) }()
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := cappedHost.Call(ctx, "block", nil); !errors.Is(err, ErrInflightCap) {
		t.Fatalf("expected ErrInflightCap, got %v", err)
	}
}

func TestPeerMethodNotFoundReplies(t *testing.T) {
	host, _, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := host.Call(ctx, "missing", nil)
	if we := AsError(err); we == nil || we.Code != CodeMethodNotFound {
		t.Fatalf("err = %v, want CodeMethodNotFound", err)
	}
}

func TestPeerUnsolicitedRespIsFatal(t *testing.T) {
	connX, connY := net.Pipe()
	h := NewPeer(mustNewCodec(t, connX, connX, 0), RoleHost)
	h.Start()
	t.Cleanup(func() { _ = h.Close(); _ = connX.Close(); _ = connY.Close() })
	raw, _ := json.Marshal(NewSuccessResponse(777, json.RawMessage(`{}`)))
	go func() { _, _ = connY.Write(append(raw, '\n')) }()
	waitChan(t, h.FatalDone(), time.Second, "peer did not record fatal on unsolicited response")
	if h.FatalError() == nil {
		t.Fatal("expected fatal error for unsolicited response")
	}
}

func TestPeerCloseUnblocksCalls(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	stop := make(chan struct{})
	mustHandle(t, child, "hang", func(ctx context.Context, _ json.RawMessage) (any, error) {
		select {
		case <-ctx.Done():
		case <-stop:
		}
		return nil, ctx.Err()
	})
	callErr := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := host.Call(ctx, "hang", nil)
		callErr <- err
	}()
	time.Sleep(100 * time.Millisecond)
	_ = host.Close()
	close(stop)
	select {
	case err := <-callErr:
		if err == nil {
			t.Fatal("Call returned nil error on Close")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Call did not unblock on Close")
	}
}

func TestPeerModuleCancelCancels(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	cancelled := make(chan struct{}, 1)
	mustHandle(t, child, "work", func(ctx context.Context, _ json.RawMessage) (any, error) {
		<-ctx.Done()
		cancelled <- struct{}{}
		return nil, ctx.Err()
	})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = host.Call(ctx, "work", nil)
	}()
	time.Sleep(100 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := host.Notify(ctx, MethodCancel, CancelParams{RequestID: "1"}); err != nil {
		t.Fatalf("Notify cancel: %v", err)
	}
	waitChan(t, cancelled, time.Second, "handler ctx was not cancelled by module.cancel")
}

func callSquare(ctx context.Context, host *Peer, n int) error {
	raw, err := host.Call(ctx, "square", map[string]any{"n": n})
	if err != nil {
		return fmt.Errorf("call %d: %w", n, err)
	}
	var r struct {
		R int `json:"r"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return fmt.Errorf("decode %d: %w", n, err)
	}
	if r.R != n*n {
		return fmt.Errorf("call %d: got %d want %d", n, r.R, n*n)
	}
	return nil
}

func TestPeerConcurrentCallsRoundTrip(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, "square", func(_ context.Context, p json.RawMessage) (any, error) {
		var r struct {
			N int `json:"n"`
		}
		if err := json.Unmarshal(p, &r); err != nil {
			return nil, err
		}
		return map[string]any{"r": r.N * r.N}, nil
	})
	const N = 32
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, N)
	for i := 1; i <= N; i++ {
		n := i
		wg.Go(func() {
			if err := callSquare(ctx, host, n); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestPeerHandlerReturnsError(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, "generic", func(context.Context, json.RawMessage) (any, error) { return nil, errors.New("boom") })
	mustHandle(t, child, "shaped", func(context.Context, json.RawMessage) (any, error) {
		return nil, &Error{Code: CodeInvalidParams, Message: "nope"}
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := host.Call(ctx, "generic", nil); AsError(err) == nil || AsError(err).Code != CodeInternalError {
		t.Fatalf("generic error wrong: %v", err)
	}
	if _, err := host.Call(ctx, "shaped", nil); AsError(err) == nil || AsError(err).Code != CodeInvalidParams {
		t.Fatalf("shaped error wrong: %v", err)
	}
}

func TestSweepPlainHandlerErrorStaysOnThisSide(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, "leaky", func(context.Context, json.RawMessage) (any, error) {
		return nil, errors.New("open /srv/secret.db: permission denied")
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := host.Call(ctx, "leaky", nil)
	if we := AsError(err); we == nil || we.Code != CodeInternalError || we.Message != "internal handler error" {
		t.Fatalf("plain handler error crossed as %+v", we)
	}
}

func TestPeerEOFIsGraceful(t *testing.T) {
	connX, connY := net.Pipe()
	h := NewPeer(mustNewCodec(t, connX, connX, 0), RoleHost)
	h.Start()
	_ = connY.Close()
	waitChan(t, h.Done(), time.Second, "read loop did not exit on EOF")
	if err := h.FatalError(); err != nil {
		t.Fatalf("EOF should not be fatal, got %v", err)
	}
	_ = connX.Close()
}

func TestPeerReadEOFStopsOutboundFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var stdin bytes.Buffer
		host := NewPeer(mustNewCodec(t, bytes.NewReader(nil), &stdin, 0), RoleHost)
		host.Start()
		<-host.Done()
		if _, err := host.Call(t.Context(), MethodHTTP, HTTPRequestParams{Method: "POST"}); !errors.Is(err, ErrClosed) {
			t.Errorf("Call after EOF = %v, want ErrClosed", err)
		}
		if err := host.Notify(t.Context(), MethodCancel, CancelParams{RequestID: "1"}); !errors.Is(err, ErrClosed) {
			t.Errorf("Notify after EOF = %v, want ErrClosed", err)
		}
		synctest.Wait()
		if stdin.Len() != 0 {
			t.Fatalf("frames sent after EOF: %s", stdin.String())
		}
	})
}

type queuedWriteContext struct {
	context.Context
	waiting chan struct{}
}

func (c queuedWriteContext) Done() <-chan struct{} {
	c.waiting <- struct{}{}
	return c.Context.Done()
}

func TestPeerReadEOFDropsQueuedWritesButReplies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stdout, child := io.Pipe()
		var stdin bytes.Buffer
		codec := mustNewCodec(t, stdout, &stdin, 0)
		host := NewPeer(codec, RoleHost)
		host.Start()

		codec.mu.Lock()
		ctx := queuedWriteContext{t.Context(), make(chan struct{}, 2)}
		errs := make(chan error, 2)
		go func() { _, err := host.Call(ctx, MethodHTTP, HTTPRequestParams{Method: "POST"}); errs <- err }()
		go func() { errs <- host.Notify(ctx, MethodCancel, CancelParams{RequestID: "1"}) }()
		<-ctx.waiting
		<-ctx.waiting
		if _, err := io.WriteString(child, `{"jsonrpc":"2.0","id":8,"method":"unknown"}`+"\n"); err != nil {
			t.Fatal(err)
		}
		_ = child.Close()
		<-host.Done()
		for range 2 {
			if err := <-errs; !errors.Is(err, ErrClosed) {
				t.Errorf("queued write = %v, want ErrClosed", err)
			}
		}
		codec.mu.Unlock()
		synctest.Wait()
		var reply Frame
		if err := json.Unmarshal(stdin.Bytes(), &reply); err != nil {
			t.Fatalf("expected one reply, got %q: %v", stdin.String(), err)
		}
		if reply.ID == nil || *reply.ID != 8 || reply.Error == nil || reply.Error.Code != CodeMethodNotFound {
			t.Fatalf("unexpected reply after EOF: %s", stdin.String())
		}
	})
}

func TestServeSideInflightCap(t *testing.T) {
	served, flooder := newCustomPeerPair(t, []PeerOption{WithMaxServeInflight(2)}, []PeerOption{WithMaxInflight(64)})
	release := make(chan struct{})
	mustHandle(t, served, "block", func(ctx context.Context, _ json.RawMessage) (any, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return map[string]any{"ok": true}, nil
	})
	served.Start()
	flooder.Start()
	type res struct {
		raw json.RawMessage
		err error
	}
	results := make(chan res, 3)
	for range 3 {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			raw, err := flooder.Call(ctx, "block", nil)
			results <- res{raw, err}
		}()
	}
	var rejected *Error
	select {
	case r := <-results:
		rejected = AsError(r.err)
	case <-time.After(3 * time.Second):
		t.Fatal("no overflow rejection arrived")
	}
	if rejected == nil || rejected.Code != CodeInflightCap {
		t.Fatalf("overflow error = %v, want wire code %d", rejected, CodeInflightCap)
	}
	close(release)
	for i := range 2 {
		if r := <-results; r.err != nil {
			t.Fatalf("blocked call %d failed after release: %v", i, r.err)
		}
	}
}

func TestModuleCancelCancelsByFrameID(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	cancelled := make(chan struct{}, 1)
	mustHandle(t, child, "hang.until.cancelled", func(ctx context.Context, _ json.RawMessage) (any, error) {
		select {
		case <-ctx.Done():
			cancelled <- struct{}{}
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return "timeout", nil
		}
	})
	ids := make(chan uint64, 1)
	go func() {
		callCtx, c := context.WithTimeout(context.Background(), 4*time.Second)
		defer c()
		_, _ = host.CallWithID(callCtx, "hang.until.cancelled", nil, func(id uint64) { ids <- id })
	}()
	frameID := <-ids
	if frameID == 0 {
		t.Fatal("CallWithID reported id 0")
	}
	time.Sleep(100 * time.Millisecond)
	notifyCtx, nCancel := context.WithTimeout(context.Background(), time.Second)
	defer nCancel()
	if err := host.Notify(notifyCtx, MethodCancel, CancelParams{RequestID: strconv.FormatUint(frameID, 10)}); err != nil {
		t.Fatalf("Notify cancel: %v", err)
	}
	waitChan(t, cancelled, 600*time.Millisecond, "module.cancel did not cancel in-flight request")
}

func TestCallWithIDReportsAssignedFrameID(t *testing.T) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, "echo", func(context.Context, json.RawMessage) (any, error) { return "pong", nil })
	var first, second uint64
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := host.CallWithID(ctx, "echo", nil, func(id uint64) { first = id }); err != nil {
		t.Fatalf("first call: %v", err)
	}
	if _, err := host.CallWithID(ctx, "echo", nil, func(id uint64) { second = id }); err != nil {
		t.Fatalf("second call: %v", err)
	}
	if first != 1 || second != 2 {
		t.Fatalf("reported ids = %d, %d; want 1, 2", first, second)
	}

	cappedHost, cappedChild := newCustomPeerPair(t, []PeerOption{WithMaxInflight(1)}, nil)
	release := make(chan struct{})
	defer close(release)
	mustHandle(t, cappedChild, "block", func(context.Context, json.RawMessage) (any, error) { <-release; return nil, nil })
	cappedHost.Start()
	cappedChild.Start()
	go func() {
		cctx, c := context.WithTimeout(context.Background(), 3*time.Second)
		defer c()
		_, _ = cappedHost.Call(cctx, "block", nil)
	}()
	time.Sleep(100 * time.Millisecond)
	reported := make(chan uint64, 1)
	rejCtx, rejCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer rejCancel()
	if _, err := cappedHost.CallWithID(rejCtx, "block", nil, func(id uint64) { reported <- id }); !errors.Is(err, ErrInflightCap) {
		t.Fatalf("capped call: err = %v, want ErrInflightCap", err)
	}
	select {
	case id := <-reported:
		t.Fatalf("onID fired with id %d for rejected call", id)
	default:
	}
}

func checkNonCanonicalCancel(t *testing.T, rid string) {
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	cancelled := make(chan struct{}, 1)
	mustHandle(t, child, "hang.until.cancelled", func(ctx context.Context, _ json.RawMessage) (any, error) {
		select {
		case <-ctx.Done():
			cancelled <- struct{}{}
			return nil, ctx.Err()
		case <-time.After(1500 * time.Millisecond):
			return "survived", nil
		}
	})
	go func() {
		callCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_, _ = host.Call(callCtx, "hang.until.cancelled", nil)
	}()
	time.Sleep(100 * time.Millisecond)
	notifyCtx, nCancel := context.WithTimeout(context.Background(), time.Second)
	defer nCancel()
	if err := host.Notify(notifyCtx, MethodCancel, CancelParams{RequestID: rid}); err != nil {
		t.Fatalf("Notify cancel: %v", err)
	}
	select {
	case <-cancelled:
		t.Fatalf("RequestID %q cancelled frame id 1", rid)
	case <-time.After(700 * time.Millisecond):
	}
}

func TestModuleCancelNonCanonicalRequestIDIsNoOp(t *testing.T) {
	for _, rid := range []string{"notes-1", "1-not-the-frame-id", " 1", "01", "+1"} {
		t.Run(rid, func(t *testing.T) { checkNonCanonicalCancel(t, rid) })
	}
}

func servingHost(t *testing.T) (*Peer, net.Conn, <-chan struct{}) {
	t.Helper()
	connX, connY := net.Pipe()
	h := NewPeer(mustNewCodec(t, connX, connX, 0), RoleHost)
	started, done := make(chan struct{}), make(chan struct{})
	mustHandle(t, h, "wait", func(ctx context.Context, _ json.RawMessage) (any, error) {
		close(started)
		<-ctx.Done()
		close(done)
		return nil, ctx.Err()
	})
	h.Start()
	t.Cleanup(func() { _ = h.Close(); _ = connX.Close(); _ = connY.Close() })
	go func() { _, _ = io.Copy(io.Discard, connY) }()
	if _, err := connY.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"wait"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	waitChan(t, started, 2*time.Second, "handler never started")
	return h, connY, done
}

func TestFaultCancelsServedHandlers(t *testing.T) {
	h, raw, ended := servingHost(t)
	if _, err := raw.Write([]byte(`{"jsonrpc":"2.0","id":999,"result":{}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	<-h.FatalDone()
	waitChan(t, ended, 2*time.Second, "handler still running after protocol fault")
}

func TestCloseCancelsServedHandlers(t *testing.T) {
	h, _, ended := servingHost(t)
	_ = h.Close()
	waitChan(t, ended, 2*time.Second, "handler still running after Close")
}

func TestReadEOFCancelsServedHandlers(t *testing.T) {
	h, raw, ended := servingHost(t)
	_ = raw.Close()
	<-h.Done()
	waitChan(t, ended, 2*time.Second, "handler still running after EOF")
}

func TestServeGateRefusesRequest(t *testing.T) {
	var closed atomic.Bool
	var ran atomic.Int32
	host, child := newCustomPeerPair(t, []PeerOption{WithServeGate(func(method string) *Error {
		if closed.Load() && method == "host.x" {
			return &Error{Code: CodeCapabilityDenied, Message: "draining"}
		}
		return nil
	})}, nil)
	ok := func(context.Context, json.RawMessage) (any, error) { ran.Add(1); return "ok", nil }
	mustHandle(t, host, "host.x", ok)
	mustHandle(t, host, "host.y", ok)
	host.Start()
	child.Start()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := child.Call(ctx, "host.x", nil); err != nil {
		t.Fatalf("open gate: %v", err)
	}
	closed.Store(true)
	if _, err := child.Call(ctx, "host.x", nil); AsError(err) == nil || AsError(err).Code != CodeCapabilityDenied {
		t.Fatalf("closed gate: err = %v", err)
	}
	if _, err := child.Call(ctx, "host.y", nil); err != nil {
		t.Fatalf("ungated method: %v", err)
	}
	if ran.Load() != 2 {
		t.Errorf("handler ran %d times, want 2", ran.Load())
	}
	if err := child.Notify(ctx, "host.x", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := child.Call(ctx, "host.y", nil); err != nil {
		t.Fatal(err)
	}
	if ran.Load() != 3 {
		t.Errorf("handler ran %d times, want 3", ran.Load())
	}
}

func TestServeGatePanicRefuses(t *testing.T) {
	host, child := newCustomPeerPair(t, []PeerOption{WithServeGate(func(string) *Error { panic("boom") })}, nil)
	mustHandle(t, host, "host.x", func(context.Context, json.RawMessage) (any, error) { return "ok", nil })
	host.Start()
	child.Start()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := child.Call(ctx, "host.x", nil); AsError(err) == nil {
		t.Fatalf("panicking gate: err = %v, want refusal", err)
	}
}

type answerThenExitWriter struct {
	in     *io.PipeWriter
	exit   error
	exited <-chan struct{}
}

func (w *answerThenExitWriter) Write(b []byte) (int, error) {
	if _, err := io.WriteString(w.in, `{"jsonrpc":"2.0","id":1,"result":1}`+"\n"); err != nil {
		return 0, err
	}
	_ = w.in.CloseWithError(w.exit)
	<-w.exited
	return len(b), nil
}

func callThenExit(t *testing.T, exit error) {
	t.Helper()
	inR, inW := io.Pipe()
	w := &answerThenExitWriter{in: inW, exit: exit}
	peer := NewPeer(mustNewCodec(t, inR, w, 0), RoleHost)
	w.exited = peer.Done()
	peer.Start()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if raw, err := peer.Call(ctx, "echo", nil); err != nil || string(raw) != "1" {
		t.Fatalf("Call = %s, %v; want 1", raw, err)
	}
	if _, err := peer.Call(ctx, "echo", nil); err == nil {
		t.Fatal("a Call after the exit succeeded")
	}
}

func TestAnswerBeforeExitIsReturned(t *testing.T) {
	for name, exit := range map[string]error{"clean exit": io.EOF, "broken pipe": errors.New("file already closed")} {
		t.Run(name, func(t *testing.T) {
			for range 30 {
				callThenExit(t, exit)
			}
		})
	}
}

func TestNotifyWritesAreBounded(t *testing.T) {
	connX, connY := net.Pipe()
	defer connX.Close()
	defer connY.Close()
	p := NewPeer(mustNewCodec(t, connX, connX, 0), RoleHost, WithMaxInflight(2))
	notify := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		return p.Notify(ctx, "note", nil)
	}
	for i := range 2 {
		if err := notify(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("notify %d: %v, want DeadlineExceeded", i, err)
		}
	}
	if err := notify(); !errors.Is(err, ErrInflightCap) {
		t.Fatalf("notify past cap: %v, want ErrInflightCap", err)
	}
	go func() { _, _ = io.Copy(io.Discard, connY) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := notify()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("notify after reader resumed: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestCallDoneCtxAllocatesNoID(t *testing.T) {
	host, _, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	if _, err := host.CallWithID(ctx, "anything", nil, func(uint64) { called = true }); !errors.Is(err, context.Canceled) || called {
		t.Fatalf("err=%v called=%v", err, called)
	}
}

func blockedWritePeer(t *testing.T, inflight int) (*Peer, *io.PipeReader) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	t.Cleanup(func() { _ = outR.Close(); _ = inW.Close() })
	peer := NewPeer(mustNewCodec(t, inR, outW, 0), RoleHost, WithMaxInflight(inflight))
	peer.Start()
	t.Cleanup(func() { _ = peer.Close() })
	return peer, outR
}

func TestCallReturnsWhileWriteBlocked(t *testing.T) {
	peer, _ := blockedWritePeer(t, 4)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	errc := make(chan error, 1)
	go func() { _, err := peer.Call(ctx, "echo", nil); errc <- err }()
	select {
	case err := <-errc:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want DeadlineExceeded", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Call ignored deadline while write blocked")
	}
}

func TestAbandonedWriteKeepsInflightSlot(t *testing.T) {
	peer, outR := blockedWritePeer(t, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := peer.Call(ctx, "echo", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first call err = %v", err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel2()
	if _, err := peer.Call(ctx2, "echo", nil); !errors.Is(err, ErrInflightCap) {
		t.Fatalf("second call err = %v, want ErrInflightCap", err)
	}
	go func() { _, _ = io.Copy(io.Discard, outR) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		c, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		_, err := peer.Call(c, "echo", nil)
		cancel()
		if errors.Is(err, context.DeadlineExceeded) {
			return
		}
		if !errors.Is(err, ErrInflightCap) || time.Now().After(deadline) {
			t.Fatalf("slot recovery failed: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestWrittenCallsFreeTheirSlot(t *testing.T) {
	peer, outR := blockedWritePeer(t, 1)
	go func() { _, _ = io.Copy(io.Discard, outR) }()
	for i := range 3 {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		_, err := peer.Call(ctx, "echo", nil)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("call %d err = %v, want DeadlineExceeded", i, err)
		}
	}
}

func TestExpiredCallSendsNothing(t *testing.T) {
	peer, outR := blockedWritePeer(t, 4)
	got := make(chan int, 1)
	go func() { buf := make([]byte, 64); n, _ := outR.Read(buf); got <- n }()
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := peer.Call(expired, "echo", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want Canceled", err)
	}
	select {
	case n := <-got:
		t.Fatalf("an expired Call wrote %d bytes", n)
	case <-time.After(100 * time.Millisecond):
	}
}

type answerFirstWriter struct{ in *io.PipeWriter }

func (w answerFirstWriter) Write(b []byte) (int, error) {
	var req struct {
		ID uint64 `json:"id"`
	}
	if err := json.Unmarshal(b, &req); err != nil {
		return 0, err
	}
	go func() { _, _ = fmt.Fprintf(w.in, `{"jsonrpc":"2.0","id":%d,"result":1}`+"\n", req.ID) }()
	time.Sleep(50 * time.Millisecond)
	return len(b), nil
}

func TestAnsweredCallFreesSlotBeforeReturn(t *testing.T) {
	inR, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close() })
	peer := NewPeer(mustNewCodec(t, inR, answerFirstWriter{in: inW}, 0), RoleHost, WithMaxInflight(1))
	peer.Start()
	t.Cleanup(func() { _ = peer.Close() })
	for i := range 3 {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := peer.Call(ctx, "echo", nil)
		cancel()
		if err != nil {
			t.Fatalf("call %d err = %v", i, err)
		}
	}
}

func TestCloseEndsBlockedCall(t *testing.T) {
	peer, _ := blockedWritePeer(t, 4)
	errc := make(chan error, 1)
	go func() { _, err := peer.Call(context.Background(), "echo", nil); errc <- err }()
	time.Sleep(20 * time.Millisecond)
	_ = peer.Close()
	select {
	case err := <-errc:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("err = %v, want ErrClosed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close left a Call blocked on its write")
	}
}

func TestFrameErrorAndRoleAccessors(t *testing.T) {
	id := uint64(7)
	var none *Frame
	ok := &Frame{JSONRPC: "2.0", ID: &id, Result: json.RawMessage(`{}`)}
	failed := &Frame{JSONRPC: "2.0", ID: &id, Error: &Error{Code: CodeInflightCap, Message: "busy"}}
	if none.HasID() || none.IDValue() != 0 || none.IsSuccess() || none.IsError() || (&Frame{Method: "x"}).HasID() {
		t.Error("a nil frame or a notification reported an id or an outcome")
	}
	if !ok.HasID() || ok.IDValue() != 7 || !ok.IsSuccess() || ok.IsError() || failed.IsSuccess() || !failed.IsError() {
		t.Errorf("response outcomes wrong: ok=%+v failed=%+v", ok, failed)
	}
	if got := failed.Error.Error(); got != "moduleproto: rpc error -32098: busy" {
		t.Errorf("Error() = %q", got)
	}
	if !errors.Is(failed.Error, ErrInflightCap) || errors.Is(&Error{Code: -32000}, ErrInflightCap) || errors.Is(failed.Error, io.EOF) {
		t.Error("only an inflight-cap *Error matches ErrInflightCap")
	}
	if !errors.Is(fmt.Errorf("read: %w", &OvercapError{Size: 9, Cap: 4}), &OvercapError{}) || errors.Is(&OvercapError{}, io.EOF) {
		t.Error("any *OvercapError matches another, and nothing else")
	}
}

func TestRoleRangeAndHintHelpers(t *testing.T) {
	for role, want := range map[Role]string{RoleHost: "host", RoleChild: "child", Role(9): "role(9)"} {
		if role.String() != want {
			t.Errorf("Role(%d).String() = %q, want %q", int(role), role.String(), want)
		}
	}
	r := ProtoRange{Min: 2, Max: 4}
	if !r.Contains(2) || !r.Contains(4) || r.Contains(1) || r.Contains(5) {
		t.Error("ProtoRange.Contains must be inclusive at both ends")
	}
	if _, err := Negotiate(DefaultProtoRange, ProtoRange{Min: 3, Max: 2}); !errors.Is(err, ErrNegotiation) {
		t.Errorf("Negotiate with a malformed child range: %v", err)
	}
	if hint := Bool(false); hint == nil || *hint || !*Bool(true) {
		t.Error("Bool must point at the value it was given")
	}
}

func TestEncodeJSONAndMarshalParams(t *testing.T) {
	codec, err := NewCodec(strings.NewReader(""), io.Discard, 4096)
	if err != nil || codec.MaxFrameBytes() != 4096 || NewPeer(codec, RoleChild).Role() != RoleChild {
		t.Fatalf("codec cap or peer role not kept: %v", err)
	}
	if raw, err := EncodeJSON(nil); raw != nil || err != nil {
		t.Errorf("EncodeJSON(nil) = %s, %v", raw, err)
	}
	if raw, err := EncodeJSON(map[string]int{"a": 1}); string(raw) != `{"a":1}` || err != nil {
		t.Errorf("EncodeJSON(map) = %s, %v", raw, err)
	}
	if raw, err := EncodeJSON(make(chan int)); raw != nil || err == nil {
		t.Errorf("EncodeJSON(chan) = %s, %v", raw, err)
	}
	for _, tc := range []struct {
		in      any
		want    string
		wantErr bool
	}{
		{nil, "", false},
		{json.RawMessage(nil), "", false},
		{json.RawMessage(`[1]`), "[1]", false},
		{[]byte{}, "", false},
		{[]byte(`{"k":true}`), `{"k":true}`, false},
		{[]byte(`{"k":`), "", true},
		{struct{ N int }{3}, `{"N":3}`, false},
		{make(chan int), "", true},
	} {
		got, err := marshalParams(tc.in)
		if string(got) != tc.want || (err != nil) != tc.wantErr || (tc.want == "" && got != nil) {
			t.Errorf("marshalParams(%#v) = %q, %v; want %q, error=%t", tc.in, got, err, tc.want, tc.wantErr)
		}
	}
}
