package auditgguf

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
)

const (
	// DefaultQ4Filename is the compact hybrid Q4_0 layers + Q8_0 embeddings GGUF artifact (~219 MB).
	DefaultQ4Filename = "gofastr-audit-s1-q4_0.gguf"
	// DefaultQ8Filename is the full Q8_0 GGUF artifact (~369 MB).
	DefaultQ8Filename = "gofastr-audit-s1-q8_0.gguf"
	// EnvModelPath overrides automatic model discovery. Set to "off" or "none" to disable GGUF.
	EnvModelPath = "GOFASTR_AUDIT_MODEL"
)

// DefaultModelFilenames lists model filenames searched in precedence order.
var DefaultModelFilenames = []string{
	DefaultQ4Filename,
	DefaultQ8Filename,
}

// ReleaseModelSpec describes an installable checksummed GGUF model artifact.
type ReleaseModelSpec struct {
	Name        string
	Filename    string
	URL         string
	SHA256      string
	Description string
}

// DefaultReleaseModel holds the coordinates for `gofastr audit model install`.
// Callers may also pass --url and --sha256 (or --file) to install a locally trained
// or self-hosted model artifact.
var DefaultReleaseModel = ReleaseModelSpec{
	Name:        "smollm2-360m-gofastr-audit-s1-q4_0",
	Filename:    DefaultQ4Filename,
	URL:         "https://github.com/DonaldMurillo/gofastr/releases/download/audit-s1-v1/gofastr-audit-s1-q4_0.gguf",
	SHA256:      "",
	Description: "SmolLM2-360M-Instruct fine-tuned on audit-prompt-v1 -> audit-output-v1 (hybrid Q4_0/Q8_0 GGUF)",
}

// Auditor wraps a loaded pure-Go GGUF model and implements uiaudit.NeuralAuditor.
type Auditor struct {
	model        *Model
	name         string
	systemPrompt string
	maxNewTokens int
}

// LazyAuditor defers GGUF weight loading and system-prompt KV prefix warmup via
// sync.Once until AuditLayout is actually invoked (0 ms startup and 0 MB model RAM
// whenever Tier 0 geometry invariants settle the page deterministically).
type LazyAuditor struct {
	path string
	name string
	once sync.Once
	aud  *Auditor
	err  error
}

// NewLazyAuditor creates a deferred GGUF auditor for path.
func NewLazyAuditor(path string) *LazyAuditor {
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if base == "" {
		base = "gguf"
	}
	return &LazyAuditor{
		path: path,
		name: "gguf:" + base,
	}
}

// Name returns the model identifier without loading weights.
func (l *LazyAuditor) Name() string { return l.name }

// Loaded reports whether weights have been loaded into RAM.
func (l *LazyAuditor) Loaded() bool { return l.aud != nil }

// AuditLayout implements uiaudit.NeuralAuditor with deferred loading and KV warmup.
func (l *LazyAuditor) AuditLayout(ctx context.Context, prompt string, snap *uiaudit.PageSnapshot) (uiaudit.NeuralAuditResult, error) {
	l.once.Do(func() {
		l.aud, l.err = OpenAuditor(l.path)
	})
	if l.err != nil {
		return uiaudit.NeuralAuditResult{}, l.err
	}
	return l.aud.AuditLayout(ctx, prompt, snap)
}

// OpenAuditor loads a Q4_0/Q8_0/F32 GGUF model and pre-warms the constant ChatML
// system prompt into the KV cache so per-page audits skip system-prompt prefill.
func OpenAuditor(path string) (*Auditor, error) {
	m, err := LoadModel(path)
	if err != nil {
		return nil, err
	}
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	aud := &Auditor{
		model:        m,
		name:         "gguf:" + base,
		systemPrompt: uiaudit.SystemPrompt,
		maxNewTokens: 128,
	}
	m.WarmPrefix(aud.systemPrefix())
	return aud, nil
}

// Model returns the underlying inference Model for diagnostics and tests.
func (a *Auditor) Model() *Model { return a.model }

func (a *Auditor) systemPrefix() string {
	return "<|im_start|>system\n" + a.systemPrompt + "<|im_end|>\n<|im_start|>user\n"
}

// FormatChatML wraps an audit-prompt-v1 snapshot in SmolLM2's ChatML chat template.
func (a *Auditor) FormatChatML(userPrompt string) string {
	return a.systemPrefix() + userPrompt + "<|im_end|>\n<|im_start|>assistant\n"
}

