package uihost

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

func writeDocumentRedirect(w http.ResponseWriter, target string) bool {
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Gofastr-Document", scrubCtl(escapeRedirectLocation(target)))
	w.WriteHeader(http.StatusOK)
	return true
}

func escapeRedirectLocation(s string) string {
	return escapeNonASCII(strings.ReplaceAll(s, " ", "%20"))
}

func escapeNonASCII(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 0x80 {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func escapeLayerKey(s string) string {
	if !strings.ContainsFunc(s, func(character rune) bool {
		return character < 0x20 || character == 0x7f || character == '%' || character >= 0x80
	}) {
		return s
	}
	var encoded strings.Builder
	for index := range len(s) {
		character := s[index]
		if character < 0x20 || character == 0x7f || character == '%' || character >= 0x80 {
			fmt.Fprintf(&encoded, "%%%02X", character)
		} else {
			encoded.WriteByte(character)
		}
	}
	return encoded.String()
}

func scriptFetch(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Mode") {
	case "cors", "same-origin":
		return true
	}
	return false
}
