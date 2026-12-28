package control

import (
	"context"
	"errors"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

// Client is one attached controller; every transport implements it and the engine sees only this interface.
type Client interface {
	ID() ids.ClientID
	// Principal names who is behind the connection; turn ownership and the self-approval guard compare it.
	Principal() ids.Principal
	IdentityClass() IdentityClass
	// Subscribe returns the client's events; the channel closes on detach or when ctx is done.
	Subscribe(ctx context.Context) <-chan EventEnvelope
	// Send delivers a command; it errors when the transport is closed or the command is invalid.
	Send(ctx context.Context, cmd Command) error
	Close() error
}

// ErrClientClosed is returned when a client method is called after Close.
var ErrClientClosed = errors.New("control: client closed")
