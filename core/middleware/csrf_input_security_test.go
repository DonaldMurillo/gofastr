package middleware

import (
	"io"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestCSRFHiddenInputEscapesToken(t *testing.T) {
	if got := CSRFHiddenInput(""); got != "" {
		t.Fatalf("an empty token rendered %q", got)
	}
	for _, token := range []string{`" onclick="alert(1)`, `'><script>alert(2)</script>&`, "m1.abc"} {
		markup := CSRFHiddenInput(token)
		parser := html.NewTokenizer(strings.NewReader(markup))
		if parser.Next() != html.StartTagToken {
			t.Fatalf("expected hidden input: %s", markup)
		}
		input := parser.Token()
		attributes := map[string]string{}
		for _, attribute := range input.Attr {
			attributes[attribute.Key] = attribute.Val
		}
		if input.Data != "input" || len(input.Attr) != 3 || attributes["type"] != "hidden" ||
			attributes["name"] != CSRFFormField || attributes["value"] != token {
			t.Fatalf("token escaped its value attribute: %+v", input)
		}
		if parser.Next() != html.ErrorToken || parser.Err() != io.EOF {
			t.Fatalf("extra markup after hidden input: %s", markup)
		}
	}
}
