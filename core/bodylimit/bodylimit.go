// Package bodylimit defines the inbound JSON body cap and the standard refusal status and phrase.
package bodylimit

import (
	"errors"
	"mime/multipart"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

// MaxJSONBodyBytes is the cap for inbound JSON bodies; surface-specific caps
// stay with their surfaces.
const MaxJSONBodyBytes int64 = 1 << 20 // 1 MiB

// TooLarge reports whether err is a body that passed the cap its reader
// enforced, however the overflow is wrapped.
func TooLarge(err error) bool {
	_, ok := errors.AsType[*http.MaxBytesError](err)
	return ok || errors.Is(err, multipart.ErrMessageTooLarge)
}

// TooLargeRefusal returns the standard status and phrase for an over-cap body.
func TooLargeRefusal() (int, i18n.Phrase) {
	return http.StatusRequestEntityTooLarge, i18n.StatusPhrase(http.StatusRequestEntityTooLarge)
}

// ReadRefusal is the status and phrase for a body whose read failed
// before any decode ran: 413 when it passed its cap, else 400 naming a
// body that could not be read.
func ReadRefusal(err error) (int, i18n.Phrase) {
	if TooLarge(err) {
		status, phrase := TooLargeRefusal()
		return status, phrase
	}
	return http.StatusBadRequest, i18n.ReasonBodyUnreadable
}

// FormRefusal is ReadRefusal for a parsed form body: 413 when it passed
// its cap, else 400 naming invalid form data.
func FormRefusal(err error) (int, i18n.Phrase) {
	if TooLarge(err) {
		status, phrase := TooLargeRefusal()
		return status, phrase
	}
	return http.StatusBadRequest, i18n.ReasonInvalidForm
}

// DecodeRefusal is the status and phrase for a body that reached the
// decoder and was refused: 413 when it passed its cap, else 400 naming
// invalid JSON.
func DecodeRefusal(err error) (int, i18n.Phrase) {
	if TooLarge(err) {
		status, phrase := TooLargeRefusal()
		return status, phrase
	}
	return http.StatusBadRequest, i18n.ReasonInvalidJSONBody
}
