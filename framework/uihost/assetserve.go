package uihost

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	corestatic "github.com/DonaldMurillo/gofastr/core/static"
)

func setTextHeaders(w http.ResponseWriter, contentType, cacheControl string) {
	w.Header().Set("Content-Type", contentType)
	if cacheControl != "" {
		w.Header().Set("Cache-Control", cacheControl)
	}
}

func writeText(w http.ResponseWriter, contentType, cacheControl, body string) {
	setTextHeaders(w, contentType, cacheControl)
	_, _ = io.WriteString(w, body)
}

func writeBytes(w http.ResponseWriter, contentType, cacheControl string, body []byte) {
	setTextHeaders(w, contentType, cacheControl)
	_, _ = w.Write(body)
}

func writeInternalErr(w http.ResponseWriter, r *http.Request) {
	i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
}

func writeProblem(w http.ResponseWriter, r *http.Request, status int, title, detail i18n.Phrase) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(newProblem(r.Context(), status, title, detail))
}

func (ds *UIHost) appName() string {
	if ds.App != nil && ds.App.Name != "" {
		return ds.App.Name
	}
	return "GoFastr"
}

func serveVersionedText(w http.ResponseWriter, r *http.Request, contentType, body, hash string, private bool) {
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("X-Content-Type-Options", "nosniff")

	etag := ""
	if hash != "" {
		etag = `"` + hash + `"`
		h.Set("ETag", etag)
	}

	if private {
		h.Set("Cache-Control", "private, no-cache")
	} else if hash != "" && r.URL.Query().Get("v") == hash {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}

	if etag != "" && corestatic.IfNoneMatch(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte(body))
}

// ScriptHandler serves js with a strong ETag, caching it immutably when
// the request's ?v= matches its content hash (the URL ScriptURL builds).
func ScriptHandler(js []byte) http.Handler {
	body := string(js)
	hash := hashStrings(body)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveVersionedText(w, r, "application/javascript; charset=utf-8", body, hash, false)
	})
}

// ScriptURL returns path plus "?v=" and the content hash of js, the URL to
// register for a script ScriptHandler serves.
func ScriptURL(path string, js []byte) string {
	return path + "?v=" + hashStrings(string(js))
}
