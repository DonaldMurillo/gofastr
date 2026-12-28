// Package openrouter implements provider.Provider against the OpenRouter API.
package openrouter

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider/internal/openai"
)

// Provider is the OpenRouter provider. Referer and Title are sent as HTTP-Referer and X-Title.
type Provider struct {
	APIKey, BaseURL, Referer, Title string
	HTTP                            *http.Client
	// ModelCatalogTTL is how long a /models answer is cached; zero means one hour.
	ModelCatalogTTL time.Duration
	mu              sync.Mutex
	cachedModels    []provider.Model
	catalogAt       time.Time
}

func (p *Provider) Name() string { return "openrouter" }
func (p *Provider) TokenCount(_ context.Context, _ string, msgs []provider.Message) (int, error) {
	return provider.EstimateTokens(msgs), nil
}
func (p *Provider) Chat(ctx context.Context, req *provider.Request) (<-chan provider.StreamEvent, error) {
	return p.wire(map[string]string{
		"HTTP-Referer": cmp.Or(p.Referer, "https://gofastr.dev/harness"),
		"X-Title":      cmp.Or(p.Title, "gofastr-harness"),
	}).Chat(ctx, req)
}
func (p *Provider) wire(headers map[string]string) *openai.Client {
	return &openai.Client{BaseURL: cmp.Or(p.BaseURL, "https://openrouter.ai/api/v1"), APIKey: p.APIKey, HTTP: p.HTTP, Name: p.Name(), Headers: headers}
}

// Models implements provider.Provider with TTL caching.
func (p *Provider) Models(ctx context.Context) ([]provider.Model, error) {
	p.mu.Lock()
	if p.cachedModels != nil && time.Since(p.catalogAt) < cmp.Or(p.ModelCatalogTTL, time.Hour) {
		out := slices.Clone(p.cachedModels)
		p.mu.Unlock()
		return out, nil
	}
	p.mu.Unlock()
	var parsed struct {
		Data []struct {
			ID, Name      string
			ContextLength int `json:"context_length"`
			Pricing       struct{ Prompt, Completion string }
			TopProvider   struct {
				MaxCompletionTokens int `json:"max_completion_tokens"`
			} `json:"top_provider"`
		}
	}
	if err := p.wire(nil).GetJSON(ctx, "/models", 1<<20, &parsed); err != nil {
		return nil, err
	}
	out := make([]provider.Model, 0, len(parsed.Data))
	for _, d := range parsed.Data {
		out = append(out, provider.Model{
			ID: d.ID, Name: d.Name, ContextWindow: d.ContextLength, MaxOutput: d.TopProvider.MaxCompletionTokens,
			Pricing:      provider.Pricing{InputPerMTok: parseUSDPerToken(d.Pricing.Prompt), OutputPerMTok: parseUSDPerToken(d.Pricing.Completion)},
			Capabilities: provider.Capabilities{ToolUse: true},
		})
	}
	p.mu.Lock()
	p.cachedModels, p.catalogAt = out, time.Now()
	p.mu.Unlock()
	return slices.Clone(out), nil
}
func parseUSDPerToken(s string) float64 {
	var v float64
	if _, err := fmt.Sscanf(s, "%g", &v); err != nil {
		return 0
	}
	return v * 1_000_000
}
