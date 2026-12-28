package tui

import (
	"strings"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

func sanitizeModalText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return ' '
		case r == '\t':
			return r
		case textsafe.IsUnsafe(r):
			return -1
		default:
			return r
		}
	}, textsafe.StripANSI(s))
}
