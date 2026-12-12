package upload

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

func scriptableHead(ct string) bool {
	switch MediaType(ct) {
	case "text/html",
		"application/xhtml+xml",
		"image/svg+xml",
		"text/xml",
		"application/xml",
		"text/xsl",
		"application/xslt+xml",
		"application/zip",
		"application/x-gzip",
		"application/x-rar-compressed",
		"application/wasm",
		"application/postscript":
		return true
	}
	ct = strings.ToLower(ct)
	return strings.HasPrefix(ct, "application/xhtml") ||
		strings.HasPrefix(ct, "image/svg") ||
		strings.HasPrefix(ct, "application/xslt")
}

func scriptableBytes(head []byte) bool {
	if isExecutableMagic(head) {
		return true
	}
	trimmed := bytes.TrimPrefix(head, []byte{0xEF, 0xBB, 0xBF})
	trimmed = bytes.TrimLeft(trimmed, " \t\r\n\f\v")
	return len(trimmed) >= 4 && strings.EqualFold(string(trimmed[:4]), "<svg")
}

func isExecutableMagic(head []byte) bool {
	if len(head) >= 2 && head[0] == 'M' && head[1] == 'Z' {
		return true
	}
	if len(head) >= 4 && head[0] == 0x7f && head[1] == 'E' && head[2] == 'L' && head[3] == 'F' {
		return true
	}
	if len(head) < 4 {
		return false
	}
	m := uint32(head[0])<<24 | uint32(head[1])<<16 | uint32(head[2])<<8 | uint32(head[3])
	switch m {
	case 0xfeedface, 0xfeedfacf, 0xcefaedfe, 0xcffaedfe, 0xcafebabe, 0xbebafeca:
		return true
	}
	return false
}

func scriptableExt(key string) bool {
	e := ext(strings.TrimRight(key, " ."))
	if dangerousExecExts[e] {
		return true
	}
	switch e {
	case "xml", "xsl", "xslt", "shtml", "shtm", "xht", "mhtml", "mht", "svgz",
		"ps1", "jar", "msi", "zip", "gz", "rar":
		return true
	}
	return false
}

// ServeHandler streams the object under r.PathValue("key") (or the URL
// path) to GET and HEAD with a sniffed Content-Type and nosniff, sends
// HTML, XHTML, SVG, XML and XSLT as an octet-stream attachment, and
// answers Range when storage is a RangeGetter.
func ServeHandler(storage Storage) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			i18n.HTTPError(w, r, http.StatusMethodNotAllowed, i18n.StatusPhrase(http.StatusMethodNotAllowed))
			return
		}

		key := r.PathValue("key")
		if key == "" {
			key = strings.TrimPrefix(r.URL.Path, "/")
		}

		if rg, ok := storage.(RangeGetter); ok {
			rs, err := rg.GetRange(r.Context(), key)
			if err != nil {
				serveStoreError(w, r, err)
				return
			}
			defer rs.Close()
			serveSeekable(w, r, key, rs)
			return
		}

		rc, err := storage.Get(r.Context(), key)
		if err != nil {
			serveStoreError(w, r, err)
			return
		}
		defer rc.Close()
		serveStream(w, r, key, rc)
	}
}

func serveStream(w http.ResponseWriter, r *http.Request, key string, rc io.Reader) {
	head := make([]byte, 512)
	n, readErr := io.ReadFull(rc, head)
	if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	head = head[:n]

	setServeHeaders(w, key, head)

	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}

	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, io.MultiReader(bytes.NewReader(head), rc))
}

func serveSeekable(w http.ResponseWriter, r *http.Request, key string, rs io.ReadSeeker) {
	head := make([]byte, 512)
	n, readErr := io.ReadFull(rs, head)
	if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}

	setServeHeaders(w, key, head[:n])

	http.ServeContent(w, r, "", time.Time{}, rs)
}

func setServeHeaders(w http.ResponseWriter, key string, head []byte) {
	contentType := http.DetectContentType(head)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if scriptableHead(contentType) || scriptableBytes(head) || scriptableExt(key) {
		contentType = "application/octet-stream"
		w.Header().Set("Content-Disposition", "attachment")
	}
	w.Header().Set("Content-Type", contentType)
}

func serveStoreError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		i18n.HTTPError(w, r, http.StatusNotFound, i18n.StatusPhrase(http.StatusNotFound))
	case errors.Is(err, ErrInvalidKey):
		i18n.HTTPError(w, r, http.StatusBadRequest, reasonInvalidKey)
	default:
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
	}
}
