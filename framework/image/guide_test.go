package image

import (
	"bytes"
	stdimage "image"
	"image/jpeg"
	"os"
	"strings"
	"testing"
)

// The guide's first example once left a phone photo on its side and
// stretched it to a square.
func TestGuideThumbnailIsUprightAndKeepsItsProportions(t *testing.T) {
	guide, err := os.ReadFile("../docs/content/image.md")
	if err != nil {
		t.Fatal(err)
	}
	if want := "img.AutoOrient().Resize(400, 400, image.WithFit(image.FitInside)).JPEG(image.JPEGOptions{Quality: 85}).Bytes()"; !strings.Contains(string(guide), want) {
		t.Fatalf("the guide's example is no longer %s; run the new one here", want)
	}
	var src bytes.Buffer
	if err := jpeg.Encode(&src, stdimage.NewRGBA(stdimage.Rect(0, 0, 80, 40)), nil); err != nil {
		t.Fatal(err)
	}
	img, err := DecodeBytes(insertExifAPP1(src.Bytes(), 6))
	if err != nil {
		t.Fatal(err)
	}
	thumb, err := img.AutoOrient().Resize(400, 400, WithFit(FitInside)).JPEG(JPEGOptions{Quality: 85}).Bytes()
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeBytes(thumb)
	if err != nil {
		t.Fatal(err)
	}
	if b := got.Bounds(); b.Dx() != 200 || b.Dy() != 400 {
		t.Errorf("an 80x40 photo taken on its side became %dx%d, want 200x400", b.Dx(), b.Dy())
	}
}
