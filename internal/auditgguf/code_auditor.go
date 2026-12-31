package auditgguf

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/codeaudit"
)

const (
	DefaultCodeQ4Filename = "gofastr-code-audit-s1-q4_0.gguf"
	DefaultCodeQ8Filename = "gofastr-code-audit-s1-q8_0.gguf"
	EnvCodeModelPath      = "GOFASTR_CODE_AUDIT_MODEL"
)

// DefaultCodeModelFilenames lists code-audit GGUF filenames searched in precedence order.
// Q8_0 is preferred because 4-bit Q4_0 degrades accuracy on the 360M LoRA code-audit model.
var DefaultCodeModelFilenames = []string{
	DefaultCodeQ8Filename,
	DefaultCodeQ4Filename,
}

// DefaultCodeReleaseModel holds the default coordinates for `gofastr audit model install --code`.
var DefaultCodeReleaseModel = ReleaseModelSpec{
	Name:        "smollm2-360m-gofastr-code-audit-s1-lora-v1",
	Filename:    DefaultCodeQ8Filename,
	URL:         "https://github.com/DonaldMurillo/gofastr/releases/download/audit-s1-v1/gofastr-code-audit-s1-q8_0.gguf",
	SHA256:      "42e202164f50ad3dd49aad2bb2f94fa808e7408d474a71b8e7602adc6d3203b3",
	Description: "SmolLM2-360M-Instruct LoRA fine-tuned on code-audit-prompt-v1 -> code-audit-output-v1 (Q8_0 GGUF, 368.5 MB)",
}

// CodeAuditor wraps a loaded pure-Go GGUF model and implements codeaudit.NeuralCodeAuditor.
type CodeAuditor struct {
	model        *Model
	name         string
	systemPrompt string
	maxNewTokens int
}

// LazyCodeAuditor defers GGUF weight loading and KV prefix warmup until AuditCode is called.
type LazyCodeAuditor struct {
	path   string
	name   string
	loader lazyLoader[CodeAuditor]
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
func (l *LazyCodeAuditor) Loaded() bool { return l.loader.loaded() }

// AuditCode implements codeaudit.NeuralCodeAuditor with lazy weight loading and KV warmup.
func (l *LazyCodeAuditor) AuditCode(ctx context.Context, prompt string) (codeaudit.NeuralCodeResult, error) {
	aud, err := l.loader.get(ctx, func(c context.Context) (*CodeAuditor, error) {
		return OpenCodeAuditorContext(c, l.path)
	})
	if err != nil {
		return codeaudit.NeuralCodeResult{}, err
	}
	return aud.AuditCode(ctx, prompt)
}

// OpenCodeAuditor loads a GGUF model and pre-warms the code-audit ChatML system prompt.
func OpenCodeAuditor(path string) (*CodeAuditor, error) {
	return OpenCodeAuditorContext(context.Background(), path)
}

// OpenCodeAuditorContext loads a GGUF model and pre-warms the code-audit ChatML system prompt, honoring ctx cancellation.
func OpenCodeAuditorContext(ctx context.Context, path string) (*CodeAuditor, error) {
	m, name, err := loadAndWarmModel(ctx, path, codeaudit.CodeSystemPrompt)
	if err != nil {
		return nil, err
	}
	return &CodeAuditor{
		model:        m,
		name:         name,
		systemPrompt: codeaudit.CodeSystemPrompt,
		maxNewTokens: 256,
	}, nil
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
	raw, conf, latencyMs, err := generateComplete(ctx, a.model, a.FormatChatML(prompt), a.maxNewTokens)
	if err != nil {
		return codeaudit.NeuralCodeResult{}, err
	}
	return codeaudit.NeuralCodeResult{
		RawText:    raw,
		Confidence: conf,
		ModelName:  a.name,
		LatencyMs:  latencyMs,
	}, nil
}

// DefaultCodeModelPath returns the preferred Q8_0 GGUF path for `gofastr audit code`.
func DefaultCodeModelPath() (string, error) {
	dir, err := ModelCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, DefaultCodeQ8Filename), nil
}

// ResolveCodeModelPath finds a local code-audit GGUF model path from flag, env, or cache.
func ResolveCodeModelPath(flagVal string) string {
	return resolveModelPath(flagVal, EnvCodeModelPath, DefaultCodeModelFilenames)
}

// ResolveCodeAuditor selects the local model without loading weights. An empty
// spec uses the environment and cache. A nil auditor leaves Local S1 in charge.
func ResolveCodeAuditor(spec string) codeaudit.NeuralCodeAuditor {
	if path := ResolveCodeModelPath(spec); path != "" {
		return NewLazyCodeAuditor(path)
	}
	return nil
}
