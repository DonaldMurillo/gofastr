package auth

import (
	"errors"
	"io"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/internal/httpwrite"
)

func withheldCookieArrival(r *http.Request, cookie string) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	h := r.Header
	switch h.Get("Sec-Fetch-Dest") {
	case "document":
	case "empty": // a visit a service worker sends on; a page cannot fetch in navigate mode
	default:
		return false
	}
	return handler.IsCrossSiteRequest(r) && h.Get("Sec-Fetch-Mode") == "navigate" && len(r.CookiesNamed(cookie)) == 0
}

type arrivalHopWriter struct {
	http.ResponseWriter
	r       *http.Request
	pages   Pages
	target  string
	refused func() bool
	wrote   bool
	hopped  bool
}

func (w *arrivalHopWriter) WriteHeader(code int) {
	if w.hopped {
		return
	}
	if w.wrote || code < 200 {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.wrote = true
	if code != http.StatusUnauthorized && !(isRedirectStatus(code) && w.refused()) {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.hopped = true
	h := w.Header()
	for _, k := range []string{"Location", "Content-Type", "Content-Length", "Content-Encoding", "Www-Authenticate"} {
		h.Del(k)
	}
	writeSameSiteHop(w.ResponseWriter, w.r, w.pages, w.target, sessionHopTitle)
}

func (w *arrivalHopWriter) Write(p []byte) (int, error) {
	if w.hopped {
		return len(p), nil
	}
	w.wrote = true
	return w.ResponseWriter.Write(p)
}

func (w *arrivalHopWriter) WriteString(s string) (int, error) {
	if w.hopped {
		return len(s), nil
	}
	w.wrote = true
	return io.WriteString(w.ResponseWriter, s)
}

func (w *arrivalHopWriter) WritePrecompressedDeflate(flateBytes []byte, rawCRC uint32, raw string) (int, error) {
	if w.hopped {
		return len(raw), nil
	}
	w.wrote = true
	return httpwrite.WritePrecompressedDeflate(w.ResponseWriter, flateBytes, rawCRC, raw)
}

func (w *arrivalHopWriter) ReadFrom(src io.Reader) (int64, error) {
	if w.hopped {
		return io.Copy(io.Discard, src)
	}
	w.wrote = true
	return io.Copy(w.ResponseWriter, src)
}

func (w *arrivalHopWriter) Flush() { _ = w.FlushError() }

func (w *arrivalHopWriter) FlushError() error {
	if w.hopped {
		return nil
	}
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if !errors.Is(err, http.ErrNotSupported) {
		w.wrote = true
	}
	return err
}

func (w *arrivalHopWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func isRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}
