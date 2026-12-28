package bodylimit

import (
	"fmt"
	"mime/multipart"
	"net/http"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

func TestFormRefusalMultipartOverflow(t *testing.T) {
	err := fmt.Errorf("parse form: %w", multipart.ErrMessageTooLarge)
	status, phrase := FormRefusal(err)
	if status != http.StatusRequestEntityTooLarge || phrase.Code() != i18n.StatusPhrase(http.StatusRequestEntityTooLarge).Code() {
		t.Errorf("multipart overflow returned %d %q, want the standard 413 refusal", status, phrase.Code())
	}
	status, phrase = FormRefusal(http.ErrMissingBoundary)
	if status != http.StatusBadRequest || phrase.Code() != i18n.ReasonInvalidForm.Code() {
		t.Errorf("missing boundary returned %d %q, want 400 invalid form", status, phrase.Code())
	}
}
