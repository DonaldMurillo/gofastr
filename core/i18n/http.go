package i18n

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// HTTPError writes status and p's text in the request's locale as text/plain,
// http.StatusText for a zero or untranslated status phrase, and 500 for a
// status outside 400-599.
func HTTPError(w http.ResponseWriter, r *http.Request, status int, p Phrase, params ...map[string]any) {
	if status < 400 || status > 599 {
		status = http.StatusInternalServerError
	}
	msg := http.StatusText(status)
	if !p.IsZero() {
		ctx := context.Background()
		if r != nil {
			ctx = r.Context()
		}
		if s := p.Text(ctx, params...); p.Key() != StatusPhrase(status).Key() || s != p.English() {
			msg = s
		}
	}
	h := w.Header()
	h.Del("Content-Length")
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	fmt.Fprintln(w, msg)
}

// Status phrases: the generic refusal for each HTTP error status.
var statusPhraseCodes = [...]int{
	http.StatusBadRequest,
	http.StatusUnauthorized,
	http.StatusForbidden,
	http.StatusNotFound,
	http.StatusMethodNotAllowed,
	http.StatusNotAcceptable,
	http.StatusPaymentRequired,
	http.StatusProxyAuthRequired,
	http.StatusRequestTimeout,
	http.StatusConflict,
	http.StatusGone,
	http.StatusLengthRequired,
	http.StatusPreconditionFailed,
	http.StatusRequestEntityTooLarge,
	http.StatusRequestURITooLong,
	http.StatusUnsupportedMediaType,
	http.StatusRequestedRangeNotSatisfiable,
	http.StatusExpectationFailed,
	http.StatusTeapot,
	http.StatusMisdirectedRequest,
	http.StatusUnprocessableEntity,
	http.StatusLocked,
	http.StatusFailedDependency,
	http.StatusTooEarly,
	http.StatusUpgradeRequired,
	http.StatusPreconditionRequired,
	http.StatusTooManyRequests,
	http.StatusRequestHeaderFieldsTooLarge,
	http.StatusUnavailableForLegalReasons,
	http.StatusInternalServerError,
	http.StatusNotImplemented,
	http.StatusBadGateway,
	http.StatusServiceUnavailable,
	http.StatusGatewayTimeout,
	http.StatusHTTPVersionNotSupported,
	http.StatusVariantAlsoNegotiates,
	http.StatusInsufficientStorage,
	http.StatusLoopDetected,
	http.StatusNotExtended,
	http.StatusNetworkAuthenticationRequired,
}

var statusPhraseVals [len(statusPhraseCodes)]Phrase

// StatusPhrase returns the generic phrase for an HTTP error status, or zero.
func StatusPhrase(status int) Phrase {
	for i, code := range statusPhraseCodes {
		if code == status {
			return statusPhraseVals[i]
		}
	}
	return Phrase{}
}

// HTTPErrorFor is [HTTPError] for err: its [Phrased] error, else status's
// generic phrase, never err's own text.
func HTTPErrorFor(w http.ResponseWriter, r *http.Request, status int, err error) {
	if e, ok := errors.AsType[Phrased](err); ok {
		if p, params := e.Phrased(); !p.IsZero() {
			HTTPError(w, r, status, p, params)
			return
		}
	}
	HTTPError(w, r, status, StatusPhrase(status))
}

// Request refusals more than one package writes.
var (
	ReasonBodyUnreadable    Phrase
	ReasonInvalidJSONBody   Phrase
	ReasonInvalidForm       Phrase
	ReasonJSONMediaType     Phrase
	ReasonTooManyStreams    Phrase
	ReasonWebSocketRequired Phrase
	ReasonCrossOriginHost   Phrase
	ReasonOriginRefused     Phrase
)

func init() {
	var dsts [len(statusPhraseCodes) + 8]*Phrase
	for i := range statusPhraseVals {
		dsts[i] = &statusPhraseVals[i]
	}
	dsts[len(statusPhraseCodes)+0] = &ReasonBodyUnreadable
	dsts[len(statusPhraseCodes)+1] = &ReasonInvalidJSONBody
	dsts[len(statusPhraseCodes)+2] = &ReasonInvalidForm
	dsts[len(statusPhraseCodes)+3] = &ReasonJSONMediaType
	dsts[len(statusPhraseCodes)+4] = &ReasonTooManyStreams
	dsts[len(statusPhraseCodes)+5] = &ReasonWebSocketRequired
	dsts[len(statusPhraseCodes)+6] = &ReasonCrossOriginHost
	dsts[len(statusPhraseCodes)+7] = &ReasonOriginRefused
	DefineTable(dsts[:], packedHTTPPhrases)
}

const packedHTTPPhrases = "\x1ferror.bad_request\x00bad request\x1ferror.unauthorized\x00unauthorized\x1ferror.forbidden\x00forbidden\x1ferror.not_found\x00not found\x1ferror.method_not_allowed\x00method not allowed\x1ferror.not_acceptable\x00not acceptable\x1ferror.payment_required\x00payment required\x1ferror.proxy_auth_required\x00proxy authentication required\x1ferror.request_timeout\x00request timeout\x1ferror.conflict\x00conflict\x1ferror.gone\x00gone\x1ferror.length_required\x00length required\x1ferror.precondition_failed\x00precondition failed\x1ferror.body_too_large\x00request body too large\x1ferror.uri_too_long\x00request URI too long\x1ferror.unsupported_media_type\x00unsupported media type\x1ferror.range_not_satisfiable\x00range not satisfiable\x1ferror.expectation_failed\x00expectation failed\x1ferror.teapot\x00I'm a teapot\x1ferror.misdirected_request\x00misdirected request\x1ferror.unprocessable\x00unprocessable request\x1ferror.locked\x00locked\x1ferror.failed_dependency\x00failed dependency\x1ferror.too_early\x00too early\x1ferror.upgrade_required\x00upgrade required\x1ferror.precondition_required\x00precondition required\x1ferror.too_many_requests\x00too many requests\x1ferror.headers_too_large\x00request headers too large\x1ferror.legal_reasons\x00unavailable for legal reasons\x1ferror.internal\x00internal server error\x1ferror.not_implemented\x00not implemented\x1ferror.bad_gateway\x00bad gateway\x1ferror.unavailable\x00service unavailable\x1ferror.gateway_timeout\x00gateway timeout\x1ferror.http_version_not_supported\x00HTTP version not supported\x1ferror.variant_also_negotiates\x00variant also negotiates\x1ferror.insufficient_storage\x00insufficient storage\x1ferror.loop_detected\x00loop detected\x1ferror.not_extended\x00not extended\x1ferror.network_auth_required\x00network authentication required\x1ferror.body_unreadable\x00failed to read request body\x1ferror.invalid_json_body\x00invalid JSON body\x1ferror.invalid_form\x00invalid form data\x1ferror.json_media_type\x00unsupported media type: expected application/json or a +json type\x1ferror.too_many_streams\x00too many concurrent streams for this caller\x1ferror.websocket_required\x00websocket upgrade required\x1ferror.cross_origin_host\x00forbidden: cross-origin or unexpected Host\x1ferror.origin_refused\x00forbidden: request origin not allowed\x1f"
