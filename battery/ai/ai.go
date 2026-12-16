// Package ai runs explicitly selected, client-managed inference operations.
// Importing it installs no routes, credentials or application permissions.
package ai

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/jcs"
)

var (
	ErrUnsupported  = errors.New("ai: unsupported provider, model or feature")
	ErrInvalid      = errors.New("ai: invalid operation or output")
	ErrUnavailable  = errors.New("ai: provider unavailable")
	ErrUnauthorized = errors.New("ai: authorization required")
	ErrLimit        = errors.New("ai: usage limit reached")
	ErrIncomplete   = errors.New("ai: incomplete response")
)

// Model advertises features the adapter can request for this model.
type Model struct {
	ID         string
	JSONSchema bool
}

// Schema describes a strict provider-enforced JSON response format.
type Schema struct {
	Name       string
	Definition json.RawMessage
}

// Request contains all context for a single, stateless operation.
type Request struct {
	Model, Instructions, Input string
	Schema                     *Schema
}

// Yield receives provisional text. Returning an error stops generation.
type Yield func(delta string) error

// Provider must honor cancellation, call yield serially and return nil
// only after successful completion. Implementations must sanitize errors.
type Provider interface {
	Models(context.Context) ([]Model, error)
	Stream(context.Context, Request, Yield) error
}

// Registry maps explicit billing choices to trusted providers. Construct
// once per principal and do not mutate while in use.
type Registry map[string]Provider

func (r Registry) Models(ctx context.Context, id string) ([]Model, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if id == "" || r[id] == nil {
		return nil, ErrUnsupported
	}
	return r[id].Models(ctx)
}

// Run returns no partial text on failure. A nil yield discards progress.
func (r Registry) Run(ctx context.Context, id string, q Request, yield Yield) (string, error) {
	if err := q.Validate(); err != nil {
		return "", err
	}
	if err := r.supports(ctx, id, q); err != nil {
		return "", err
	}
	var b strings.Builder
	var stopped error
	err := r[id].Stream(ctx, q, func(delta string) error {
		if stopped != nil {
			return stopped
		}
		if stopped = ctx.Err(); stopped != nil {
			return stopped
		}
		if len(delta) > 1<<20-b.Len() || !utf8.ValidString(delta) {
			stopped = ErrInvalid
			return stopped
		}
		b.WriteString(delta)
		if yield != nil {
			stopped = yield(delta)
		}
		return stopped
	})
	if stopped != nil {
		return "", stopped
	}
	if err != nil {
		return "", err
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	if b.Len() == 0 {
		return "", ErrIncomplete
	}
	return b.String(), nil
}

// Decode checks JSON framing and duplicate keys before applying a required
// operation-specific validator. Use only on the completed result.
func Decode[T any](text string, validate func(T) error) (T, error) {
	var zero, out T
	raw := []byte(text)
	if len(raw) > 1<<20 || validate == nil || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		return zero, ErrInvalid
	}
	if _, err := jcs.CanonicalizeJSON(raw); err != nil {
		return zero, ErrInvalid
	}
	if jsonv2.Unmarshal(raw, &out, jsonv2.RejectUnknownMembers(true)) != nil || validate(out) != nil {
		return zero, ErrInvalid
	}
	return out, nil
}

// Fake is a deterministic single-model provider for tests and demos.
type Fake struct {
	Model   Model
	Chunks  []string
	Failure error
}

func (f Fake) Models(ctx context.Context) ([]Model, error) { return []Model{f.Model}, ctx.Err() }
func (f Fake) Stream(ctx context.Context, q Request, yield Yield) error {
	if q.Model != f.Model.ID || q.Schema != nil && !f.Model.JSONSchema {
		return ErrUnsupported
	}
	if yield == nil {
		return ErrInvalid
	}
	for _, d := range f.Chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := yield(d); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return f.Failure
}

// Validate answers ErrInvalid for input, instructions or a schema that
// Run would refuse. Run and the OpenAI and ChatGPT adapters check it
// before any network call.
func (q Request) Validate() error {
	if q.Input == "" || len(q.Input) > 1<<20 || len(q.Instructions) > 1<<16 || !utf8.ValidString(q.Input) || !utf8.ValidString(q.Instructions) {
		return ErrInvalid
	}
	if s := q.Schema; s != nil {
		if len(s.Name) == 0 || len(s.Name) > 64 || len(s.Definition) > 65536 || !strings.HasPrefix(strings.TrimSpace(string(s.Definition)), "{") {
			return ErrInvalid
		}
		if _, err := jcs.CanonicalizeJSON(s.Definition); err != nil {
			return ErrInvalid
		}
	}
	return nil
}
func (r Registry) supports(ctx context.Context, id string, q Request) error {
	models, err := r.Models(ctx, id)
	if err != nil {
		return err
	}
	supported := false
	for _, m := range models {
		if m.ID != "" && m.ID == q.Model {
			if supported || q.Schema != nil && !m.JSONSchema {
				return ErrUnsupported
			}
			supported = true
		}
	}
	if !supported {
		return ErrUnsupported
	}
	return nil
}
