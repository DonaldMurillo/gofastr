package control

import (
	"context"
	"errors"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

// Client is one attached controller; every transport implements it and the engine sees only this interface.
type Client interface {
	ID() ids.ClientID
	Principal() ids.Principal
	IdentityClass() IdentityClass
	Subscribe(ctx context.Context) <-chan EventEnvelope
	Send(ctx context.Context, cmd Command) error
	Close() error
}

// ErrClientClosed is returned when a client method is called after Close.
var ErrClientClosed = errors.New("control: client closed")
