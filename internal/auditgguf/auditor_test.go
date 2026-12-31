package auditgguf

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
)

func TestLazyAuditorDefersLoadUntilNeeded(t *testing.T) {
	lazy := NewLazyAuditor("/nonexistent/model.gguf")
	if lazy.Loaded() {
		t.Fatal("LazyAuditor should not load weights on construction")
	}
	if lazy.Name() != "gguf:model" {
		t.Fatalf("unexpected name: %q", lazy.Name())
	}
	// Clean snapshot with zero borderline signals must settle in Tier 0 without touching GGUF.
	clean := &uiaudit.PageSnapshot{
		Context:  uiaudit.PageContext{Path: "/", PageKind: "custom"},
		Viewport: uiaudit.ViewportSpec{Name: "desktop", Width: 1280, Height: 900},
		Scheme:   "light",
	}
	node := uiaudit.EvaluateSnapshot(context.Background(), clean, nil, uiaudit.RunConfig{
		LocalNeural: lazy,
	})
	if node.Status != uiaudit.AuditPass {
		t.Fatalf("expected PASS, got %s", node.Status)
	}
	if lazy.Loaded() {
		t.Fatal("LazyAuditor should remain unloaded when Tier 0 settles cleanly")
	}
}

func TestSyntheticGGUFFullForwardPassAndInstallVerify(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "tiny-s1.gguf")
	writeSyntheticGGUF(t, srcPath)

	// Install into isolated cache path and verify SHA-256 + GGUF header.
	cachePath := filepath.Join(dir, "cache", DefaultQ4Filename)
	digest, err := InstallFromFile(srcPath, cachePath, "")
	if err != nil {
		t.Fatalf("InstallFromFile: %v", err)
	}
	gotDigest, cfg, err := VerifyGGUF(cachePath, digest)
	if err != nil {
		t.Fatalf("VerifyGGUF: %v", err)
	}
	if gotDigest != digest || cfg.Dim != 32 || cfg.NLayers != 1 {
		t.Fatalf("unexpected verify result: digest=%s cfg=%+v", gotDigest, cfg)
	}

	// OpenAuditor warms the system-prompt KV prefix and runs CPU inference cleanly.
	aud, err := OpenAuditor(cachePath)
	if err != nil {
		t.Fatalf("OpenAuditor: %v", err)
	}
	res, err := aud.AuditLayout(context.Background(), "ROUTE: $ROUTE0 kind=entity_list\nOVERFLOW: doc_px=0 offender=none", nil)
	if err != nil {
		t.Fatalf("AuditLayout: %v", err)
	}
	if res.ModelName == "" || res.Confidence < 0 || res.Confidence > 1 {
		t.Fatalf("unexpected neural audit result: %+v", res)
	}
}

type syntheticTensorSpec struct {
	name  string
	dims  []uint64
	ttype uint32
	raw   []byte
}

type ggufTestWriter struct {
	buf bytes.Buffer
}

func (w *ggufTestWriter) writeStr(s string) {
	_ = binary.Write(&w.buf, binary.LittleEndian, uint64(len(s)))
	w.buf.WriteString(s)
}

func (w *ggufTestWriter) writeKVStr(k, v string) {
	w.writeStr(k)
	_ = binary.Write(&w.buf, binary.LittleEndian, uint32(8))
	w.writeStr(v)
}

func (w *ggufTestWriter) writeKVU32(k string, v uint32) {
	w.writeStr(k)
	_ = binary.Write(&w.buf, binary.LittleEndian, uint32(4))
	_ = binary.Write(&w.buf, binary.LittleEndian, v)
}

func (w *ggufTestWriter) writeKVF32(k string, v float32) {
	w.writeStr(k)
	_ = binary.Write(&w.buf, binary.LittleEndian, uint32(6))
	_ = binary.Write(&w.buf, binary.LittleEndian, math.Float32bits(v))
}

