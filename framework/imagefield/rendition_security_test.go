package imagefield_test

import (
	"bytes"
	"context"
	"path"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework/file"
	fwimage "github.com/DonaldMurillo/gofastr/framework/image"
	"github.com/DonaldMurillo/gofastr/framework/imagefield"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
)

// Property: derived rendition keys produced from any client filename are
// writable by LocalStorage (never exposing a reserved Windows device name or
// hidden leading dot when VariantSet trims a long BaseName).
func TestLongNameRenditionKeysWritable(t *testing.T) {
	t.Parallel()

	png := testPNG(t, 64, 48)
	d, err := imagefield.New(imagefield.Config{
		Variants: []fwimage.Variant{
			{Width: 32, Format: fwimage.FormatWebP},
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	cases := []struct {
		name     string
		filename string
	}{
		{"happy short", "photo.png"},
		{"front-cut exposes reserved device name", "xxxxcon." + strings.Repeat("a", 210) + ".png"},
		{"front-cut exposes leading dot", "xxxx." + strings.Repeat("a", 210) + ".png"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertRenditionKeysWritable(t, d, png, tc.filename)
		})
	}
}

func assertRenditionKeysWritable(t *testing.T, d *imagefield.Deriver, png []byte, filename string) {
	t.Helper()
	store := teststorage.New(t, t.TempDir())
	ff, err := file.ProcessFileField(
		context.Background(),
		store,
		bytes.NewReader(png),
		filename,
		"posts",
		"cover",
		file.WithImageDeriver(d),
	)
	if err != nil {
		t.Fatalf("ProcessFileField failed: %v", err)
	}
	for _, v := range ff.Image.Variants {
		base := path.Base(v.StorageRef)
		if strings.HasPrefix(base, ".") {
			t.Errorf("rendition %q is a hidden dotfile", base)
		}
		if err := upload.CheckKeySegment(base); err != nil {
			t.Errorf("rendition %q fails CheckKeySegment: %v", base, err)
		}
	}
}
