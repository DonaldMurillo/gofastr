package main

import (
	"context"
	"io"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/handler"
)

// A Before* hook can refuse a write, but every refusal is answered 400. These
// few lines turn a refusal the hook marked with forbid into a 403.

type forbiddenKey struct{}

type refusal struct{ err *handler.Error }

// forbid marks the request as refused for its role and returns err for the hook.
func forbid(ctx context.Context, err *handler.Error) error {
	if r, ok := ctx.Value(forbiddenKey{}).(*refusal); ok {
		r.err = err
	}
	return err
}

type refusalWriter struct {
	http.ResponseWriter
	refusal *refusal
}

func (w refusalWriter) WriteHeader(status int) {
	if w.refusal.err == nil {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w refusalWriter) Write(b []byte) (int, error) {
	if w.refusal.err != nil {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

func (w refusalWriter) ReadFrom(src io.Reader) (int64, error) {
	if w.refusal.err != nil {
		return io.Copy(io.Discard, src)
	}
	return io.Copy(w.ResponseWriter, src)
}

func (w refusalWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func forbiddenRefusals(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch && r.Method != http.MethodPut {
			next.ServeHTTP(w, r)
			return
		}
		marked := &refusal{}
		ctx := context.WithValue(r.Context(), forbiddenKey{}, marked)
		next.ServeHTTP(refusalWriter{w, marked}, r.WithContext(ctx))
		if marked.err != nil {
			handler.WriteError(w, r, marked.err)
		}
	})
}