// AuditLayout runs local CPU inference and returns the raw audit-output-v1 response.
func (a *Auditor) AuditLayout(ctx context.Context, prompt string, _ *uiaudit.PageSnapshot) (uiaudit.NeuralAuditResult, error) {
	t0 := time.Now()
	res, err := a.model.Generate(ctx, a.FormatChatML(prompt), a.maxNewTokens)
	if err != nil {
		return uiaudit.NeuralAuditResult{}, err
	}
	return uiaudit.NeuralAuditResult{
		RawText:    strings.TrimSpace(res.Text),
		Confidence: res.Confidence,
		ModelName:  a.name,
		LatencyMs:  time.Since(t0).Milliseconds(),
	}, nil
}

// ModelCacheDir returns the default per-user cache directory for GoFastr audit models.
func ModelCacheDir() (string, error) {
	if base, err := os.UserCacheDir(); err == nil && base != "" {
		return filepath.Join(base, "gofastr", "models"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".cache", "gofastr", "models"), nil
}

// DefaultModelPath returns the preferred Q4_0 GGUF path in the cache directory.
func DefaultModelPath() (string, error) {
	dir, err := ModelCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, DefaultQ4Filename), nil
}

// ResolveModelPath finds a usable local GGUF model path using:
//  1. explicit flag value (or "off"/"none" to disable)
//  2. GOFASTR_AUDIT_MODEL env var
//  3. cached models under ~/.cache/gofastr/models/
func ResolveModelPath(flagVal string) string {
	v := strings.TrimSpace(flagVal)
	if v == "" {
		v = strings.TrimSpace(os.Getenv(EnvModelPath))
	}
	switch strings.ToLower(v) {
	case "", "auto", "off", "none", "false", "0":
		return ""
	case "gguf", "local":
		dir, err := ModelCacheDir()
		if err != nil {
			return ""
		}
		for _, fname := range DefaultModelFilenames {
			p := filepath.Join(dir, fname)
			if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Size() > 0 {
				return p
			}
		}
		return ""
	default:
		if st, err := os.Stat(v); err == nil && !st.IsDir() && st.Size() > 0 {
			return v
		}
		return ""
	}
}

// FileSHA256 computes the lowercase hex SHA-256 digest of path.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// InstallFromFile copies a locally built GGUF artifact into the model cache with
// optional SHA-256 verification and atomic rename.
func InstallFromFile(srcPath, destPath, wantSHA256 string) (string, error) {
	if destPath == "" {
		var err error
		destPath, err = DefaultModelPath()
		if err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return "", err
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer in.Close()

	tmp := destPath + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(out, h), in)
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		return "", errors.Join(copyErr, closeErr)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if wantSHA256 != "" && !strings.EqualFold(got, strings.TrimSpace(wantSHA256)) {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("sha256 mismatch: got %s, want %s", got, wantSHA256)
	}
	if err := os.Rename(tmp, destPath); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return got, nil
}

// InstallFromURL downloads a GGUF artifact from urlStr into destPath with optional SHA-256 check.
func InstallFromURL(ctx context.Context, urlStr, destPath, wantSHA256 string) (string, error) {
	if destPath == "" {
		var err error
		destPath, err = DefaultModelPath()
		if err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download model %s: HTTP %d", urlStr, resp.StatusCode)
	}
	tmp := destPath + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(out, h), resp.Body)
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		return "", errors.Join(copyErr, closeErr)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if wantSHA256 != "" && !strings.EqualFold(got, strings.TrimSpace(wantSHA256)) {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("sha256 mismatch: got %s, want %s", got, wantSHA256)
	}
	if err := os.Rename(tmp, destPath); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return got, nil
}

// VerifyGGUF checks that path is a readable GGUF v2/v3 file with valid metadata and
// returns its SHA-256 digest and model config summary.
func VerifyGGUF(path, wantSHA256 string) (string, *ModelConfig, error) {
	digest, err := FileSHA256(path)
	if err != nil {
		return "", nil, err
	}
	if wantSHA256 != "" && !strings.EqualFold(digest, strings.TrimSpace(wantSHA256)) {
		return digest, nil, fmt.Errorf("sha256 mismatch: got %s, want %s", digest, wantSHA256)
	}
	m, err := LoadModel(path)
	if err != nil {
		return digest, nil, err
	}
	cfg := m.Config
	return digest, &cfg, nil
}
