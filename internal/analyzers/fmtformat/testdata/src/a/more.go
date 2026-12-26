package a

import "net/url"

// A returned pattern with no fmt sink is quiet (consumer may replace without fmt).
func returnedPattern(q string) string {
	return "?q=" + url.QueryEscape(q) + "&sort=%s"
}

// A doubled percent is no verb: quiet.
func doubledPercent(q string) string {
	return "?q=" + url.QueryEscape(q) + "&n=%%d"
}
