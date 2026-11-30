// Package panicstack cuts a stack taken while a panic unwinds down to
// the frames that say where it happened.
package panicstack

import "strings"

// Origin returns stack from the function that panicked on, or the whole
// stack when it holds no panic frame.
func Origin(stack string) string {
	i := strings.LastIndex(stack, "\npanic(")
	if i < 0 {
		return stack
	}
	rest := stack[i+1:]
	for range 2 {
		nl := strings.IndexByte(rest, '\n')
		if nl < 0 {
			return stack
		}
		rest = rest[nl+1:]
	}
	if rest == "" {
		return stack
	}
	return rest
}
