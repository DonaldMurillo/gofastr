package a

import (
	"fmt"
	"net/url"
	"strings"
)

// helper shape: patternWith encodes carry internally and returns it
// joined with its tail argument.
func patternWith(carry url.Values, tail string) string {
	enc := carry.Encode()
	if enc == "" {
		return "?" + tail
	}
	return "?" + enc + "&" + tail
}

// helper taint reaching a sink through a local variable.
func sinkViaHelper(v url.Values, key string) string {
	pattern := patternWith(v, "sort=%s&dir=%s")
	return fmt.Sprintf(pattern, key, "asc") // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

func sinkDirect(v url.Values) string {
	return fmt.Sprintf(v.Encode(), 1) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

func sinkViaConcat(v url.Values) string {
	href := "?" + v.Encode() + "&p=%d"
	return fmt.Sprintf(href, 2) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

func sinkQueryEscape(q string) string {
	p := "q=" + url.QueryEscape(q) + "&x=%s"
	return fmt.Sprintf(p, "y") // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

func sinkBuilder(q string) string {
	var carry strings.Builder
	carry.WriteString(url.QueryEscape(q))
	return fmt.Sprintf("?"+carry.String()+"&p=%d", 2) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

// builder called with verb literals, no fmt sink: quiet.
func buildOnly(v url.Values) string {
	return patternWith(v, "p=%d")
}

type cfg struct{ Href string }

// handed-onward pattern with no fmt sink: quiet (consumer may use strings.Replace).
func buildField(q string) cfg {
	var carry strings.Builder
	carry.WriteString(url.QueryEscape(q))
	return cfg{Href: "?" + carry.String() + "&p=%d"}
}
