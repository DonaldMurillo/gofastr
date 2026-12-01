package uiaction

import "github.com/DonaldMurillo/gofastr/internal/samepath"

// SameOriginPath reports whether p is a path on the page's own origin.
func SameOriginPath(p string) bool { return samepath.SameOrigin(p) }
