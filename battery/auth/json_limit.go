package auth

import (
	"io"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
)

func decodeJSONLimited(w http.ResponseWriter, r *http.Request, dst any) bool {
	if !handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		writeAuthError(w, r, http.StatusUnsupportedMediaType, i18n.ReasonJSONMediaType)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, bodylimit.MaxJSONBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		status, phrase := bodylimit.ReadRefusal(err)
		writeAuthError(w, r, status, phrase)
		return false
	}
	if err := handler.UnmarshalStrict(body, dst); err != nil {
		status, phrase := bodylimit.DecodeRefusal(err)
		writeAuthError(w, r, status, phrase)
		return false
	}
	return true
}