func (w *ggufTestWriter) writeKVStrArr(k string, arr []string) {
	w.writeStr(k)
	_ = binary.Write(&w.buf, binary.LittleEndian, uint32(9))
	_ = binary.Write(&w.buf, binary.LittleEndian, uint32(8))
	_ = binary.Write(&w.buf, binary.LittleEndian, uint64(len(arr)))
	for _, s := range arr {
		w.writeStr(s)
	}
}

func (w *ggufTestWriter) writeKVI32Arr(k string, arr []int32) {
	w.writeStr(k)
	_ = binary.Write(&w.buf, binary.LittleEndian, uint32(9))
	_ = binary.Write(&w.buf, binary.LittleEndian, uint32(5))
	_ = binary.Write(&w.buf, binary.LittleEndian, uint64(len(arr)))
	for _, v := range arr {
		_ = binary.Write(&w.buf, binary.LittleEndian, v)
	}
}

func (w *ggufTestWriter) writeTensors(tensors []syntheticTensorSpec) {
	var dataBuf bytes.Buffer
	for _, ts := range tensors {
		for dataBuf.Len()%32 != 0 {
			dataBuf.WriteByte(0)
		}
		offset := uint64(dataBuf.Len())
		w.writeStr(ts.name)
		_ = binary.Write(&w.buf, binary.LittleEndian, uint32(len(ts.dims)))
		for _, d := range ts.dims {
			_ = binary.Write(&w.buf, binary.LittleEndian, d)
		}
		_ = binary.Write(&w.buf, binary.LittleEndian, ts.ttype)
		_ = binary.Write(&w.buf, binary.LittleEndian, offset)
		dataBuf.Write(ts.raw)
	}
	for w.buf.Len()%32 != 0 {
		w.buf.WriteByte(0)
	}
	w.buf.Write(dataBuf.Bytes())
}

func syntheticF32Bytes(n int, v float32) []byte {
	var b bytes.Buffer
	for range n {
		_ = binary.Write(&b, binary.LittleEndian, math.Float32bits(v))
	}
	return b.Bytes()
}

func syntheticQ8Bytes(rows, cols int) []byte {
	nBlocks := (rows * cols) / 32
	out := make([]byte, nBlocks*34)
	for blk := range nBlocks {
		off := blk * 34
		binary.LittleEndian.PutUint16(out[off:off+2], 0x2c00)
		for j := range 32 {
			out[off+2+j] = byte(int8((j % 5) - 2))
		}
	}
	return out
}

func syntheticQ4Bytes(rows, cols int) []byte {
	nBlocks := (rows * cols) / 32
	out := make([]byte, nBlocks*18)
	for blk := range nBlocks {
		off := blk * 18
		binary.LittleEndian.PutUint16(out[off:off+2], 0x2c00)
		for j := range 16 {
			out[off+2+j] = 0x88
		}
	}
	return out
}

