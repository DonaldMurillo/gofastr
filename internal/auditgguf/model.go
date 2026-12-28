package auditgguf

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"runtime"
	"strings"
	"sync"
)

const (
	defaultMaxSeqLen = 1024

	StopReasonEOS    = "stop"
	StopReasonLength = "length"
)

// ErrIncompleteGeneration is returned when generation hits a token or sequence limit without an end token.
var ErrIncompleteGeneration = errors.New("gguf: generation stopped before end token")

// ModelConfig captures Llama-family transformer hyperparameters loaded from GGUF metadata.
type ModelConfig struct {
	Arch          string
	Name          string
	Dim           int
	HiddenDim     int
	NLayers       int
	NHeads        int
	NKVHeads      int
	HeadDim       int
	KVDim         int
	VocabSize     int
	ContextLength int
	MaxSeqLen     int
	RopeDim       int
	RopeFreqBase  float64
	RMSEpsilon    float32
}

type layerWeights struct {
	attnNorm []float32
	ffnNorm  []float32
	wq       q8Matrix
	wk       q8Matrix
	wv       q8Matrix
	wo       q8Matrix
	wGate    q8Matrix
	wUp      q8Matrix
	wDown    q8Matrix
}

type q8Matrix struct {
	ttype    uint32
	rows     int
	cols     int
	rowBytes int
	data     []byte
}

// Model holds loaded weights, tokenizer, scratch buffers, and an optional cached KV prefix.
type Model struct {
	Config    ModelConfig
	Tokenizer *Tokenizer

	tokenEmbd  q8Matrix
	lmHead     q8Matrix
	outputNorm []float32
	layers     []layerWeights

	ropeCos []float32
	ropeSin []float32

	workers int

	mu       sync.Mutex
	x        []float32
	xb       []float32
	xb2      []float32
	q        []float32
	k        []float32
	v        []float32
	hb       []float32
	hb2      []float32
	att      []float32
	logits   []float32
	keyCache [][]float32
	valCache [][]float32

	prefixTokens []int
	prefixKey    [][]float32
	prefixVal    [][]float32
}

// LoadModel loads a GGUF v2/v3 Llama-family model from disk.
func LoadModel(path string) (*Model, error) {
	f, err := ReadGGUFFile(path)
	if err != nil {
		return nil, err
	}
	return LoadModelFromGGUF(f)
}

// LoadModelFromGGUF constructs an inference-ready Model from a parsed GGUFFile.
func LoadModelFromGGUF(f *GGUFFile) (*Model, error) {
	tok, err := LoadTokenizer(f)
	if err != nil {
		return nil, err
	}
	cfg, err := parseModelConfig(f, tok)
	if err != nil {
		return nil, err
	}
	tokEmbd, lmHead, outputNorm, err := loadTopWeights(f, cfg)
	if err != nil {
		return nil, err
	}
	layers, err := loadAllLayerWeights(f, cfg)
	if err != nil {
		return nil, err
	}
	ropeCos, ropeSin := buildRoPETables(cfg.MaxSeqLen, cfg.RopeDim, cfg.RopeFreqBase)
	keyCache, valCache := allocKVCache(cfg.NLayers, cfg.MaxSeqLen, cfg.KVDim)
	qDim := cfg.NHeads * cfg.HeadDim

	return &Model{
		Config:     cfg,
		Tokenizer:  tok,
		tokenEmbd:  tokEmbd,
		lmHead:     lmHead,
		outputNorm: outputNorm,
		layers:     layers,
		ropeCos:    ropeCos,
		ropeSin:    ropeSin,
		workers:    defaultModelWorkers(),
		x:          make([]float32, cfg.Dim),
		xb:         make([]float32, cfg.Dim),
		xb2:        make([]float32, cfg.Dim),
		q:          make([]float32, qDim),
		k:          make([]float32, cfg.KVDim),
		v:          make([]float32, cfg.KVDim),
		hb:         make([]float32, cfg.HiddenDim),
		hb2:        make([]float32, cfg.HiddenDim),
		att:        make([]float32, cfg.MaxSeqLen),
		logits:     make([]float32, cfg.VocabSize),
		keyCache:   keyCache,
		valCache:   valCache,
	}, nil
}

