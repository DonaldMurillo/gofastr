package uiaudit

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// VisionEmbedder produces a dense frozen visual embedding vector for a viewport PNG.
type VisionEmbedder interface {
	EmbedImage(ctx context.Context, pngBytes []byte) ([]float64, error)
}

// VisionConfig configures an optional Tier 1b vision embedding server.
type VisionConfig struct {
	Endpoint string
	Model    string
	APIKey   string
	Timeout  time.Duration
	Client   *http.Client
}

// Enabled reports whether a vision embedding endpoint is configured.
func (c VisionConfig) Enabled() bool {
	return strings.TrimSpace(c.Endpoint) != ""
}

// ResolveVisionConfig merges explicit CLI flags with GOFASTR_AUDIT_VISION_* env vars.
func ResolveVisionConfig(endpoint, model string) VisionConfig {
	if endpoint == "" {
		endpoint = os.Getenv("GOFASTR_AUDIT_VISION_URL")
	}
	if model == "" {
		model = os.Getenv("GOFASTR_AUDIT_VISION_MODEL")
	}
	if model == "" {
		model = "siglip-base"
	}
	return VisionConfig{
		Endpoint: strings.TrimSpace(endpoint),
		Model:    strings.TrimSpace(model),
		APIKey:   strings.TrimSpace(os.Getenv("GOFASTR_AUDIT_VISION_API_KEY")),
		Timeout:  15 * time.Second,
	}
}

func noRedirectHTTPClient(base *http.Client, timeout time.Duration) *http.Client {
	cp := http.Client{Timeout: timeout}
	if base != nil {
		cp = *base
	}
	cp.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &cp
}

func validateRemoteHTTPSEndpoint(rawURL string, requireLoopbackForHTTP bool) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid endpoint URL %q", rawURL)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(u.Hostname()) || !requireLoopbackForHTTP {
			return nil
		}
		return fmt.Errorf("refusing plaintext http endpoint %q: remote endpoints require https", rawURL)
	default:
		return fmt.Errorf("unsupported endpoint scheme %q (want https or loopback http)", u.Scheme)
	}
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// HTTPVisionEmbedder calls an HTTP vision embedding endpoint.
type HTTPVisionEmbedder struct {
	cfg VisionConfig
}

// NewHTTPVisionEmbedder constructs a VisionEmbedder over HTTP.
func NewHTTPVisionEmbedder(cfg VisionConfig) *HTTPVisionEmbedder {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 15 * time.Second
	}
	cfg.Client = noRedirectHTTPClient(cfg.Client, cfg.Timeout)
	return &HTTPVisionEmbedder{cfg: cfg}
}

// EmbedImage posts a PNG screenshot as base64 and extracts the returned embedding vector.
func (e *HTTPVisionEmbedder) EmbedImage(ctx context.Context, pngBytes []byte) ([]float64, error) {
	if !e.cfg.Enabled() {
		return nil, errors.New("vision embedder not configured")
	}
	if err := validateRemoteHTTPSEndpoint(e.cfg.Endpoint, true); err != nil {
		return nil, err
	}
	if len(pngBytes) == 0 {
		return nil, errors.New("empty screenshot png")
	}
	b64 := base64.StdEncoding.EncodeToString(pngBytes)
	payload := map[string]any{
		"model":        e.cfg.Model,
		"image_base64": b64,
		"input":        "data:image/png;base64," + b64,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if e.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.cfg.APIKey)
	}
	resp, err := e.cfg.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("vision embedder status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed struct {
		Embedding []float64 `json:"embedding"`
		Data      []struct {
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("decode vision embedding: %w", err)
	}
	if len(parsed.Embedding) > 0 {
		return parsed.Embedding, nil
	}
	if len(parsed.Data) > 0 && len(parsed.Data[0].Embedding) > 0 {
		return parsed.Data[0].Embedding, nil
	}
	return nil, errors.New("vision embedder returned empty embedding vector")
}

// VisionLinearProbe is a Tier 1b L2 Bradley-Terry linear head over frozen vision embeddings.
type VisionLinearProbe struct {
	Version     string               `json:"version"`
	Weights     []float64            `json:"weights"`
	Bias        float64              `json:"bias"`
	SchemeMeans map[string][]float64 `json:"scheme_means,omitempty"`
}

// Score computes a 0..100 preference score from a frozen vision embedding.
func (p *VisionLinearProbe) Score(emb []float64, scheme string) (float64, error) {
	if p == nil || len(p.Weights) == 0 {
		return 0, errors.New("vision linear probe has no weights")
	}
	if len(emb) != len(p.Weights) {
		return 0, fmt.Errorf("vision embedding dim mismatch: got %d, want %d", len(emb), len(p.Weights))
	}
	mean := p.SchemeMeans[strings.ToLower(strings.TrimSpace(scheme))]
	centered := centerAndNormalizeVec(emb, mean)
	z := p.Bias + dot(p.Weights, centered)
	return math.Round(sigmoid(z)*1000) / 10, nil
}

