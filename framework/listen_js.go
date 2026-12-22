//go:build js

package framework

import (
	"errors"
	"net"

	"github.com/DonaldMurillo/gofastr/framework/internal/jshost"
)

// platformListener is the JavaScript host's request source, which Start serves
// in place of a TCP address.
func (a *App) platformListener() (net.Listener, error) {
	ln, err := jshost.Listen()
	if err == nil && ln != nil && a.Config.TLS != nil {
		return nil, errors.New("the browser or Cloudflare ends TLS for a WebAssembly build: leave Config.TLS unset in it")
	}
	return ln, err
}
