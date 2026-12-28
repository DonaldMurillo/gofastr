package logsink

import (
	"cleanlib"
	"log/slog"
	"net/http"
	"strings"
)

// A package-level func literal is a function body like any other.
var handlerTable = func(w http.ResponseWriter, r *http.Request) {
	slog.Info("hit", "path", r.URL.Path) // want `controlbytes: request-derived value reaches`
}

// A foreign callee whose only scrub word is "clean" clears nothing.
func foreignClean(r *http.Request) {
	slog.String("path", cleanlib.CleanName(r.URL.Path)) // want `controlbytes: request-derived value reaches slog.String/slog.Any unscrubbed`
}

func sanitizeEncode(s string) string { return strings.ReplaceAll(s, "\n", `\n`) }

// An escaper never empties a non-empty value, even when its name also
// says sanitize.
func escapedField(b *strings.Builder, v string) {
	if v != "" {
		b.WriteString(sanitizeEncode(v))
	}
}
