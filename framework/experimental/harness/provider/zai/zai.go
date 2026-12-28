// Package zai implements provider.Provider against the Z.ai GLM API.
package zai

import (
	"cmp"
	"context"
	"net/http"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider/internal/openai"
)

const (
	defaultBase       = "https://api.z.ai/api/paas/v4"
	defaultCodingBase = "https://api.z.ai/api/coding/paas/v4"
)

// Provider is the ZAI GLM provider; CodingPlan selects the GLM Coding Plan endpoint, and BaseURL wins over both.
type Provider struct {
	APIKey, BaseURL string
	HTTP            *http.Client
	CodingPlan      bool
}

func (p *Provider) Name() string { return "zai" }
func (p *Provider) Models(_ context.Context) ([]provider.Model, error) {
	return provider.ZAIModels(), nil
}
func (p *Provider) TokenCount(_ context.Context, _ string, msgs []provider.Message) (int, error) {
	return provider.EstimateTokens(msgs), nil
}
func (p *Provider) Chat(ctx context.Context, req *provider.Request) (<-chan provider.StreamEvent, error) {
	return (&openai.Client{BaseURL: p.baseURL(), APIKey: p.APIKey, HTTP: p.HTTP, Name: p.Name()}).Chat(ctx, req)
}
func (p *Provider) baseURL() string {
	if p.CodingPlan {
		return cmp.Or(p.BaseURL, defaultCodingBase)
	}
	return cmp.Or(p.BaseURL, defaultBase)
}