func parseModelConfig(f *GGUFFile, tok *Tokenizer) (ModelConfig, error) {
	arch, ok := f.kvString("general.architecture")
	if !ok || arch != "llama" {
		return ModelConfig{}, fmt.Errorf("gguf: unsupported architecture %q (want \"llama\")", arch)
	}
	dim, err := reqPositiveKVInt(f, "llama.embedding_length")
	if err != nil {
		return ModelConfig{}, err
	}
	hiddenDim, err := reqPositiveKVInt(f, "llama.feed_forward_length")
	if err != nil {
		return ModelConfig{}, err
	}
	nLayers, err := reqPositiveKVInt(f, "llama.block_count")
	if err != nil {
		return ModelConfig{}, err
	}
	nHeads, err := reqPositiveKVInt(f, "llama.attention.head_count")
	if err != nil {
		return ModelConfig{}, err
	}
	nKVHeads := optPositiveKVInt(f, "llama.attention.head_count_kv", nHeads)
	if nHeads%nKVHeads != 0 {
		return ModelConfig{}, fmt.Errorf("gguf: head_count %d not divisible by head_count_kv %d", nHeads, nKVHeads)
	}
	headDim := optPositiveKVInt(f, "llama.attention.key_length", dim/nHeads)
	vocabSize := optPositiveKVInt(f, "llama.vocab_size", len(tok.tokens))
	ctxLen := optPositiveKVInt(f, "llama.context_length", 2048)
	ropeDim := optPositiveKVInt(f, "llama.rope.dimension_count", headDim)
	if ropeDim%2 != 0 || ropeDim > headDim {
		return ModelConfig{}, fmt.Errorf("gguf: llama.rope.dimension_count %d must be even and at most the head size %d", ropeDim, headDim)
	}
	ropeFreqBase := float64(optPositiveKVFloat32(f, "llama.rope.freq_base", 10000.0))
	rmsEps := optPositiveKVFloat32(f, "llama.attention.layer_norm_rms_epsilon", 1e-5)
	name, _ := f.kvString("general.name")

	return ModelConfig{
		Arch:          arch,
		Name:          name,
		Dim:           dim,
		HiddenDim:     hiddenDim,
		NLayers:       nLayers,
		NHeads:        nHeads,
		NKVHeads:      nKVHeads,
		HeadDim:       headDim,
		KVDim:         nKVHeads * headDim,
		VocabSize:     vocabSize,
		ContextLength: ctxLen,
		MaxSeqLen:     min(ctxLen, defaultMaxSeqLen),
		RopeDim:       ropeDim,
		RopeFreqBase:  ropeFreqBase,
		RMSEpsilon:    rmsEps,
	}, nil
}

func reqPositiveKVInt(f *GGUFFile, key string) (int, error) {
	v, ok := f.kvInt(key)
	if !ok || v <= 0 {
		return 0, fmt.Errorf("gguf: missing or invalid %s", key)
	}
	return v, nil
}

func optPositiveKVInt(f *GGUFFile, key string, fallback int) int {
	if v, ok := f.kvInt(key); ok && v > 0 {
		return v
	}
	return fallback
}

func optPositiveKVFloat32(f *GGUFFile, key string, fallback float32) float32 {
	if v, ok := f.kvFloat32(key); ok && v > 0 {
		return v
	}
	return fallback
}

func loadTopWeights(f *GGUFFile, cfg ModelConfig) (q8Matrix, q8Matrix, []float32, error) {
	tokEmbd, err := loadQ8Matrix(f, "token_embd.weight", cfg.VocabSize, cfg.Dim)
	if err != nil {
		return q8Matrix{}, q8Matrix{}, nil, err
	}
	lmHead := tokEmbd
	if _, hasOutput := f.Tensors["output.weight"]; hasOutput {
		lmHead, err = loadQ8Matrix(f, "output.weight", cfg.VocabSize, cfg.Dim)
		if err != nil {
			return q8Matrix{}, q8Matrix{}, nil, err
		}
	}
	outputNorm, err := loadF32Vector(f, "output_norm.weight", cfg.Dim)
	if err != nil {
		return q8Matrix{}, q8Matrix{}, nil, err
	}
	return tokEmbd, lmHead, outputNorm, nil
}

func loadAllLayerWeights(f *GGUFFile, cfg ModelConfig) ([]layerWeights, error) {
	layers := make([]layerWeights, cfg.NLayers)
	for l := 0; l < cfg.NLayers; l++ {
		lw, err := loadLayerWeights(f, l, cfg)
		if err != nil {
			return nil, err
		}
		layers[l] = lw
	}
	return layers, nil
}