func writeSyntheticGGUF(t *testing.T, path string, ropeDim ...uint32) {
	t.Helper()
	const (
		dim    = 32
		hidden = 64
		nHeads = 2
		nKV    = 2
	)
	vocab := []string{
		"<|im_start|>", "<|im_end|>", "\n", " ", "system", "user", "assistant",
		"PASS", ":", "clean", "ROUTE", "OVERFLOW", "a", "e", "i", "o", "u",
		"t", "s", "r", "n", "d", "l", "c", "p", "m", "f", "g", "h", "k", "0", "1",
	}
	vocabSize := len(vocab)
	tensors := []syntheticTensorSpec{
		{"token_embd.weight", []uint64{dim, uint64(vocabSize)}, GGMLTypeQ8_0, syntheticQ8Bytes(vocabSize, dim)},
		{"blk.0.attn_norm.weight", []uint64{dim}, GGMLTypeF32, syntheticF32Bytes(dim, 1.0)},
		{"blk.0.attn_q.weight", []uint64{dim, dim}, GGMLTypeQ4_0, syntheticQ4Bytes(dim, dim)},
		{"blk.0.attn_k.weight", []uint64{dim, dim}, GGMLTypeQ4_0, syntheticQ4Bytes(dim, dim)},
		{"blk.0.attn_v.weight", []uint64{dim, dim}, GGMLTypeQ4_0, syntheticQ4Bytes(dim, dim)},
		{"blk.0.attn_output.weight", []uint64{dim, dim}, GGMLTypeQ4_0, syntheticQ4Bytes(dim, dim)},
		{"blk.0.ffn_norm.weight", []uint64{dim}, GGMLTypeF32, syntheticF32Bytes(dim, 1.0)},
		{"blk.0.ffn_gate.weight", []uint64{dim, hidden}, GGMLTypeQ4_0, syntheticQ4Bytes(hidden, dim)},
		{"blk.0.ffn_up.weight", []uint64{dim, hidden}, GGMLTypeQ4_0, syntheticQ4Bytes(hidden, dim)},
		{"blk.0.ffn_down.weight", []uint64{hidden, dim}, GGMLTypeQ4_0, syntheticQ4Bytes(dim, hidden)},
		{"output_norm.weight", []uint64{dim}, GGMLTypeF32, syntheticF32Bytes(dim, 1.0)},
	}

	var w ggufTestWriter
	w.buf.WriteString("GGUF")
	_ = binary.Write(&w.buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&w.buf, binary.LittleEndian, uint64(len(tensors)))
	_ = binary.Write(&w.buf, binary.LittleEndian, uint64(14+len(ropeDim)))

	w.writeKVStr("general.architecture", "llama")
	w.writeKVStr("general.name", "tiny-audit-s1")
	w.writeKVU32("llama.embedding_length", dim)
	w.writeKVU32("llama.feed_forward_length", hidden)
	w.writeKVU32("llama.block_count", 1)
	w.writeKVU32("llama.attention.head_count", nHeads)
	w.writeKVU32("llama.attention.head_count_kv", nKV)
	w.writeKVU32("llama.context_length", 512)
	w.writeKVF32("llama.rope.freq_base", 10000.0)
	w.writeKVF32("llama.attention.layer_norm_rms_epsilon", 1e-5)
	for _, d := range ropeDim {
		w.writeKVU32("llama.rope.dimension_count", d)
	}
	w.writeKVU32("tokenizer.ggml.eos_token_id", 1)
	w.writeKVStrArr("tokenizer.ggml.tokens", vocab)
	w.writeKVStrArr("tokenizer.ggml.merges", []string{"a e"})
	tokTypes := make([]int32, len(vocab))
	tokTypes[0], tokTypes[1] = 3, 3
	w.writeKVI32Arr("tokenizer.ggml.token_type", tokTypes)
	w.writeTensors(tensors)

	if err := os.WriteFile(path, w.buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write synthetic gguf: %v", err)
	}
}

func TestLazyAuditorCancelledContextRetryable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tiny-s1.gguf")
	writeSyntheticGGUF(t, path)

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	lazyUI := NewLazyAuditor(path)
	if _, err := lazyUI.AuditLayout(cancelled, "ROUTE: $ROUTE0", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on UI lazy init, got %v", err)
	}
	if lazyUI.Loaded() {
		t.Fatal("LazyAuditor must not load weights on already-cancelled context")
	}
	if _, err := lazyUI.AuditLayout(context.Background(), "ROUTE: $ROUTE0", nil); err != nil {
		t.Fatalf("live call after cancellation should succeed, got %v", err)
	}
	if !lazyUI.Loaded() {
		t.Fatal("LazyAuditor should be loaded after live call")
	}

	lazyCode := NewLazyCodeAuditor(path)
	if _, err := lazyCode.AuditCode(cancelled, "code-audit-prompt-v1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on code lazy init, got %v", err)
	}
	if lazyCode.Loaded() {
		t.Fatal("LazyCodeAuditor must not load weights on already-cancelled context")
	}
	if _, err := lazyCode.AuditCode(context.Background(), "code-audit-prompt-v1"); err != nil {
		t.Fatalf("live code call after cancellation should succeed, got %v", err)
	}
}

