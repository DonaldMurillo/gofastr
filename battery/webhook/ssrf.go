package webhook

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// internalTargetRefusal is a delivery's LastError when the guard refused
// the address its host resolved to; the subscriber's owner reads it.
const internalTargetRefusal = "refused: the URL points to a private or internal address"

// Transport errors can quote the subscriber URL and credentials.
// Keep only the failure category in delivery records.
func transportError(err error) string {
	if errors.Is(err, netguard.ErrInternalTarget) {
		return internalTargetRefusal
	}
	if transportTimedOut(err) {
		return "webhook request timed out"
	}
	return "webhook transport error"
}

func transportTimedOut(err error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		if t, ok := err.(interface{ Timeout() bool }); ok && t.Timeout() {
			return true
		}
		if group, ok := err.(interface{ Unwrap() []error }); ok {
			for _, child := range group.Unwrap() {
				if transportTimedOut(child) {
					return true
				}
			}
		}
	}
	return false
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