func loadLayerWeights(f *GGUFFile, layer int, cfg ModelConfig) (layerWeights, error) {
	prefix := fmt.Sprintf("blk.%d.", layer)
	qDim := cfg.NHeads * cfg.HeadDim
	var lw layerWeights
	var err error
	if lw.attnNorm, err = loadF32Vector(f, prefix+"attn_norm.weight", cfg.Dim); err != nil {
		return lw, err
	}
	if lw.ffnNorm, err = loadF32Vector(f, prefix+"ffn_norm.weight", cfg.Dim); err != nil {
		return lw, err
	}
	if lw.wq, err = loadQ8Matrix(f, prefix+"attn_q.weight", qDim, cfg.Dim); err != nil {
		return lw, err
	}
	if lw.wk, err = loadQ8Matrix(f, prefix+"attn_k.weight", cfg.KVDim, cfg.Dim); err != nil {
		return lw, err
	}
	if lw.wv, err = loadQ8Matrix(f, prefix+"attn_v.weight", cfg.KVDim, cfg.Dim); err != nil {
		return lw, err
	}
	if lw.wo, err = loadQ8Matrix(f, prefix+"attn_output.weight", cfg.Dim, qDim); err != nil {
		return lw, err
	}
	if lw.wGate, err = loadQ8Matrix(f, prefix+"ffn_gate.weight", cfg.HiddenDim, cfg.Dim); err != nil {
		return lw, err
	}
	if lw.wUp, err = loadQ8Matrix(f, prefix+"ffn_up.weight", cfg.HiddenDim, cfg.Dim); err != nil {
		return lw, err
	}
	if lw.wDown, err = loadQ8Matrix(f, prefix+"ffn_down.weight", cfg.Dim, cfg.HiddenDim); err != nil {
		return lw, err
	}
	return lw, nil
}

func buildRoPETables(maxSeq, ropeDim int, freqBase float64) ([]float32, []float32) {
	halfRope := ropeDim / 2
	ropeCos := make([]float32, maxSeq*halfRope)
	ropeSin := make([]float32, maxSeq*halfRope)
	for p := 0; p < maxSeq; p++ {
		for i := 0; i < halfRope; i++ {
			freq := 1.0 / math.Pow(freqBase, float64(2*i)/float64(ropeDim))
			angle := float64(p) * freq
			ropeCos[p*halfRope+i] = float32(math.Cos(angle))
			ropeSin[p*halfRope+i] = float32(math.Sin(angle))
		}
	}
	return ropeCos, ropeSin
}

func allocKVCache(nLayers, maxSeq, kvDim int) ([][]float32, [][]float32) {
	keyCache := make([][]float32, nLayers)
	valCache := make([][]float32, nLayers)
	for l := 0; l < nLayers; l++ {
		keyCache[l] = make([]float32, maxSeq*kvDim)
		valCache[l] = make([]float32, maxSeq*kvDim)
	}
	return keyCache, valCache
}

func defaultModelWorkers() int {
	workers := runtime.GOMAXPROCS(0)
	if workers < 1 {
		return 1
	}
	if workers > 8 {
		return 8
	}
	return workers
}

func loadF32Vector(f *GGUFFile, name string, wantLen int) ([]float32, error) {
	ti, ok := f.Tensors[name]
	if !ok {
		return nil, fmt.Errorf("gguf: missing tensor %q", name)
	}
	if ti.Type != GGMLTypeF32 {
		return nil, fmt.Errorf("gguf: tensor %q has type %d, want F32 (0)", name, ti.Type)
	}
	if len(ti.Data) != wantLen*4 {
		return nil, fmt.Errorf("gguf: tensor %q has %d bytes, want %d", name, len(ti.Data), wantLen*4)
	}
	out := make([]float32, wantLen)
	for i := 0; i < wantLen; i++ {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(ti.Data[i*4 : i*4+4]))
	}
	return out, nil
}

func loadQ8Matrix(f *GGUFFile, name string, wantRows, wantCols int) (q8Matrix, error) {
	ti, ok := f.Tensors[name]
	if !ok {
		return q8Matrix{}, fmt.Errorf("gguf: missing tensor %q", name)
	}
	if len(ti.Dims) < 2 || int(ti.Dims[0]) != wantCols || int(ti.Dims[1]) != wantRows {
		return q8Matrix{}, fmt.Errorf("gguf: tensor %q has dims %v, want [%d %d]", name, ti.Dims, wantCols, wantRows)
	}
	var rowBytes int
	switch ti.Type {
	case GGMLTypeQ8_0:
		rowBytes = (wantCols / q8BlockSize) * q8BlockBytes
	case GGMLTypeQ4_0:
		rowBytes = (wantCols / q4BlockSize) * q4BlockBytes
	default:
		return q8Matrix{}, fmt.Errorf("gguf: tensor %q has type %d, want Q4_0 (2) or Q8_0 (8)", name, ti.Type)
	}
	if len(ti.Data) != wantRows*rowBytes {
		return q8Matrix{}, fmt.Errorf("gguf: tensor %q byte len %d != %d", name, len(ti.Data), wantRows*rowBytes)
	}
	return q8Matrix{
		ttype:    ti.Type,
		rows:     wantRows,
		cols:     wantCols,
		rowBytes: rowBytes,
		data:     ti.Data,
	}, nil
}

