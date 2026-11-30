// Package scrubnames pins each scrub name a foreign callee may carry, one per line.
package scrubnames

import (
	"net/http"

	"scrublib"
)

func names(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-A", scrublib.ScrubValue(r.URL.Path))
	w.Header().Set("X-B", scrublib.SanitizeValue(r.URL.Path))
	w.Header().Set("X-C", scrublib.EscapeValue(r.URL.Path))
	w.Header().Set("X-D", scrublib.QuoteValue(r.URL.Path))
	w.Header().Set("X-E", scrublib.RedactValue(r.URL.Path))
	w.Header().Set("X-F", scrublib.EncodeValue(r.URL.Path))
	w.Header().Set("X-G", scrublib.CleanValue(r.URL.Path)) // want `controlbytes: request-derived value reaches http.Header.Set/Add unscrubbed`
}
