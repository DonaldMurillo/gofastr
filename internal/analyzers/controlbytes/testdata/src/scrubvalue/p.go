package scrubvalue

import (
	"log/slog"
	"net/http"
	"strings"
)

var scrubLine = strings.NewReplacer("\r", "", "\n", "").Replace

type S struct{ sanitize func(string) string }

type Quoted string

func A(w http.ResponseWriter, r *http.Request) {
	slog.Info("req", "path", scrubLine(r.URL.Path)) // package func var
}

func (s *S) B(w http.ResponseWriter, r *http.Request) {
	slog.Info("req", "path", s.sanitize(r.URL.Path)) // func field
}

func C(w http.ResponseWriter, r *http.Request) {
	redact := func(s string) string {
		return strings.Map(func(c rune) rune {
			if c < 0x20 || c == 0x7f {
				return -1
			}
			return c
		}, s)
	}
	slog.Info("req", "path", redact(r.URL.Path)) // local closure
}

func D(escape func(string) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		slog.Info("req", "path", escape(r.URL.Path)) // func parameter
	}
}

func E(w http.ResponseWriter, r *http.Request) {
	slog.Info("req", "path", Quoted(r.URL.Path)) // conversion
	slog.Info("req", "path", r.URL.Path)         // want `request-derived value reaches slog`
}
