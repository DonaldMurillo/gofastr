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
	DefaultQ4Filename = "gofastr-audit-s1-q4_0.gguf"
	DefaultQ8Filename = "gofastr-audit-s1-q8_0.gguf"
	EnvModelPath      = "GOFASTR_AUDIT_MODEL"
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

// DefaultReleaseModel holds the default coordinates for `gofastr audit model install`.
var DefaultReleaseModel = ReleaseModelSpec{
	Name:        "smollm2-360m-gofastr-audit-s1-v2",
	Filename:    DefaultQ4Filename,
	URL:         "https://github.com/DonaldMurillo/gofastr/releases/download/audit-s1-v1/gofastr-audit-s1-q4_0.gguf",
	SHA256:      "748f521ad8c8132f7a14561ba21ddc6feff1e7c7fe18d3e97cda4a5d40bc8a90",
	Description: "SmolLM2-360M-Instruct fine-tuned on audit-prompt-v1 -> audit-output-v1 (hybrid Q4_0/Q8_0 GGUF, 218.5 MB)",
}

// Auditor wraps a loaded pure-Go GGUF model and implements uiaudit.NeuralAuditor.
type Auditor struct {
	model        *Model
	name         string
	systemPrompt string
	maxNewTokens int
}

type lazyLoader[T any] struct {
	mu  sync.Mutex
	val *T
	err error
}

func (l *lazyLoader[T]) loaded() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.val != nil
}

func (l *lazyLoader[T]) get(ctx context.Context, open func(context.Context) (*T, error)) (*T, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.val != nil || l.err != nil {
		return l.val, l.err
	}
	v, err := open(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		l.err = err
		return nil, err
	}
	l.val = v
	return v, nil
}

func loadAndWarmModel(ctx context.Context, path, systemPrompt string) (*Model, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	m, err := LoadModel(path)
	if err != nil {
		return nil, "", err
	}
	prefix := "<|im_start|>system\n" + systemPrompt + "<|im_end|>\n<|im_start|>user\n"
	if err := m.WarmPrefixContext(ctx, prefix); err != nil {
		return nil, "", err
	}
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	return m, "gguf:" + base, nil
}

// LazyAuditor defers GGUF weight loading and KV prefix warmup until AuditLayout is called.
type LazyAuditor struct {
	path   string
	name   string
	loader lazyLoader[Auditor]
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
func (l *LazyAuditor) Loaded() bool { return l.loader.loaded() }

// AuditLayout implements uiaudit.NeuralAuditor with deferred loading and KV warmup.
func (l *LazyAuditor) AuditLayout(ctx context.Context, prompt string, snap *uiaudit.PageSnapshot) (uiaudit.NeuralAuditResult, error) {
	aud, err := l.loader.get(ctx, func(c context.Context) (*Auditor, error) {
		return OpenAuditorContext(c, l.path)
	})
	if err != nil {
		return uiaudit.NeuralAuditResult{}, err
	}
	return aud.AuditLayout(ctx, prompt, snap)
}

// OpenAuditor loads a GGUF model and pre-warms the ChatML system prompt into the KV cache.
func OpenAuditor(path string) (*Auditor, error) {
	return OpenAuditorContext(context.Background(), path)
}

// OpenAuditorContext loads a GGUF model and pre-warms the ChatML system prompt, honoring ctx cancellation.
func OpenAuditorContext(ctx context.Context, path string) (*Auditor, error) {
	m, name, err := loadAndWarmModel(ctx, path, uiaudit.SystemPrompt)
	if err != nil {
		return nil, err
	}
	return &Auditor{
		model:        m,
		name:         name,
		systemPrompt: uiaudit.SystemPrompt,
		maxNewTokens: 128,
	}, nil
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
	raw, conf, latencyMs, err := generateComplete(ctx, a.model, a.FormatChatML(prompt), a.maxNewTokens)
	if err != nil {
		return uiaudit.NeuralAuditResult{}, err
	}
	return uiaudit.NeuralAuditResult{
		RawText:    raw,
		Confidence: conf,
		ModelName:  a.name,
		LatencyMs:  latencyMs,
	}, nil
}

func generateComplete(ctx context.Context, m *Model, formatted string, maxNewTokens int) (string, float64, int64, error) {
	t0 := time.Now()
	res, err := m.Generate(ctx, formatted, maxNewTokens)
	if err != nil {
		return "", 0, 0, err
	}
	if res.StopReason != StopReasonEOS {
		return "", 0, 0, fmt.Errorf("%w (%s)", ErrIncompleteGeneration, res.StopReason)
	}
	return strings.TrimSpace(res.Text), res.Confidence, time.Since(t0).Milliseconds(), nil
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

// ResolveModelPath finds a usable local UI-audit GGUF model path from flag, env, or cache.
func ResolveModelPath(flagVal string) string {
	return resolveModelPath(flagVal, EnvModelPath, DefaultModelFilenames)
}

func resolveModelPath(explicit, envVar string, filenames []string) string {
	v := strings.TrimSpace(explicit)
	if v == "" || strings.EqualFold(v, "auto") {
		v = strings.TrimSpace(os.Getenv(envVar))
	}
	switch strings.ToLower(v) {
	case "off", "none", "false", "0":
		return ""
	case "", "auto", "gguf", "local":
		return findCachedModel(filenames)
	default:
		if st, err := os.Stat(v); err == nil && !st.IsDir() && st.Size() > 0 {
			return v
		}
		return ""
	}
}

func findCachedModel(filenames []string) string {
	dir, err := ModelCacheDir()
	if err != nil {
		return ""
	}
	for _, fname := range filenames {
		p := filepath.Join(dir, fname)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Size() > 0 {
			return p
		}
	}
	return ""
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

// InstallFromFile copies a local GGUF artifact into destPath with optional SHA-256 verification.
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
	client := &http.Client{Timeout: 10 * time.Minute}
	resp, err := client.Do(req)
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

// VerifyGGUF checks that path is a readable GGUF v2/v3 file and returns its digest and config.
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
