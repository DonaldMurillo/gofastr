package a

import (
	"net/http"
	"strings"
)

func inTest(h http.Header) bool { return strings.Contains(h.Get("Connection"), "upgrade") }