func TestResolveCodeAuditor(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("LOCALAPPDATA", dir)
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv(EnvCodeModelPath, "")
	if aud := ResolveCodeAuditor(""); aud != nil {
		t.Fatalf("empty cache selected %v", aud)
	}
	path, err := DefaultCodeModelPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeSyntheticGGUF(t, path)
	aud, ok := ResolveCodeAuditor("").(*LazyCodeAuditor)
	if !ok || aud.path != path || aud.Loaded() {
		t.Fatalf("expected deferred cached code model, got %v", aud)
	}
	res, err := aud.AuditCode(t.Context(), "code-audit-prompt-v1\nSLOT $FILE0 kind=file")
	if err != nil || res.ModelName != aud.Name() || !aud.Loaded() {
		t.Fatalf("cached model inference: %+v, %v", res, err)
	}
	t.Setenv(EnvCodeModelPath, "off")
	if got := ResolveCodeAuditor(""); got != nil {
		t.Fatalf("disabled model selected %v", got)
	}
	if got := ResolveCodeAuditor(path); got == nil || got.Name() != aud.Name() {
		t.Fatalf("explicit path did not override environment: %v", got)
	}
}

func TestResolveModelPathAutoEnvAndDisable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv(EnvModelPath, "")

	cachePath, err := DefaultModelPath()
	if err != nil {
		t.Fatalf("DefaultModelPath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, []byte("GGUF"), 0o644); err != nil {
		t.Fatal(err)
	}
	customPath := filepath.Join(home, "custom.gguf")
	if err := os.WriteFile(customPath, []byte("GGUF"), 0o644); err != nil {
		t.Fatal(err)
	}

	if got := ResolveModelPath(""); got != cachePath {
		t.Fatalf("empty spec: got %q, want %q", got, cachePath)
	}
	if got := ResolveModelPath("auto"); got != cachePath {
		t.Fatalf("auto spec: got %q, want %q", got, cachePath)
	}
	t.Setenv(EnvModelPath, customPath)
	if got := ResolveModelPath("auto"); got != customPath {
		t.Fatalf("auto with env override: got %q, want %q", got, customPath)
	}
	t.Setenv(EnvModelPath, "off")
	if got := ResolveModelPath("auto"); got != "" {
		t.Fatalf("auto with env=off: got %q, want empty", got)
	}
	t.Setenv(EnvModelPath, customPath)
	for _, dis := range []string{"off", "none", "false", "0"} {
		if got := ResolveModelPath(dis); got != "" {
			t.Fatalf("disable spec %q: got %q, want empty", dis, got)
		}
	}
}

func TestTensorByteSizeRejectsOverflow(t *testing.T) {
	if _, err := tensorByteSize([]uint64{1 << 62}, GGMLTypeF32); err == nil {
		t.Fatal("expected F32 byte-size overflow error")
	}
	if _, err := tensorByteSize([]uint64{32, 542551296285575048}, GGMLTypeQ8_0); err == nil {
		t.Fatal("expected Q8_0 byte-size overflow error")
	}
}

func TestLoadTokenizerRejectsEmptyControlToken(t *testing.T) {
	f := &GGUFFile{
		KV: map[string]any{
			"tokenizer.ggml.tokens":     []string{"", "<|im_end|>", "a"},
			"tokenizer.ggml.merges":     []string{},
			"tokenizer.ggml.token_type": []int32{3, 3, 1},
		},
	}
	if _, err := LoadTokenizer(f); err == nil {
		t.Fatal("expected LoadTokenizer to reject empty control token")
	}
}

