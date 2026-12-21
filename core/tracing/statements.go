package tracing

import (
	"context"
	"time"
)

// Statement is one SQL statement a traced connection ran, as its caller wrote it, literals included.
type Statement struct {
	Query    string
	Duration time.Duration
	Err      error
}

type statementKey struct{}

// WithStatements returns ctx whose statements on a traced connection are each passed to fn after they ran, with or
// without a TracerProvider. Keep the text off anything that leaves the machine. fn may be called from several goroutines at once.
func WithStatements(ctx context.Context, fn func(Statement)) context.Context {
	return context.WithValue(ctx, statementKey{}, fn)
}

func (c *tracedConn) tell(ctx context.Context, query string, start time.Time, err error) {
	if fn, ok := ctx.Value(statementKey{}).(func(Statement)); ok && fn != nil {
		fn(Statement{Query: query, Duration: time.Since(start), Err: err})
	}
}
