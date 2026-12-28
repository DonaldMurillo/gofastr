// check-csp:ignore-file

package mcp

import (
	"fmt"
	"strings"
)

const defaultWidgetRootID = "app"

// WidgetDocument is an MCP App widget's markup and code; HTML assembles it into the single-file document AppConfig.HTML wants, with the widget client inlined.
type WidgetDocument struct {
	// Title is the document title (escaped).
	Title string
	// Lang is the <html lang> value (escaped); default "en".
	Lang string
	// RootID is the id of the element wrapping Body (escaped); default "app".
	RootID string
	// Body is the author's markup, inserted verbatim.
	Body string
	// Script is the author's JavaScript, inserted verbatim after the widget client; it must not contain "</script" or "<!--".
	Script string
}

// widgetTextReplacer matches html/template's HTML text and quoted-attribute
// escaping (including NUL replacement and '+' escaping) without pulling
// text/template and reflect.Value.MethodByName into every binary.
var widgetTextReplacer = strings.NewReplacer(
	"\x00", "\uFFFD",
	`"`, "&#34;",
	"&", "&amp;",
	"'", "&#39;",
	"+", "&#43;",
	"<", "&lt;",
	">", "&gt;",
)

func inlineScriptHazard(js string) (seq string, at int) {
	for i := range len(js) {
		if js[i] != '<' {
			continue
		}
		if rest := js[i:]; strings.HasPrefix(rest, "<!--") {
			return "<!--", i
		} else if len(rest) >= len("</script") && strings.EqualFold(rest[:len("</script")], "</script") {
			return rest[:len("</script")], i
		}
	}
	return "", -1
}

// HTML returns the assembled document, or an error when Body and Script are both empty or Script holds "</script" or "<!--".
func (d WidgetDocument) HTML() (string, error) {
	if strings.TrimSpace(d.Body) == "" && strings.TrimSpace(d.Script) == "" {
		return "", fmt.Errorf("mcp: widget document needs a Body, a Script, or both")
	}
	switch seq, at := inlineScriptHazard(d.Script); seq {
	case "":
	case "<!--":
		return "", fmt.Errorf("mcp: widget Script contains \"<!--\" at offset %d: it can put the HTML parser into a state where the closing script tag no longer closes; write it as \"<\\!--\" inside string literals", at)
	default:
		return "", fmt.Errorf("mcp: widget Script contains %q at offset %d: that sequence terminates the inline script element; write it as \"<\\/script>\" inside string literals", seq, at)
	}
	client := string(widgetClientJSBytes)
	if seq, at := inlineScriptHazard(client); seq != "" {
		return "", fmt.Errorf("mcp: the widget client contains %q at offset %d and cannot be inlined", seq, at)
	}

	lang := d.Lang
	if lang == "" {
		lang = "en"
	}
	rootID := d.RootID
	if rootID == "" {
		rootID = defaultWidgetRootID
	}

	var b strings.Builder
	b.Grow(len(d.Body) + len(client) + len(d.Script) + len(d.Title) + len(lang) + len(rootID) + 256)
	b.WriteString("<!DOCTYPE html>\n<html lang=\"")
	b.WriteString(widgetTextReplacer.Replace(lang))
	b.WriteString("\">\n<head>\n<meta charset=\"utf-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>")
	b.WriteString(widgetTextReplacer.Replace(d.Title))
	b.WriteString("</title>\n</head>\n<body>\n<div id=\"")
	b.WriteString(widgetTextReplacer.Replace(rootID))
	b.WriteString("\">")
	b.WriteString(d.Body)
	b.WriteString("</div>\n<script>")
	b.WriteString(client)
	b.WriteString("</script>\n<script>\n")
	b.WriteString(d.Script)
	b.WriteString("\n</script>\n</body>\n</html>\n")
	return b.String(), nil
}
