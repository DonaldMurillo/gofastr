package ui

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/framework/file"
)

// A placeholder ImageDerivatives.Validate stores is one the render sink paints, and no other.
func TestPlaceholderStoredIsPainted(t *testing.T) {
	t.Parallel()
	for _, c := range []string{
		"data:image/png;base64,AAAA", "DATA:image/webp,AAAA", "data:image/svg+xml;base64,AAAA",
		"data:text/html,<b>", " data:image/png,AAAA", "data:image/png,%0d%0aX", `data:image/png,a\b`,
		"https://evil.example/px.gif", "/uploads/px.gif", "data:image/png", "",
	} {
		stored := (&file.ImageDerivatives{Placeholder: c}).Validate() == nil && c != ""
		painted := placeholderImage(c) != ""
		if stored != painted || painted != urlsafe.InlineRaster(c) {
			t.Errorf("placeholder %q: stored %v, painted %v, InlineRaster %v", c, stored, painted, urlsafe.InlineRaster(c))
		}
	}
}
