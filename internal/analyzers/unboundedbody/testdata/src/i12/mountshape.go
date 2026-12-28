package i12

import (
	"io"
	"net/http"
)

// Each middleware below caps a body but breaks one structural rule of
// mount credit, so the handler mounted only under it reports.
func MountShapes() []http.Handler {
	return []http.Handler{
		limitClone(http.HandlerFunc(cloneRead)),
		limitWrappedWriter(http.HandlerFunc(wrappedWriterRead)),
		limitNilWriter(http.HandlerFunc(nilWriterRead)),
		limitOtherTarget(http.HandlerFunc(otherTargetRead)),
		limitTwice(http.HandlerFunc(twiceRead)),
		limitDeadCode(http.HandlerFunc(deadCodeRead)),
		limitOtherSource(http.HandlerFunc(otherSourceRead)),
		limitCloneSource(http.HandlerFunc(cloneSourceRead)),
	}
}

// The dispatched request is a clone, not the handler's own parameter.
func limitClone(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.Body = http.MaxBytesReader(w, r2.Body, maxBody)
		next.ServeHTTP(w, r2)
	})
}

func cloneRead(w http.ResponseWriter, r *http.Request) {
	_, _ = io.ReadAll(r.Body) // want `reads an inbound request body with no size cap`
}

type countingWriter struct{ http.ResponseWriter }

// The writer handed to ServeHTTP is not the handler's own writer.
func limitWrappedWriter(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cw := &countingWriter{w}
		r.Body = http.MaxBytesReader(cw, r.Body, maxBody)
		next.ServeHTTP(cw, r)
	})
}

func wrappedWriterRead(w http.ResponseWriter, r *http.Request) {
	_, _ = io.ReadAll(r.Body) // want `reads an inbound request body with no size cap`
}

// The cap is built with another writer than the one dispatched.
func limitNilWriter(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(nil, r.Body, maxBody)
		next.ServeHTTP(w, r)
	})
}

func nilWriterRead(w http.ResponseWriter, r *http.Request) {
	_, _ = io.ReadAll(r.Body) // want `reads an inbound request body with no size cap`
}

// The capped reader lands on r2 while r is dispatched uncapped.
func limitOtherTarget(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r)
	})
}

func otherTargetRead(w http.ResponseWriter, r *http.Request) {
	_, _ = io.ReadAll(r.Body) // want `reads an inbound request body with no size cap`
}

// next is dispatched twice; the first dispatch is uncapped.
func limitTwice(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Skip") != "" {
			next.ServeHTTP(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r)
	})
}

func twiceRead(w http.ResponseWriter, r *http.Request) {
	_, _ = io.ReadAll(r.Body) // want `reads an inbound request body with no size cap`
}

// The middleware body holds more than its one return statement.
func limitDeadCode(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r)
	})
	return next
}

func deadCodeRead(w http.ResponseWriter, r *http.Request) {
	_, _ = io.ReadAll(r.Body) // want `reads an inbound request body with no size cap`
}

// The cap reads from a wrapper around the body, not the handler's own
// r.Body.
func limitOtherSource(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, io.NopCloser(r.Body), maxBody)
		next.ServeHTTP(w, r)
	})
}

func otherSourceRead(w http.ResponseWriter, r *http.Request) {
	_, _ = io.ReadAll(r.Body) // want `reads an inbound request body with no size cap`
}

// The cap reads another request's body.
func limitCloneSource(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r.Body = http.MaxBytesReader(w, r2.Body, maxBody)
		next.ServeHTTP(w, r)
	})
}

func cloneSourceRead(w http.ResponseWriter, r *http.Request) {
	_, _ = io.ReadAll(r.Body) // want `reads an inbound request body with no size cap`
}
