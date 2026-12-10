// Package panicstack cuts a stack taken while a panic unwinds down to
// the frames that say where it happened.
package panicstack

import "github.com/DonaldMurillo/gofastr/core/textsafe"

// Origin returns stack from the function that panicked on, or the whole
// stack when it holds no panic frame.
func Origin(stack string) string {
	return textsafe.PanicOrigin(stack)
}
