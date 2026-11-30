package shapes

import (
	"bytes"
	"fmt"
	"net/http"
)

func writes(w http.ResponseWriter, b *bytes.Buffer) {
	w.WriteHeader(200)      // want `response write`
	w.Write(nil)            // want `response write`
	http.Error(w, "x", 500) // want `response write`
	fmt.Fprintf(w, "x")     // want `response write`
	b.Write(nil)
	fmt.Fprintf(b, "x")
}
