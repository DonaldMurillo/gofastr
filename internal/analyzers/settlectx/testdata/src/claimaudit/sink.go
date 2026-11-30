package claimaudit

import (
	"context"
	"net/http"
)

// A *Sink interface is an audit sink whatever its method is called.
type TrailSink interface {
	Write(ctx context.Context, line string) error
}

type trail struct {
	sink  TrailSink
	store Store
}

func (t *trail) rename(w http.ResponseWriter, r *http.Request) {
	_ = t.store.UpdateRole(r.Context(), "u", "renamed")
	_ = t.sink.Write(r.Context(), "renamed") // want `Write writes the audit event on the request's context after the change on line 19`
}
