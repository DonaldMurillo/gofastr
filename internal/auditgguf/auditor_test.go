package auditgguf

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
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

// writeSyntheticGGUF writes a valid minimal 1-layer Llama GGUF v3 file with F32 tensors
// to verify end-to-end pure-Go binary parsing, BPE tokenization, KV prefix warmup, and generation.
func writeSyntheticGGUF(t *testing.T, path string) {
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

	type tensorSpec struct {
		name  string
		dims  []uint64
		ttype uint32
		raw   []byte
	}
	f32Bytes := func(n int, v float32) []byte {
		var b bytes.Buffer
		for range n {
			_ = binary.Write(&b, binary.LittleEndian, math.Float32bits(v))
		}
		return b.Bytes()
	}
	q8Bytes := func(rows, cols int) []byte {
		// Q8_0: each 32-element block = 2-byte fp16 scale (0x3800 = 0.5) + 32 int8s.
		nBlocks := (rows * cols) / 32
		out := make([]byte, nBlocks*34)
		for blk := range nBlocks {
			off := blk * 34
			binary.LittleEndian.PutUint16(out[off:off+2], 0x2c00) // ~0.0625 fp16
			for j := range 32 {
				out[off+2+j] = byte(int8((j % 5) - 2))
			}
		}
		return out
	}
	q4Bytes := func(rows, cols int) []byte {
		// Q4_0: each 32-element block = 2-byte fp16 scale + 16 packed uint4 bytes.
		nBlocks := (rows * cols) / 32
		out := make([]byte, nBlocks*18)
		for blk := range nBlocks {
			off := blk * 18
			binary.LittleEndian.PutUint16(out[off:off+2], 0x2c00)
			for j := range 16 {
				out[off+2+j] = 0x88 // nibble 8 -> (8 - 8) = 0
			}
		}
		return out
	}
	tensors := []tensorSpec{
		{"token_embd.weight", []uint64{dim, uint64(vocabSize)}, GGMLTypeQ8_0, q8Bytes(vocabSize, dim)},
		{"blk.0.attn_norm.weight", []uint64{dim}, GGMLTypeF32, f32Bytes(dim, 1.0)},
		{"blk.0.attn_q.weight", []uint64{dim, dim}, GGMLTypeQ4_0, q4Bytes(dim, dim)},
		{"blk.0.attn_k.weight", []uint64{dim, dim}, GGMLTypeQ4_0, q4Bytes(dim, dim)},
		{"blk.0.attn_v.weight", []uint64{dim, dim}, GGMLTypeQ4_0, q4Bytes(dim, dim)},
		{"blk.0.attn_output.weight", []uint64{dim, dim}, GGMLTypeQ4_0, q4Bytes(dim, dim)},
		{"blk.0.ffn_norm.weight", []uint64{dim}, GGMLTypeF32, f32Bytes(dim, 1.0)},
		{"blk.0.ffn_gate.weight", []uint64{dim, hidden}, GGMLTypeQ4_0, q4Bytes(hidden, dim)},
		{"blk.0.ffn_up.weight", []uint64{dim, hidden}, GGMLTypeQ4_0, q4Bytes(hidden, dim)},
		{"blk.0.ffn_down.weight", []uint64{hidden, dim}, GGMLTypeQ4_0, q4Bytes(dim, hidden)},
		{"output_norm.weight", []uint64{dim}, GGMLTypeF32, f32Bytes(dim, 1.0)},
	}

	var buf bytes.Buffer
	writeStr := func(s string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	writeKVStr := func(k, v string) {
		writeStr(k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(8)) // GGUF string
		writeStr(v)
	}
	writeKVU32 := func(k string, v uint32) {
		writeStr(k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(4)) // uint32
		_ = binary.Write(&buf, binary.LittleEndian, v)
	}
	writeKVF32 := func(k string, v float32) {
		writeStr(k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(6)) // float32
		_ = binary.Write(&buf, binary.LittleEndian, math.Float32bits(v))
	}
	writeKVStrArr := func(k string, arr []string) {
		writeStr(k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(9)) // array
		_ = binary.Write(&buf, binary.LittleEndian, uint32(8)) // elem string
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(arr)))
		for _, s := range arr {
			writeStr(s)
		}
	}
	writeKVI32Arr := func(k string, arr []int32) {
		writeStr(k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(9)) // array
		_ = binary.Write(&buf, binary.LittleEndian, uint32(5)) // int32
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(arr)))
		for _, v := range arr {
			_ = binary.Write(&buf, binary.LittleEndian, v)
		}
	}

	// Header: magic, version=3, n_tensors, n_kv
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(tensors)))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(14)) // 14 KV entries

	writeKVStr("general.architecture", "llama")
	writeKVStr("general.name", "tiny-audit-s1")
	writeKVU32("llama.embedding_length", dim)
	writeKVU32("llama.feed_forward_length", hidden)
	writeKVU32("llama.block_count", 1)
	writeKVU32("llama.attention.head_count", nHeads)
	writeKVU32("llama.attention.head_count_kv", nKV)
	writeKVU32("llama.context_length", 256)
	writeKVF32("llama.rope.freq_base", 10000.0)
	writeKVF32("llama.attention.layer_norm_rms_epsilon", 1e-5)
	writeKVU32("tokenizer.ggml.eos_token_id", 1)
	writeKVStrArr("tokenizer.ggml.tokens", vocab)
	writeKVStrArr("tokenizer.ggml.merges", []string{"a e"})
	tokTypes := make([]int32, len(vocab))
	tokTypes[0], tokTypes[1] = 3, 3 // control tokens
	writeKVI32Arr("tokenizer.ggml.token_type", tokTypes)

	// Tensor info headers with 32-byte aligned offsets.
	var dataBuf bytes.Buffer
	for _, ts := range tensors {
		for dataBuf.Len()%32 != 0 {
			dataBuf.WriteByte(0)
		}
		offset := uint64(dataBuf.Len())
		writeStr(ts.name)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(ts.dims)))
		for _, d := range ts.dims {
			_ = binary.Write(&buf, binary.LittleEndian, d)
		}
		_ = binary.Write(&buf, binary.LittleEndian, ts.ttype)
		_ = binary.Write(&buf, binary.LittleEndian, offset)
		dataBuf.Write(ts.raw)
	}

	for buf.Len()%32 != 0 {
		buf.WriteByte(0)
	}
	buf.Write(dataBuf.Bytes())

	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write synthetic gguf: %v", err)
	}
}