// WarmPrefix caches KV states for a constant prompt prefix to skip re-prefilling.
func (m *Model) WarmPrefix(prefixText string) {
	_ = m.WarmPrefixContext(context.Background(), prefixText)
}

// WarmPrefixContext caches KV states for a constant prompt prefix, honoring ctx cancellation.
func (m *Model) WarmPrefixContext(ctx context.Context, prefixText string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	toks := m.Tokenizer.Encode(prefixText)
	if len(toks) == 0 || len(toks) >= m.Config.MaxSeqLen-16 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	for pos, tokID := range toks {
		if err := ctx.Err(); err != nil {
			return err
		}
		m.forward(tokID, pos, false)
	}
	kvDim := m.Config.KVDim
	nBytes := len(toks) * kvDim
	pk := make([][]float32, m.Config.NLayers)
	pv := make([][]float32, m.Config.NLayers)
	for l := 0; l < m.Config.NLayers; l++ {
		pk[l] = make([]float32, nBytes)
		pv[l] = make([]float32, nBytes)
		copy(pk[l], m.keyCache[l][:nBytes])
		copy(pv[l], m.valCache[l][:nBytes])
	}
	m.prefixTokens = toks
	m.prefixKey = pk
	m.prefixVal = pv
	return nil
}

// GenerateResult holds decoded output, token IDs, confidence, and completion stop reason.
type GenerateResult struct {
	Text       string
	TokenIDs   []int
	Confidence float64
	StopReason string
}

// Generate runs greedy decoding on promptText for up to maxNewTokens tokens.
func (m *Model) Generate(ctx context.Context, promptText string, maxNewTokens int) (GenerateResult, error) {
	if err := ctx.Err(); err != nil {
		return GenerateResult{}, err
	}
	if maxNewTokens <= 0 {
		maxNewTokens = 160
	}
	promptIDs := m.Tokenizer.Encode(promptText)
	if len(promptIDs) == 0 {
		return GenerateResult{}, errors.New("gguf: empty encoded prompt")
	}
	if len(promptIDs) >= m.Config.MaxSeqLen {
		return GenerateResult{}, fmt.Errorf("gguf: prompt length %d exceeds max sequence length %d", len(promptIDs), m.Config.MaxSeqLen)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	startPos := m.restorePrefixCache(promptIDs)
	if err := m.prefillPrompt(ctx, promptIDs, startPos); err != nil {
		return GenerateResult{}, err
	}
	genIDs, sumLogProb, stopReason, err := m.decodeGreedy(ctx, len(promptIDs), maxNewTokens)
	if err != nil {
		return GenerateResult{}, err
	}

	conf := 0.0
	if len(genIDs) > 0 {
		conf = math.Round(math.Exp(sumLogProb/float64(len(genIDs)))*10000) / 10000
	}
	return GenerateResult{
		Text:       strings.TrimSpace(m.Tokenizer.Decode(genIDs, true)),
		TokenIDs:   genIDs,
		Confidence: conf,
		StopReason: stopReason,
	}, nil
}

func (m *Model) restorePrefixCache(promptIDs []int) int {
	if len(m.prefixTokens) == 0 || len(promptIDs) <= len(m.prefixTokens) || !intsHasPrefix(promptIDs, m.prefixTokens) {
		return 0
	}
	kvFloats := len(m.prefixTokens) * m.Config.KVDim
	for l := 0; l < m.Config.NLayers; l++ {
		copy(m.keyCache[l][:kvFloats], m.prefixKey[l])
		copy(m.valCache[l][:kvFloats], m.prefixVal[l])
	}
	return len(m.prefixTokens)
}

func (m *Model) prefillPrompt(ctx context.Context, promptIDs []int, startPos int) error {
	for pos := startPos; pos < len(promptIDs); pos++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		m.forward(promptIDs[pos], pos, pos == len(promptIDs)-1)
	}
	return nil
}

