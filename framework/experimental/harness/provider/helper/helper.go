// Package helper attaches stored provider credentials to outbound HTTP requests.
package helper

import (
	"cmp"
	"errors"
	"net/http"
	"sync"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider/credstore"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider/internal/openai"
)

// ErrUnknownProvider is returned by AttachAuth for a provider the helper cannot sign.
var ErrUnknownProvider = errors.New("helper: unknown provider")

type (
	// Helper attaches secret headers to outbound provider requests and reports liveness via Heartbeat.
	Helper interface {
		AttachAuth(req *http.Request, provider, account string) error
		Heartbeat() error
	}
	// InProcess is a Helper backed by a credstore.Store in the same process; it is safe for concurrent use.
	InProcess struct {
		store credstore.Store
		mu    sync.RWMutex
	}
)

// NewInProcess returns an InProcess Helper.
func NewInProcess(store credstore.Store) *InProcess { return &InProcess{store: store} }
func (h *InProcess) Heartbeat() error               { return nil }

// AttachAuth signs openrouter and zai with a bearer token and returns ErrUnknownProvider for any other provider.
func (h *InProcess) AttachAuth(req *http.Request, provider, account string) error {
	if provider != "openrouter" && provider != "zai" {
		return ErrUnknownProvider
	}
	h.mu.RLock()
	secret, err := h.store.Get(provider, cmp.Or(account, "default"))
	h.mu.RUnlock()
	if err != nil {
		return err
	}
	openai.SetBearer(req.Header, secret)
	return nil
}