// ResolveVisionHeadPath resolves the VisionLinearProbe JSON path from flag or env.
func ResolveVisionHeadPath(flagVal string) string {
	v := strings.TrimSpace(flagVal)
	if v == "" {
		v = strings.TrimSpace(os.Getenv("GOFASTR_AUDIT_VISION_HEAD"))
	}
	return v
}

// LoadVisionLinearProbe reads and validates a VisionLinearProbe JSON weights file.
func LoadVisionLinearProbe(path string) (*VisionLinearProbe, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read vision head %s: %w", path, err)
	}
	var p VisionLinearProbe
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("parse vision head %s: %w", path, err)
	}
	if len(p.Weights) == 0 {
		return nil, fmt.Errorf("vision head %s has empty weights", path)
	}
	return &p, nil
}

// VisionPair is one labeled pairwise embedding sample (Better > Worse).
type VisionPair struct {
	Scheme string
	Better []float64
	Worse  []float64
}

// TrainVisionLinearProbe fits a scheme-centered L2 Bradley-Terry head over frozen embeddings.
func TrainVisionLinearProbe(pairs []VisionPair, lambda float64) (*VisionLinearProbe, error) {
	if len(pairs) < 2 {
		return nil, fmt.Errorf("need at least 2 vision pairs (got %d)", len(pairs))
	}
	d := len(pairs[0].Better)
	if d == 0 {
		return nil, errors.New("empty vision embedding")
	}
	if lambda <= 0 {
		lambda = 1.0
	}

	schemeMeans, err := computeVisionSchemeMeans(pairs, d)
	if err != nil {
		return nil, err
	}
	diffs, idxs := buildVisionPairDiffs(pairs, schemeMeans, d)
	w := fitBTLogistic(diffs, idxs, d, lambda, 0.25, 300, nil, 0)
	return &VisionLinearProbe{
		Version:     "vision-bt-v1",
		Weights:     roundSlice4(w),
		Bias:        0.5,
		SchemeMeans: schemeMeans,
	}, nil
}

func normalizeVisionScheme(s string) string {
	sc := strings.ToLower(strings.TrimSpace(s))
	if sc == "" {
		return "light"
	}
	return sc
}

func computeVisionSchemeMeans(pairs []VisionPair, dim int) (map[string][]float64, error) {
	sums := map[string][]float64{}
	counts := map[string]int{}
	for _, p := range pairs {
		if len(p.Better) != dim || len(p.Worse) != dim {
			return nil, fmt.Errorf("inconsistent embedding dim")
		}
		sc := normalizeVisionScheme(p.Scheme)
		acc := sums[sc]
		if acc == nil {
			acc = make([]float64, dim)
			sums[sc] = acc
		}
		for j := 0; j < dim; j++ {
			acc[j] += p.Better[j] + p.Worse[j]
		}
		counts[sc] += 2
	}
	means := make(map[string][]float64, len(sums))
	for sc, s := range sums {
		means[sc] = scaleSlice(s, 1.0/float64(counts[sc]))
	}
	return means, nil
}

func scaleSlice(v []float64, factor float64) []float64 {
	out := make([]float64, len(v))
	for i, x := range v {
		out[i] = x * factor
	}
	return out
}

func centerAndNormalizeVec(v, mean []float64) []float64 {
	out := make([]float64, len(v))
	hasMean := len(mean) == len(v)
	sq := 0.0
	for i, x := range v {
		if hasMean {
			x -= mean[i]
		}
		out[i] = x
		sq += x * x
	}
	if n := math.Sqrt(sq); n > 1e-8 {
		for i := range out {
			out[i] /= n
		}
	}
	return out
}

func buildVisionPairDiffs(pairs []VisionPair, schemeMeans map[string][]float64, dim int) ([][]float64, []int) {
	diffs := make([][]float64, len(pairs))
	idxs := make([]int, len(pairs))
	for i, p := range pairs {
		mean := schemeMeans[normalizeVisionScheme(p.Scheme)]
		a := centerAndNormalizeVec(p.Better, mean)
		b := centerAndNormalizeVec(p.Worse, mean)
		diff := make([]float64, dim)
		for j := 0; j < dim; j++ {
			diff[j] = a[j] - b[j]
		}
		diffs[i] = diff
		idxs[i] = i
	}
	return diffs, idxs
}

// FuseTasteAndVision fuses Tier 1a stats and Tier 1b vision scores, escalating on >=22pt gaps.
func FuseTasteAndVision(assessment *TasteAssessment, visionScore float64) {
	if assessment == nil {
		return
	}
	vs := math.Round(visionScore*10) / 10
	assessment.VisionScore = &vs
	gap := math.Abs(assessment.Score - vs)
	if gap >= 22.0 {
		assessment.Escalate = true
		assessment.EscalateWhy = fmt.Sprintf("Tier 1a stats (%.1f) vs Tier 1b vision probe (%.1f) disagree by %.1f pts", assessment.Score, vs, gap)
		assessment.Confidence = math.Min(assessment.Confidence, 0.55)
		return
	}
	blended := 0.65*assessment.Score + 0.35*vs
	assessment.Score = math.Round(blended*10) / 10
}