func (m *Model) decodeGreedy(ctx context.Context, startPos, maxNewTokens int) ([]int, float64, string, error) {
	var genIDs []int
	sumLogProb := 0.0
	pos := startPos
	stopReason := StopReasonLength
	for step := 0; step < maxNewTokens && pos < m.Config.MaxSeqLen; step++ {
		if err := ctx.Err(); err != nil {
			return nil, 0, "", err
		}
		nextID, logProb := argmaxWithLogProb(m.logits)
		if nextID == m.Tokenizer.EOSID || nextID == m.Tokenizer.EOTID {
			stopReason = StopReasonEOS
			break
		}
		genIDs = append(genIDs, nextID)
		sumLogProb += logProb
		m.forward(nextID, pos, true)
		pos++
	}
	return genIDs, sumLogProb, stopReason, nil
}

func (m *Model) forward(tokID, pos int, computeLogits bool) {
	cfg := m.Config
	dequantRowQ8_0(m.x, m.tokenEmbd, tokID)

	halfRope := cfg.RopeDim / 2
	ropeOff := pos * halfRope
	cosTbl := m.ropeCos[ropeOff : ropeOff+halfRope]
	sinTbl := m.ropeSin[ropeOff : ropeOff+halfRope]
	kvMul := cfg.NHeads / cfg.NKVHeads
	attScale := float32(1.0 / math.Sqrt(float64(cfg.HeadDim)))

	for l := 0; l < cfg.NLayers; l++ {
		m.forwardLayer(l, pos, kvMul, attScale, cosTbl, sinTbl)
	}
	if !computeLogits {
		return
	}
	rmsNorm(m.x, m.x, m.outputNorm, cfg.RMSEpsilon)
	m.matVecQ8(m.logits, m.lmHead, m.x)
}

func (m *Model) forwardLayer(l, pos, kvMul int, attScale float32, cosTbl, sinTbl []float32) {
	cfg := m.Config
	lw := &m.layers[l]

	rmsNorm(m.xb, m.x, lw.attnNorm, cfg.RMSEpsilon)
	m.matVecQ8(m.q, lw.wq, m.xb)
	m.matVecQ8(m.k, lw.wk, m.xb)
	m.matVecQ8(m.v, lw.wv, m.xb)

	applyRoPE(m.q, cfg.NHeads, cfg.HeadDim, cfg.RopeDim, cosTbl, sinTbl)
	applyRoPE(m.k, cfg.NKVHeads, cfg.HeadDim, cfg.RopeDim, cosTbl, sinTbl)

	kvOff := pos * cfg.KVDim
	copy(m.keyCache[l][kvOff:kvOff+cfg.KVDim], m.k)
	copy(m.valCache[l][kvOff:kvOff+cfg.KVDim], m.v)

	kCache := m.keyCache[l]
	vCache := m.valCache[l]
	for h := 0; h < cfg.NHeads; h++ {
		m.attendHead(h, pos, kvMul, attScale, kCache, vCache)
	}

	m.matVecQ8(m.xb2, lw.wo, m.xb)
	addVecInPlace(m.x, m.xb2)
	m.forwardFFN(lw)
}

func (m *Model) attendHead(h, pos, kvMul int, attScale float32, kCache, vCache []float32) {
	cfg := m.Config
	qh := m.q[h*cfg.HeadDim : (h+1)*cfg.HeadDim]
	kvHeadOff := (h / kvMul) * cfg.HeadDim

	maxScore := float32(-math.MaxFloat32)
	for t := 0; t <= pos; t++ {
		kh := kCache[t*cfg.KVDim+kvHeadOff : t*cfg.KVDim+kvHeadOff+cfg.HeadDim]
		score := dotF32(qh, kh) * attScale
		m.att[t] = score
		if score > maxScore {
			maxScore = score
		}
	}

	sumExp := float32(0)
	for t := 0; t <= pos; t++ {
		e := float32(math.Exp(float64(m.att[t] - maxScore)))
		m.att[t] = e
		sumExp += e
	}
	invSum := 1.0 / sumExp

	outH := m.xb[h*cfg.HeadDim : (h+1)*cfg.HeadDim]
	clear(outH)
	for t := 0; t <= pos; t++ {
		w := m.att[t] * invSum
		vh := vCache[t*cfg.KVDim+kvHeadOff : t*cfg.KVDim+kvHeadOff+cfg.HeadDim]
		for i := 0; i < cfg.HeadDim; i++ {
			outH[i] += w * vh[i]
		}
	}
}

