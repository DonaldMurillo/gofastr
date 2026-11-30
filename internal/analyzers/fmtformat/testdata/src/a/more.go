package a

import "net/url"

// A returned pattern carries the escapes to whoever formats it.
func returnedPattern(q string) string {
	return "?q=" + url.QueryEscape(q) + "&sort=%s" // want `fmtformat: URL-encoded value concatenated with fmt verbs into a handed-onward pattern`
}

// A doubled percent is no verb: quiet.
func doubledPercent(q string) string {
	return "?q=" + url.QueryEscape(q) + "&n=%%d"
}