func TestGenerateAndAuditorsRejectTruncatedOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tiny-s1.gguf")
	writeSyntheticGGUF(t, path)

	aud, err := OpenAuditor(path)
	if err != nil {
		t.Fatalf("OpenAuditor: %v", err)
	}
	aud.model.Tokenizer.EOSID = 999
	aud.model.Tokenizer.EOTID = 998
	aud.maxNewTokens = 2

	gen, err := aud.model.Generate(context.Background(), aud.FormatChatML("ROUTE: $ROUTE0"), 2)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if gen.StopReason != StopReasonLength {
		t.Fatalf("expected StopReason=%q, got %q", StopReasonLength, gen.StopReason)
	}
	if _, err := aud.AuditLayout(context.Background(), "ROUTE: $ROUTE0", nil); !errors.Is(err, ErrIncompleteGeneration) {
		t.Fatalf("expected ErrIncompleteGeneration from AuditLayout, got %v", err)
	}

	codeAud, err := OpenCodeAuditor(path)
	if err != nil {
		t.Fatalf("OpenCodeAuditor: %v", err)
	}
	codeAud.model.Tokenizer.EOSID = 999
	codeAud.model.Tokenizer.EOTID = 998
	codeAud.maxNewTokens = 2
	if _, err := codeAud.AuditCode(context.Background(), "code-audit-prompt-v1"); !errors.Is(err, ErrIncompleteGeneration) {
		t.Fatalf("expected ErrIncompleteGeneration from AuditCode, got %v", err)
	}
}

func TestVerifyRefusesBadRopeDimension(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rope.gguf")
	for _, tc := range []struct {
		dim    uint32
		refuse bool
	}{
		{16, false}, // the head size of the synthetic model
		{8, false},
		{15, true},
		{18, true},
	} {
		writeSyntheticGGUF(t, path, tc.dim)
		_, _, err := VerifyGGUF(path, "")
		if refused := err != nil && strings.Contains(err.Error(), "rope.dimension_count"); refused != tc.refuse {
			t.Errorf("rope dimension %d refused=%t (err %v), want %t", tc.dim, refused, err, tc.refuse)
		}
	}

	// Only the config is parsed here: without the check, loading a model with
	// this value fills memory with rope tables.
	writeSyntheticGGUF(t, path, 4294967294)
	f, err := ReadGGUFFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := LoadTokenizer(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseModelConfig(f, tok); err == nil {
		t.Error("rope dimension 4294967294 passed the config check")
	}
}

func TestInstallVerifiesTheDigestAndLeavesNoPartialFile(t *testing.T) {
	body := []byte("synthetic gguf bytes")
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	dir := t.TempDir()
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer srv.Close()
	src := filepath.Join(dir, "src.gguf")
	if err := os.WriteFile(src, body, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		source  string
		install func(source, dest, want string) (string, error)
	}{
		"file": {src, InstallFromFile},
		"url": {srv.URL + "/src.gguf", func(source, dest, want string) (string, error) {
			return InstallFromURL(context.Background(), source, dest, want)
		}},
	} {
		dest := filepath.Join(dir, name, "nested", "model.gguf")
		got, err := tc.install(tc.source, dest, " "+strings.ToUpper(digest)+" ")
		if data, _ := os.ReadFile(dest); err != nil || got != digest || !bytes.Equal(data, body) {
			t.Errorf("%s: digest %q, err %v, installed %q; want %s and the source bytes", name, got, err, data, digest)
		}
		bad := filepath.Join(dir, name, "bad.gguf")
		if _, err := tc.install(tc.source, bad, "deadbeef"); err == nil || !strings.Contains(err.Error(), "sha256 mismatch: got "+digest) {
			t.Errorf("%s: a wrong digest gave err %v", name, err)
		}
		if left, _ := filepath.Glob(bad + "*"); len(left) != 0 {
			t.Errorf("%s: a refused install left %v behind", name, left)
		}
		if _, err := tc.install(tc.source+".absent", filepath.Join(dir, name, "absent.gguf"), ""); err == nil {
			t.Errorf("%s: a missing source installed without error", name)
		}
	}
	if _, err := InstallFromURL(context.Background(), srv.URL+"/absent.gguf", filepath.Join(dir, "x.gguf"), ""); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Errorf("a missing download: err %v, want the status named", err)
	}
	if _, err := InstallFromURL(context.Background(), "://bad", filepath.Join(dir, "x.gguf"), ""); err == nil {
		t.Error("an unparsable URL installed without error")
	}
}

