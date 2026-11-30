// Package scrublib holds foreign callees that the analyzer trusts by name alone.
package scrublib

func ScrubValue(s string) string    { return s }
func SanitizeValue(s string) string { return s }
func EscapeValue(s string) string   { return s }
func QuoteValue(s string) string    { return s }
func RedactValue(s string) string   { return s }
func EncodeValue(s string) string   { return s }
func CleanValue(s string) string    { return s }
