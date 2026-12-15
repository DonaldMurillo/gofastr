// Package openai provides separately billed OpenAI API key inference.
package openai

import (
	"context"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/battery/ai"
	"github.com/DonaldMurillo/gofastr/battery/ai/internal/responses"
)

type provider struct {
	key     string
	allowed []ai.Model
	client  responses.Client
}

func (*provider) String() string   { return "OpenAI API" }
func (*provider) GoString() string { return "OpenAI API" }

// New restricts discovery to the application's approved Responses models.
// Set JSONSchema only for models that support strict structured output.
func New(key string, allowed ...ai.Model) (ai.Provider, error) {
	if key == "" || strings.ContainsAny(key, " \r\n\t") {
		return nil, ai.ErrUnauthorized
	}
	if len(allowed) == 0 {
		return nil, ai.ErrUnsupported
	}
	for i, m := range allowed {
		if m.ID == "" || slices.ContainsFunc(allowed[:i], func(other ai.Model) bool { return other.ID == m.ID }) {
			return nil, ai.ErrUnsupported
		}
	}
	return &provider{key: key, allowed: slices.Clone(allowed)}, nil
}

func (p *provider) Models(ctx context.Context) ([]ai.Model, error) {
	all, err := p.client.Models(ctx, p.key, false)
	if err != nil {
		return nil, err
	}
	var available []ai.Model
	for _, m := range p.allowed {
		if slices.ContainsFunc(all, func(a ai.Model) bool { return a.ID == m.ID }) {
			available = append(available, m)
		}
	}
	return available, nil
}
func (p *provider) Stream(ctx context.Context, q ai.Request, y ai.Yield) error {
	for _, m := range p.allowed {
		if q.Model == m.ID && (q.Schema == nil || m.JSONSchema) {
			return p.client.Stream(ctx, p.key, q, y)
		}
	}
	return ai.ErrUnsupported
}
