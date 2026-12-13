package webhook

import (
	"net/http"
	"strings"
	"time"
)

// SignatureHeader carries a delivery's signature.
const SignatureHeader = "X-GoFastr-Signature"

// NextSignatureHeader carries, while a secret rotation overlaps, the
// signature made with the subscriber's new secret; SignatureHeader keeps the
// old one's until the overlap ends.
const NextSignatureHeader = "X-GoFastr-Signature-Next"

// EventHeader and DeliveryIDHeader carry a delivery's event name and id, both
// signed.
const (
	EventHeader      = "X-GoFastr-Event"
	DeliveryIDHeader = "X-GoFastr-Delivery-ID"
)

// SignWithTimestamp returns the default format's `t=<unix>,v1=<hex>` header, whose HMAC covers
// the timestamp, event, delivery id and body joined by newlines.
func SignWithTimestamp(secret string, unixTimestamp int64, event, deliveryID string, body []byte) string {
	return defaultSignatureFormat.Sign(secret, unixTimestamp, event, deliveryID, body)
}

// DefaultTimestampTolerance is the suggested replay window for
// VerifyTimestamped.
const DefaultTimestampTolerance = 5 * time.Minute

// VerifyTimestamped reports whether header is a valid SignWithTimestamp signature of body for
// event and deliveryID, signed within tolerance of now.
func VerifyTimestamped(secret, header, event, deliveryID string, body []byte, tolerance time.Duration) bool {
	h := http.Header{}
	h.Set(SignatureHeader, header)
	return VerifyRequest(secret, h, event, deliveryID, body, tolerance)
}

// VerifyRequest is VerifyTimestamped over a delivery's headers: it accepts
// the signature in SignatureHeader or NextSignatureHeader, so a receiver
// that already holds a rotated secret verifies during the overlap.
func VerifyRequest(secret string, h http.Header, event, deliveryID string, body []byte, tolerance time.Duration) bool {
	// The signed material joins on newlines, which a header value cannot
	// carry; an event or id holding one can never match a real delivery.
	if strings.ContainsAny(event, "\r\n") || strings.ContainsAny(deliveryID, "\r\n") {
		return false
	}
	if len(h.Values(EventHeader)) > 1 || len(h.Values(DeliveryIDHeader)) > 1 {
		return false
	}
	if h = h.Clone(); h == nil {
		h = http.Header{}
	}
	h.Set(EventHeader, event)
	h.Set(DeliveryIDHeader, deliveryID)
	return defaultSignatureFormat.verify(secret, h, body, tolerance, true)
}
