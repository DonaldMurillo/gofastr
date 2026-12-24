package entityui

import (
	"net/http"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
)

func requiredPhotoUI(t *testing.T, photo string, opts ...testUIOption) *testUI {
	t.Helper()
	return newTestUIExt(t,
		map[string]entity.EntityConfig{"products": {Fields: fields(
			schema.Field{Name: "name", Type: schema.String, Required: true},
			schema.Field{Name: "photo", Type: schema.Image, Required: true},
		), Exposure: &entity.ExposureConfig{Public: true}}},
		map[string][]map[string]any{"products": {{"id": "p1", "name": "Drill", "photo": photo}}},
		Extensions{FilesURL: "/uploads/"},
		append(opts, withAPI(map[string]string{"products": "/api/products"}))...,
	)
}

// A create stores only a file it uploads, so a duplicate's file input
// shows no stored photo and stays required.
func TestDuplicateAsksForTheFileAgain(t *testing.T) {
	for _, photo := range []string{"uploads/products/photo/drill.png", "https://cdn.example.com/drill.png"} {
		x := requiredPhotoUI(t, photo, withStorage(teststorage.New(t, t.TempDir())))
		body := duplicateForm(x, "products", "p1")
		if strings.Contains(body, "drill.png") {
			t.Errorf("%s: the copy shows a photo it does not save", photo)
		}
		if tag := inputTag(t, body, "photo"); !strings.Contains(tag, "required") {
			t.Errorf("%s: the copy's photo input is not required: %s", photo, tag)
		}
		if w := createMultipart(t, x, "products", map[string]string{"name": "Drill", "photo": ""}); w.Code != http.StatusBadRequest {
			t.Errorf("a create with no photo = %d, want 400", w.Code)
		}
		edit := string(x.ui.Record("products", "p1").RenderCtx(x.userCtx("/products/p1", "", "u1")))
		if tag := inputTag(t, edit, "photo"); strings.Contains(tag, "required") || !strings.Contains(edit, "drill.png") {
			t.Errorf("%s: the edit form lost the stored photo or asks for it again: %s", photo, tag)
		}
	}
}

// Without storage the photo is a text box. A duplicate fills it only with
// a value the create accepts: a web address, never another row's key.
func TestDuplicateCopiesOnlyFileURLsACreateTakes(t *testing.T) {
	for _, tc := range []struct {
		photo string
		code  int
	}{
		{"https://cdn.example.com/drill.png", http.StatusCreated},
		{"/img/drill.png", http.StatusBadRequest},
		{"uploads/products/photo/drill.png", http.StatusBadRequest},
	} {
		x := requiredPhotoUI(t, tc.photo)
		if w := createMultipart(t, x, "products", map[string]string{"name": "Drill", "photo": tc.photo}); w.Code != tc.code {
			t.Fatalf("create with photo %s = %d, want %d: %s", tc.photo, w.Code, tc.code, w.Body.String())
		}
		copied := strings.Contains(duplicateForm(x, "products", "p1"), "drill.png")
		if want := tc.code == http.StatusCreated; copied != want {
			t.Errorf("the copy carries %s: %v, want %v", tc.photo, copied, want)
		}
	}
}

// A Default photo draws on a create form only where leaving the input
// empty stores it: a required one is refused blank, so its input asks.
func TestCreateShowsADefaultFileOnlyWhereItIsSaved(t *testing.T) {
	const def = "https://cdn.example.com/blank.png"
	for _, required := range []bool{false, true} {
		x := newTestUI(t,
			map[string]entity.EntityConfig{"products": {Fields: fields(
				schema.Field{Name: "photo", Type: schema.Image, Required: required, Default: def},
			), Exposure: &entity.ExposureConfig{Public: true}}},
			nil,
			withAPI(map[string]string{"products": "/api/products"}), withStorage(teststorage.New(t, t.TempDir())),
		)
		saved := createMultipart(t, x, "products", map[string]string{"photo": ""}).Code == http.StatusCreated
		if saved == required {
			t.Fatalf("required=%v: a create with a blank photo saved: %v", required, saved)
		}
		body := string(x.ui.Create("products").RenderCtx(x.userCtx("/products/create", "", "u1")))
		if shown := strings.Contains(body, def); shown != saved {
			t.Errorf("required=%v: the form shows the Default photo: %v, want %v", required, shown, saved)
		}
		if asks := strings.Contains(inputTag(t, body, "photo"), "required"); asks != required {
			t.Errorf("required=%v: the photo input is required: %v", required, asks)
		}
	}
}