func TestReadGGUFValueDecodesEveryScalarType(t *testing.T) {
	le := binary.LittleEndian
	for _, tc := range []struct {
		vtype uint32
		raw   []byte
		want  any
		asU64 string
	}{
		{ggufValUint8, []byte{7}, uint8(7), "7 true"},
		{ggufValInt8, []byte{0xff}, int8(-1), "0 false"},
		{ggufValInt8, []byte{5}, int8(5), "5 true"},
		{ggufValUint16, le.AppendUint16(nil, 513), uint16(513), "513 true"},
		{ggufValInt16, le.AppendUint16(nil, 0xffff), int16(-1), "0 false"},
		{ggufValInt16, le.AppendUint16(nil, 9), int16(9), "9 true"},
		{ggufValUint32, le.AppendUint32(nil, 70000), uint32(70000), "70000 true"},
		{ggufValInt32, le.AppendUint32(nil, 0xffffffff), int32(-1), "0 false"},
		{ggufValInt32, le.AppendUint32(nil, 11), int32(11), "11 true"},
		{ggufValUint64, le.AppendUint64(nil, 1<<40), uint64(1 << 40), "1099511627776 true"},
		{ggufValInt64, le.AppendUint64(nil, math.MaxUint64), int64(-1), "0 false"},
		{ggufValInt64, le.AppendUint64(nil, 13), int64(13), "13 true"},
		{ggufValFloat32, le.AppendUint32(nil, math.Float32bits(1.5)), float32(1.5), "0 false"},
		{ggufValFloat64, le.AppendUint64(nil, math.Float64bits(2.5)), float64(2.5), "0 false"},
		{ggufValBool, []byte{1}, true, "0 false"},
		{ggufValBool, []byte{0}, false, "0 false"},
	} {
		got, err := readGGUFValue(bytes.NewReader(tc.raw), tc.vtype)
		n, ok := asUint64(got)
		if err != nil || got != tc.want || fmt.Sprint(n, ok) != tc.asU64 {
			t.Errorf("type %d of % x = %#v (err %v), as uint64 %d %v; want %#v, %s", tc.vtype, tc.raw, got, err, n, ok, tc.want, tc.asU64)
		}
		if _, err := readGGUFValue(bytes.NewReader(nil), tc.vtype); err == nil {
			t.Errorf("type %d decoded from no bytes", tc.vtype)
		}
	}
	if _, err := readGGUFValue(bytes.NewReader([]byte{1}), 99); err == nil || !strings.Contains(err.Error(), "unknown gguf value type 99") {
		t.Errorf("an unknown value type: err %v", err)
	}
	arr := le.AppendUint64(le.AppendUint32(nil, ggufValUint8), 3)
	got, err := readGGUFValue(bytes.NewReader(append(arr, 4, 5, 6)), ggufValArray)
	if err != nil || fmt.Sprint(got) != "[4 5 6]" {
		t.Errorf("a uint8 array = %v, err %v; want [4 5 6]", got, err)
	}
	if _, err := readGGUFValue(bytes.NewReader(append(arr, 4)), ggufValArray); err == nil {
		t.Error("a truncated array decoded without error")
	}
	if _, err := readGGUFValue(bytes.NewReader(le.AppendUint64(le.AppendUint32(nil, ggufValUint8), 1<<25)), ggufValArray); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("an oversized array: err %v", err)
	}
}
