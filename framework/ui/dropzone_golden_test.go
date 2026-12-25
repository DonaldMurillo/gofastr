package ui

import (
	"os"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// TestDropzoneAndUploadMarkupGolden pins the bytes FileDropzone and
// FileUpload render for a spread of configs, so the drop hooks they take
// from headless leave existing markup unchanged.
// GOFASTR_UPDATE_DROPZONE_GOLDEN=1 rewrites the file.
func TestDropzoneAndUploadMarkupGolden(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		html render.HTML
	}{
		{"dropzone minimal", FileDropzone(FileDropzoneConfig{Name: "doc", Label: "Upload a document"})},
		{"dropzone full", FileDropzone(FileDropzoneConfig{
			Name: "photos", Label: "Drop photos", Prompt: "Pick some", Accept: "image/*",
			Multiple: true, Required: true, ShowPreview: true, MaxSizeMB: 5, Help: "JPEG or PNG",
			Error: "Too large", ID: "ph", Class: "wide",
			ExtraAttrs: html.Attrs{"data-test": "x", "data-hui-drop-input": "spoof", "title": "t"},
		})},
		{"dropzone disabled single", FileDropzone(FileDropzoneConfig{Name: "one", Label: "One file", Disabled: true, MaxSizeMB: 2})},
		{"upload minimal", FileUpload(FileUploadConfig{Name: "avatar", Label: "Upload avatar"})},
		{"upload full", FileUpload(FileUploadConfig{
			Name: "files", Label: "Attach files", ID: "att", Accept: ".pdf", Multiple: true,
			Required: true, MaxSizeMB: 10, Help: "PDF only", Error: "Required", Class: "c",
			ExtraAttrs: html.Attrs{"data-hui-drop": "spoof", "data-x": "y"},
		})},
		{"upload disabled", FileUpload(FileUploadConfig{Name: "d", Label: "Disabled", Disabled: true})},
	}
	var b strings.Builder
	for _, c := range cases {
		b.WriteString("== " + c.name + "\n" + string(c.html) + "\n")
	}
	const path = "testdata/dropzone_golden.txt"
	if os.Getenv("GOFASTR_UPDATE_DROPZONE_GOLDEN") == "1" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (GOFASTR_UPDATE_DROPZONE_GOLDEN=1 writes it)", err)
	}
	if got := b.String(); got != string(want) {
		t.Errorf("drop markup moved from %s:\n got: %s\nwant: %s", path, got, want)
	}
}