func (m *Model) forwardFFN(lw *layerWeights) {
	cfg := m.Config
	rmsNorm(m.xb, m.x, lw.ffnNorm, cfg.RMSEpsilon)
	m.matVecQ8(m.hb, lw.wGate, m.xb)
	m.matVecQ8(m.hb2, lw.wUp, m.xb)
	for i := 0; i < cfg.HiddenDim; i++ {
		v := m.hb[i]
		silu := v / (1.0 + float32(math.Exp(float64(-v))))
		m.hb[i] = silu * m.hb2[i]
	}
	m.matVecQ8(m.xb2, lw.wDown, m.hb)
	addVecInPlace(m.x, m.xb2)
}

func addVecInPlace(dst, src []float32) {
	for i := range dst {
		dst[i] += src[i]
	}
}

func dequantRowQ8_0(dst []float32, mat q8Matrix, row int) {
	if row < 0 || row >= mat.rows {
		for i := range dst {
			dst[i] = 0
		}
		return
	}
	rowData := mat.data[row*mat.rowBytes : (row+1)*mat.rowBytes]
	if mat.ttype == GGMLTypeQ4_0 {
		nBlocks := mat.cols / q4BlockSize
		for b := 0; b < nBlocks; b++ {
			blk := rowData[b*q4BlockBytes : (b+1)*q4BlockBytes]
			scale := f16ToF32Table[uint16(blk[0])|uint16(blk[1])<<8]
			qs := blk[2:18]
			out := dst[b*q4BlockSize : (b+1)*q4BlockSize]
			for j := 0; j < 16; j++ {
				v := qs[j]
				out[j] = scale * float32(int(v&0x0F)-8)
				out[j+16] = scale * float32(int(v>>4)-8)
			}
		}
		return
	}
	nBlocks := mat.cols / q8BlockSize
	for b := 0; b < nBlocks; b++ {
		blk := rowData[b*q8BlockBytes : (b+1)*q8BlockBytes]
		scale := f16ToF32Table[uint16(blk[0])|uint16(blk[1])<<8]
		qs := blk[2:34]
		out := dst[b*q8BlockSize : (b+1)*q8BlockSize]
		for j := 0; j < q8BlockSize; j++ {
			out[j] = scale * float32(int8(qs[j]))
		}
	}
}

func (m *Model) matVecQ8(dst []float32, mat q8Matrix, x []float32) {
	workers := m.workers
	if workers <= 1 || mat.rows < 128 {
		matVecRange(dst, mat, x, 0, mat.rows)
		return
	}
	if workers > mat.rows {
		workers = mat.rows
	}
	chunk := (mat.rows + workers - 1) / workers
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		start := w * chunk
		if start >= mat.rows {
			break
		}
		end := start + chunk
		if end > mat.rows {
			end = mat.rows
		}
		if w == workers-1 || end == mat.rows {
			matVecRange(dst, mat, x, start, end)
			break
		}
		wg.Add(1)
		go func(s, e int) {
			defer wg.Done()
			matVecRange(dst, mat, x, s, e)
		}(start, end)
	}
	wg.Wait()
}

func matVecRange(dst []float32, mat q8Matrix, x []float32, startRow, endRow int) {
	if mat.ttype == GGMLTypeQ4_0 {
		matVecQ4Range(dst, mat, x, startRow, endRow)
		return
	}
	matVecQ8Range(dst, mat, x, startRow, endRow)
}

var q4NibbleLUT = [16]float32{
	-8, -7, -6, -5, -4, -3, -2, -1,
	0, 1, 2, 3, 4, 5, 6, 7,
}

