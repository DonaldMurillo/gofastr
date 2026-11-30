package tui

import (
	"strings"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

func sanitizeModalText(s string) string {
	s = textsafe.StripANSI(s)
	return strings.Map(func(r rune) rune {
		if r == '\n' {
			return ' '
		}
		if r == '\t' {
			return r
		}
		if textsafe.IsUnsafe(r) {
			return -1
		}
		return r
	}, s)
}
