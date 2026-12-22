package entityui

import (
	"html"
	"net/http"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
)

func derivedPhotoUI(t *testing.T, photo, variants string, opts ...testUIOption) *testUI {
	t.Helper()
	return newTestUI(t,
		map[string]entity.EntityConfig{"products": {Fields: fields(
			schema.Field{Name: "photo_variants", Type: schema.JSON},
			schema.Field{Name: "name", Type: schema.String, Required: true},
			schema.Field{Name: "photo", Type: schema.Image},
			schema.Field{Name: "photo_blurhash", Type: schema.String},
			schema.Field{Name: "photo_placeholder", Type: schema.String},
			schema.Field{Name: "name_placeholder", Type: schema.String},
		), Exposure: &entity.ExposureConfig{Public: true}}},
		map[string][]map[string]any{"products": {{
			"id": "p1", "name": "Drill", "photo": photo, "photo_variants": variants,
			"photo_blurhash": "LEHV6nWB2yk8", "photo_placeholder": "data:image/jpeg;base64,AAAA",
			"name_placeholder": "e.g. Drill",
		}}},
		append(opts, withAPI(map[string]string{"products": "/api/products"}))...,
	)
}

func drawnValue(t *testing.T, body, name string) string {
	t.Helper()
	tag := inputTag(t, body, name)
	if strings.HasPrefix(tag, "<textarea") {
		_, text, _ := strings.Cut(tag, ">")
		return strings.TrimSpace(html.UnescapeString(text))
	}
	_, rest, _ := strings.Cut(tag, `value="`)
	val, _, _ := strings.Cut(rest, `"`)
	return html.UnescapeString(val)
}

func postDuplicate(t *testing.T, x *testUI, id string) (values map[string]string, code int, answer string) {
	t.Helper()
	body := duplicateForm(x, "products", id)
	values = map[string]string{}
	for _, name := range []string{"name", "photo", "photo_variants", "photo_blurhash", "photo_placeholder", "name_placeholder"} {
		values[name] = drawnValue(t, body, name)
	}
	w := createMultipart(t, x, "products", values)
	return values, w.Code, w.Body.String()
}

func TestDuplicateLeavesDerivedImageColumnsBlank(t *testing.T) {
	variants := `[{"storage_ref":"uploads/products/photo/drill-480.webp","mime":"image/webp","width":480,"height":320}]`
	for name, x := range map[string]*testUI{
		"storage":    derivedPhotoUI(t, "uploads/products/photo/drill.png", variants, withStorage(teststorage.New(t, t.TempDir()))),
		"no storage": derivedPhotoUI(t, "uploads/products/photo/drill.png", variants),
		"url under storage": derivedPhotoUI(t, "https://cdn.example.com/drill.png", `[]`,
			withStorage(teststorage.New(t, t.TempDir()))),
	} {
		values, code, answer := postDuplicate(t, x, "p1")
		if code != http.StatusCreated {
			t.Errorf("%s: saving the copy = %d, want 201: %s", name, code, answer)
		}
		for _, col := range []string{"photo_variants", "photo_blurhash", "photo_placeholder"} {
			if values[col] != "" {
				t.Errorf("%s: the copy has no photo, but %s starts at the original's %q", name, col, values[col])
			}
		}
		if values["name_placeholder"] != "e.g. Drill" {
			t.Errorf("%s: the copy lost name_placeholder, which no image owns", name)
		}
	}
}

func TestDuplicateKeepsDerivedColumnsOfACopiedURL(t *testing.T) {
	x := derivedPhotoUI(t, "https://cdn.example.com/drill.png",
		`[{"storage_ref":"https://cdn.example.com/drill-480.webp","mime":"image/webp","width":480,"height":320}]`)
	values, code, answer := postDuplicate(t, x, "p1")
	if code != http.StatusCreated {
		t.Fatalf("saving the copy = %d, want 201: %s", code, answer)
	}
	if values["photo"] != "https://cdn.example.com/drill.png" || values["photo_blurhash"] != "LEHV6nWB2yk8" || !strings.Contains(values["photo_variants"], "drill-480.webp") {
		t.Errorf("the copy keeps the photo's URL without its previews: %v", values)
	}
}
