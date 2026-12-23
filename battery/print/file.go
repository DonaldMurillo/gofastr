package print

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

type fileKey struct{}

// File renders a document as one HTML page that opens without the app, for a download or a mail: its
// styles are inside, and it does not open the print dialog. The reader is the one in ctx, and the
// document's access policy decides as it does for the page. It answers ErrNotFound and ErrForbidden.
func (b *Battery) File(ctx context.Context, docName string, params map[string]string) (string, error) {
	doc, ok := b.byName[docName]
	if !ok || b.handler == nil {
		return "", ErrNotFound
	}
	css := ""
	if b.cfg.AppCSSURL != "" {
		var err error
		if css, err = b.fetch(ctx, b.cfg.AppCSSURL); err != nil {
			return "", fmt.Errorf("print: the app's stylesheet: %w", err)
		}
	}
	return b.fetch(context.WithValue(ctx, fileKey{}, css), b.path(doc, params))
}

// fetch reads a page of the app without a listener.
func (b *Battery) fetch(ctx context.Context, path string) (string, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, path, http.NoBody)
	if err != nil {
		return "", err
	}
	w := &page{head: http.Header{}, code: http.StatusOK}
	b.handler.ServeHTTP(w, r)
	switch w.code {
	case http.StatusOK:
		return w.String(), nil
	case http.StatusNotFound:
		return "", ErrNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return "", ErrForbidden
	}
	return "", errors.New("print: " + http.StatusText(w.code))
}

func (b *Battery) path(doc *Document, params map[string]string) string {
	path := doc.Path
	for k, v := range params {
		path = strings.ReplaceAll(path, "{"+k+"}", url.PathEscape(v))
	}
	return b.cfg.PathPrefix + path
}

type page struct {
	bytes.Buffer
	head http.Header
	code int
}

func (p *page) Header() http.Header  { return p.head }
func (p *page) WriteHeader(code int) { p.code = code }
