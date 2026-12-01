package file_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework/file"
)

func TestMIMEAllowListParity(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")
	for _, c := range []struct {
		allow []string
		ok    bool
	}{
		{[]string{"image/png"}, true},
		{[]string{"Image/PNG"}, true},
		{[]string{" image/png ; q=1"}, true},
		{[]string{"image/jpeg", "image/png"}, true},
		{[]string{"image/jpeg"}, false},
		{[]string{"image"}, false},
		{[]string{"image/png+x"}, false},
	} {
		coreErr := upload.ValidateMIME(bytes.NewReader(png), c.allow)
		_, fileErr := file.ProcessFileField(context.Background(), &captureStorage{}, bytes.NewReader(png), "a.png", "e", "f", file.AllowTypes(c.allow...))
		if (coreErr == nil) != c.ok {
			t.Errorf("core/upload with %q: err %v, want allowed=%v", c.allow, coreErr, c.ok)
		}
		if fileErr != nil && !errors.Is(fileErr, file.ErrFileFieldType) {
			t.Fatalf("framework/file with %q: %v", c.allow, fileErr)
		}
		if (fileErr == nil) != c.ok {
			t.Errorf("framework/file with %q: err %v, want allowed=%v", c.allow, fileErr, c.ok)
		}
	}
}