func matVecQ4Range(dst []float32, mat q8Matrix, x []float32, startRow, endRow int) {
	nBlocks := mat.cols / q4BlockSize
	rowBytes := mat.rowBytes
	data := mat.data
	r := startRow
	for ; r+3 < endRow; r += 4 {
		rowOff0 := r * rowBytes
		rowOff1 := rowOff0 + rowBytes
		rowOff2 := rowOff1 + rowBytes
		rowOff3 := rowOff2 + rowBytes
		var acc0, acc1, acc2, acc3 float32
		for b := 0; b < nBlocks; b++ {
			blkOff := b * q4BlockBytes
			off0 := rowOff0 + blkOff
			off1 := rowOff1 + blkOff
			off2 := rowOff2 + blkOff
			off3 := rowOff3 + blkOff
			scale0 := f16ToF32Table[uint16(data[off0])|uint16(data[off0+1])<<8]
			scale1 := f16ToF32Table[uint16(data[off1])|uint16(data[off1+1])<<8]
			scale2 := f16ToF32Table[uint16(data[off2])|uint16(data[off2+1])<<8]
			scale3 := f16ToF32Table[uint16(data[off3])|uint16(data[off3+1])<<8]
			q0 := data[off0+2 : off0+18]
			q1 := data[off1+2 : off1+18]
			q2 := data[off2+2 : off2+18]
			q3 := data[off3+2 : off3+18]
			xs := x[b*q4BlockSize : b*q4BlockSize+32]
			_ = q0[15]
			_ = q1[15]
			_ = q2[15]
			_ = q3[15]
			_ = xs[31]
			var s0, s1, s2, s3 float32
			for j := 0; j < 16; j += 4 {
				xl0, xl1, xl2, xl3 := xs[j], xs[j+1], xs[j+2], xs[j+3]
				xh0, xh1, xh2, xh3 := xs[j+16], xs[j+17], xs[j+18], xs[j+19]

				a0, a1, a2, a3 := q0[j], q0[j+1], q0[j+2], q0[j+3]
				s0 += q4NibbleLUT[a0&0x0F]*xl0 + q4NibbleLUT[a0>>4]*xh0 +
					q4NibbleLUT[a1&0x0F]*xl1 + q4NibbleLUT[a1>>4]*xh1 +
					q4NibbleLUT[a2&0x0F]*xl2 + q4NibbleLUT[a2>>4]*xh2 +
					q4NibbleLUT[a3&0x0F]*xl3 + q4NibbleLUT[a3>>4]*xh3

				b0, b1, b2, b3 := q1[j], q1[j+1], q1[j+2], q1[j+3]
				s1 += q4NibbleLUT[b0&0x0F]*xl0 + q4NibbleLUT[b0>>4]*xh0 +
					q4NibbleLUT[b1&0x0F]*xl1 + q4NibbleLUT[b1>>4]*xh1 +
					q4NibbleLUT[b2&0x0F]*xl2 + q4NibbleLUT[b2>>4]*xh2 +
					q4NibbleLUT[b3&0x0F]*xl3 + q4NibbleLUT[b3>>4]*xh3

				c0, c1, c2, c3 := q2[j], q2[j+1], q2[j+2], q2[j+3]
				s2 += q4NibbleLUT[c0&0x0F]*xl0 + q4NibbleLUT[c0>>4]*xh0 +
					q4NibbleLUT[c1&0x0F]*xl1 + q4NibbleLUT[c1>>4]*xh1 +
					q4NibbleLUT[c2&0x0F]*xl2 + q4NibbleLUT[c2>>4]*xh2 +
					q4NibbleLUT[c3&0x0F]*xl3 + q4NibbleLUT[c3>>4]*xh3

				d0, d1, d2, d3 := q3[j], q3[j+1], q3[j+2], q3[j+3]
				s3 += q4NibbleLUT[d0&0x0F]*xl0 + q4NibbleLUT[d0>>4]*xh0 +
					q4NibbleLUT[d1&0x0F]*xl1 + q4NibbleLUT[d1>>4]*xh1 +
					q4NibbleLUT[d2&0x0F]*xl2 + q4NibbleLUT[d2>>4]*xh2 +
					q4NibbleLUT[d3&0x0F]*xl3 + q4NibbleLUT[d3>>4]*xh3
			}
			acc0 += scale0 * s0
			acc1 += scale1 * s1
			acc2 += scale2 * s2
			acc3 += scale3 * s3
		}
		dst[r] = acc0
		dst[r+1] = acc1
		dst[r+2] = acc2
		dst[r+3] = acc3
	}
	for ; r < endRow; r++ {
		rowOff := r * rowBytes
		var acc float32
		for b := 0; b < nBlocks; b++ {
			off := rowOff + b*q4BlockBytes
			scale := f16ToF32Table[uint16(data[off])|uint16(data[off+1])<<8]
			qs := data[off+2 : off+18]
			xs := x[b*q4BlockSize : b*q4BlockSize+32]
			_ = qs[15]
			_ = xs[31]
			var lo, hi float32
			for j := 0; j < 16; j++ {
				v := qs[j]
				lo += q4NibbleLUT[v&0x0F] * xs[j]
				hi += q4NibbleLUT[v>>4] * xs[j+16]
			}
			acc += scale * (lo + hi)
		}
		dst[r] = acc
	}
}

