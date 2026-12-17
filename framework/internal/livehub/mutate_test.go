package livehub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/crud"
)

func TestMutationStatusFollowsTheCrudRoutes(t *testing.T) {
	for err, want := range map[error]int{
		fmt.Errorf("wrap: %w", crud.ErrForbidden): http.StatusForbidden,
		crud.NewValidationError(nil):              http.StatusBadRequest,
		errGone:                                   http.StatusNotFound,
		errors.New("disk on fire"):                http.StatusInternalServerError,
	} {
		if got := mutationStatus(err); got != want {
			t.Errorf("%v answered %d, want %d", err, got, want)
		}
	}
}

func TestFormPostReturnsOnlyToItsOwnOrigin(t *testing.T) {
	for referer, want := range map[string]string{
		"http://example.com/board?tab=2": "/board?tab=2",
		"http://evil.test/board":         "/",
		"http://example.com//evil.test":  "/",
		`http://example.com/\evil.test`:  "/%5Cevil.test", // escaped, so it stays on this origin
		"javascript:alert(1)":            "/",
		"":                               "/",
	} {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.Header.Set("Referer", referer)
		if got := sameOriginReferer(r); got != want {
			t.Errorf("Referer %q redirected to %q, want %q", referer, got, want)
		}
	}
}

func TestEndpointsRefuseOtherMediaTypes(t *testing.T) {
	h := newTestHub(newMemStore())
	m := uniq("mut")
	h.RegisterMutation(&MutationSpec{Name: m, Field: valField(h, uniq("ent")), Fn: func(context.Context, Change) error { return nil }})
	for path, serve := range map[string]func(http.ResponseWriter, *http.Request){
		SyncPath:        h.ServeSync,
		MutationPath(m): func(w http.ResponseWriter, r *http.Request) { h.ServeMutation(w, r, m) },
	} {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		r.Header.Set("Content-Type", "text/plain")
		w := httptest.NewRecorder()
		serve(w, r)
		if w.Code != http.StatusUnsupportedMediaType || !strings.Contains(w.Body.String(), `"error"`) {
			t.Errorf("%s with text/plain: %d %s", path, w.Code, w.Body)
		}
	}
}
