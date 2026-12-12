package webhook

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// internalTargetRefusal is a delivery's LastError when the guard refused
// the address its host resolved to; the subscriber's owner reads it.
const internalTargetRefusal = "refused: the URL points to a private or internal address"

// transportError is what a delivery stores for a failed request: the
// fixed refusal for an internal target, and scrubbed valid UTF-8 with any
// subscriber credential redacted otherwise.
func transportError(err error, auth Auth) string {
	if errors.Is(err, netguard.ErrInternalTarget) {
		return internalTargetRefusal
	}
	return textsafe.ScrubControlBytes(strings.ToValidUTF8(auth.redact(err.Error()), "\uFFFD"))
}

func validateSubscriberURL(raw string, allowPrivate bool) error {
	if !textsafe.Storable(raw) {
		return fmt.Errorf("webhook: subscriber URL must be valid UTF-8 without NUL")
	}
	return netguard.CheckOutboundURL(raw, "webhook", allowPrivate)
}

func ssrfGuardClient(c *http.Client) *http.Client {
	cc := *c
	cc.Transport = netguard.GuardRoundTripper(c.Transport, "webhook")
	return &cc
}