func matVecQ8Range(dst []float32, mat q8Matrix, x []float32, startRow, endRow int) {
	nBlocks := mat.cols / q8BlockSize
	rowBytes := mat.rowBytes
	data := mat.data
	r := startRow
	for ; r+1 < endRow; r += 2 {
		rowOff0 := r * rowBytes
		rowOff1 := rowOff0 + rowBytes
		var acc0, acc1 float32
		for b := 0; b < nBlocks; b++ {
			blkOff := b * q8BlockBytes
			off0 := rowOff0 + blkOff
			off1 := rowOff1 + blkOff
			scale0 := f16ToF32Table[uint16(data[off0])|uint16(data[off0+1])<<8]
			scale1 := f16ToF32Table[uint16(data[off1])|uint16(data[off1+1])<<8]
			q0 := data[off0+2 : off0+34]
			q1 := data[off1+2 : off1+34]
			xs := x[b*q8BlockSize : b*q8BlockSize+32]
			_ = q0[31]
			_ = q1[31]
			_ = xs[31]
			var a0, a1, b0, b1 float32
			for j := 0; j < 32; j += 4 {
				x0, x1, x2, x3 := xs[j], xs[j+1], xs[j+2], xs[j+3]
				a0 += float32(int8(q0[j]))*x0 + float32(int8(q0[j+1]))*x1
				b0 += float32(int8(q0[j+2]))*x2 + float32(int8(q0[j+3]))*x3
				a1 += float32(int8(q1[j]))*x0 + float32(int8(q1[j+1]))*x1
				b1 += float32(int8(q1[j+2]))*x2 + float32(int8(q1[j+3]))*x3
			}
			acc0 += scale0 * (a0 + b0)
			acc1 += scale1 * (a1 + b1)
		}
		dst[r] = acc0
		dst[r+1] = acc1
	}
	for ; r < endRow; r++ {
		rowOff := r * rowBytes
		var acc float32
		for b := 0; b < nBlocks; b++ {
			off := rowOff + b*q8BlockBytes
			scale := f16ToF32Table[uint16(data[off])|uint16(data[off+1])<<8]
			qs := data[off+2 : off+34]
			xs := x[b*q8BlockSize : b*q8BlockSize+32]
			_ = qs[31]
			_ = xs[31]
			var a, c float32
			for j := 0; j < 32; j += 4 {
				a += float32(int8(qs[j]))*xs[j] + float32(int8(qs[j+1]))*xs[j+1]
				c += float32(int8(qs[j+2]))*xs[j+2] + float32(int8(qs[j+3]))*xs[j+3]
			}
			acc += scale * (a + c)
		}
		dst[r] = acc
	}
}

func rmsNorm(dst, x, weight []float32, eps float32) {
	var ss float64
	for _, v := range x {
		ss += float64(v) * float64(v)
	}
	inv := float32(1.0 / math.Sqrt(ss/float64(len(x))+float64(eps)))
	for i := range x {
		dst[i] = x[i] * inv * weight[i]
	}
}

func applyRoPE(vec []float32, nHeads, headDim, ropeDim int, cosTbl, sinTbl []float32) {
	half := ropeDim / 2
	for h := 0; h < nHeads; h++ {
		base := h * headDim
		for i := 0; i < half; i++ {
			idx := base + 2*i
			x0, x1 := vec[idx], vec[idx+1]
			c, s := cosTbl[i], sinTbl[i]
			vec[idx] = x0*c - x1*s
			vec[idx+1] = x0*s + x1*c
		}
	}
}

func dotF32(a, b []float32) float32 {
	var sum float32
	for i := 0; i < len(a); i++ {
		sum += a[i] * b[i]
	}
	return sum
}

func argmaxWithLogProb(logits []float32) (int, float64) {
	bestID := 0
	maxVal := logits[0]
	for i := 1; i < len(logits); i++ {
		if logits[i] > maxVal {
			maxVal = logits[i]
			bestID = i
		}
	}
	sumExp := 0.0
	maxF64 := float64(maxVal)
	for _, v := range logits {
		sumExp += math.Exp(float64(v) - maxF64)
	}
	logProb := -math.Log(sumExp)
	return bestID, logProb
}

func intsHasPrefix(s, prefix []int) bool {
	if len(s) < len(prefix) {
		return false
	}
	for i := range prefix {
		if s[i] != prefix[i] {
			return false
		}
	}
	return true
}
