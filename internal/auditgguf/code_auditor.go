package auditgguf

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/codeaudit"
)

const (
	// DefaultCodeQ4Filename is the hybrid Q4_0/Q8_0 GGUF artifact for `gofastr audit code` (~219 MB).
	DefaultCodeQ4Filename = "gofastr-code-audit-s1-q4_0.gguf"
	// DefaultCodeQ8Filename is the full Q8_0 GGUF artifact for `gofastr audit code` (~369 MB).
	DefaultCodeQ8Filename = "gofastr-code-audit-s1-q8_0.gguf"
	// EnvCodeModelPath overrides automatic code-audit GGUF discovery. Set to "off" or "none" to disable.
	EnvCodeModelPath = "GOFASTR_CODE_AUDIT_MODEL"
)

// DefaultCodeModelFilenames lists code-audit GGUF filenames searched in precedence order.
var DefaultCodeModelFilenames = []string{
	DefaultCodeQ4Filename,
	DefaultCodeQ8Filename,
}

// DefaultCodeReleaseModel holds coordinates for `gofastr audit model install --code`.
var DefaultCodeReleaseModel = ReleaseModelSpec{
	Name:        "smollm2-360m-gofastr-code-audit-s1-lora-v1",
	Filename:    DefaultCodeQ4Filename,
	URL:         "https://github.com/DonaldMurillo/gofastr/releases/download/audit-s1-v1/gofastr-code-audit-s1-q4_0.gguf",
	SHA256:      "33f1954288292661f4902c1cc05fbe3ea067f08777965f0401ce3ce5b30fb09d",
	Description: "SmolLM2-360M-Instruct LoRA fine-tuned on code-audit-prompt-v1 -> code-audit-output-v1 (hybrid Q4_0/Q8_0 GGUF)",
}

// CodeAuditor wraps a loaded pure-Go GGUF model and implements codeaudit.NeuralCodeAuditor.
type CodeAuditor struct {
	model        *Model
	name         string
	systemPrompt string
	maxNewTokens int
}

// LazyCodeAuditor defers GGUF weight loading and ChatML system-prompt KV prefix warmup via
// sync.Once until AuditCode is actually invoked (0 ms startup and 0 MB RAM on clean apps).
type LazyCodeAuditor struct {
	path string
	name string
	once sync.Once
	aud  *CodeAuditor
	err  error
}

// NewLazyCodeAuditor creates a deferred pure-Go GGUF code auditor for path.
func NewLazyCodeAuditor(path string) *LazyCodeAuditor {
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if base == "" {
		base = "code-gguf"
	}
	return &LazyCodeAuditor{
		path: path,
		name: "gguf:" + base,
	}
}

// Name returns the model identifier without loading weights.
func (l *LazyCodeAuditor) Name() string { return l.name }

// Loaded reports whether model weights have been loaded into RAM.
func (l *LazyCodeAuditor) Loaded() bool { return l.aud != nil }

// AuditCode implements codeaudit.NeuralCodeAuditor with lazy weight loading and KV prefix warmup.
func (l *LazyCodeAuditor) AuditCode(ctx context.Context, prompt string) (codeaudit.NeuralCodeResult, error) {
	l.once.Do(func() {
		l.aud, l.err = OpenCodeAuditor(l.path)
	})
	if l.err != nil {
		return codeaudit.NeuralCodeResult{}, l.err
	}
	return l.aud.AuditCode(ctx, prompt)
}

// OpenCodeAuditor loads a Q4_0/Q8_0/F32 GGUF model and pre-warms the constant code-audit
// ChatML system prompt into the KV cache.
func OpenCodeAuditor(path string) (*CodeAuditor, error) {
	m, err := LoadModel(path)
	if err != nil {
		return nil, err
	}
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	aud := &CodeAuditor{
		model:        m,
		name:         "gguf:" + base,
		systemPrompt: codeaudit.CodeSystemPrompt,
		maxNewTokens: 128,
	}
	m.WarmPrefix(aud.systemPrefix())
	return aud, nil
}

func (a *CodeAuditor) systemPrefix() string {
	return "<|im_start|>system\n" + a.systemPrompt + "<|im_end|>\n<|im_start|>user\n"
}

// FormatChatML wraps a code-audit-prompt-v1 payload in SmolLM2's ChatML chat template.
func (a *CodeAuditor) FormatChatML(userPrompt string) string {
	return a.systemPrefix() + userPrompt + "<|im_end|>\n<|im_start|>assistant\n"
}

// AuditCode runs pure-Go CPU inference and returns raw code-audit-output-v1 text.
func (a *CodeAuditor) AuditCode(ctx context.Context, prompt string) (codeaudit.NeuralCodeResult, error) {
	t0 := time.Now()
	res, err := a.model.Generate(ctx, a.FormatChatML(prompt), a.maxNewTokens)
	if err != nil {
		return codeaudit.NeuralCodeResult{}, err
	}
	return codeaudit.NeuralCodeResult{
		RawText:    strings.TrimSpace(res.Text),
		Confidence: res.Confidence,
		ModelName:  a.name,
		LatencyMs:  time.Since(t0).Milliseconds(),
	}, nil
}

// DefaultCodeModelPath returns the preferred Q4_0 GGUF path for `gofastr audit code`.
func DefaultCodeModelPath() (string, error) {
	dir, err := ModelCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, DefaultCodeQ4Filename), nil
}

// ResolveCodeModelPath finds a local code-audit GGUF model path using:
//  1. explicit flag value ("off"/"none" disables; "auto"/"gguf"/"local" searches cache)
//  2. GOFASTR_CODE_AUDIT_MODEL env var
//  3. cached code-audit GGUF under ~/.cache/gofastr/models/
func ResolveCodeModelPath(flagVal string) string {
	v := strings.TrimSpace(flagVal)
	if v == "" {
		v = strings.TrimSpace(os.Getenv(EnvCodeModelPath))
	}
	switch strings.ToLower(v) {
	case "", "auto", "off", "none", "false", "0":
		return ""
	case "gguf", "local":
		dir, err := ModelCacheDir()
		if err != nil {
			return ""
		}
		for _, fname := range DefaultCodeModelFilenames {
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
