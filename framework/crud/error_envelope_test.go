package crud

import (
	"net/http"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler/handlertest"
	"github.com/DonaldMurillo/gofastr/core/i18n"
)

func TestCRUDErrorIsTheHandlerEnvelope(t *testing.T) {
	handlertest.CheckEnvelope(t, func(w http.ResponseWriter, r *http.Request, status int, reason i18n.Phrase) {
		writeJSONError(w, r, status, reason)
	})
}
