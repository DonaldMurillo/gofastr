// Package httpwrite provides internal response-writer helpers for precompressed deflate and body size hints.
package httpwrite

import (
	"io"
	"net/http"
)

type PrecompressedFlateWriter interface {
	WritePrecompressedDeflate(flateBytes []byte, rawCRC uint32, raw string) (int, error)
}

func WritePrecompressedDeflate(w io.Writer, flateBytes []byte, rawCRC uint32, raw string) (int, error) {
	if pw, ok := w.(PrecompressedFlateWriter); ok && len(flateBytes) > 0 {
		return pw.WritePrecompressedDeflate(flateBytes, rawCRC, raw)
	}
	return io.WriteString(w, raw)
}

type PrecompressedFlateProbe interface {
	AcceptsPrecompressedDeflate() bool
}

func AcceptsPrecompressedDeflate(w io.Writer) bool {
	for w != nil {
		if p, ok := w.(PrecompressedFlateProbe); ok {
			return p.AcceptsPrecompressedDeflate()
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			_, ok = w.(PrecompressedFlateWriter)
			return ok
		}
		w = u.Unwrap()
	}
	return false
}

type BodySizeHinter interface {
	HintBodySize(n int)
}

func HintBodySize(w io.Writer, n int) {
	if n <= 0 {
		return
	}
	for w != nil {
		if h, ok := w.(BodySizeHinter); ok {
			h.HintBodySize(n)
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}
