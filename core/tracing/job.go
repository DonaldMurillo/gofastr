package tracing

import (
	"context"
	"runtime/debug"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/panicstack"
)

const maxJobStackLen = 8 << 10

// Job runs fn inside a root span named name, failed with fn's error type or
// with error.type=panic and the panicking function's stack; the panic goes on
// to the caller.
func Job(ctx context.Context, name string, fn func(context.Context) error) (err error) {
	ctx, span := tracer().Start(ctx, textsafe.ScrubControlBytes(name),
		trace.WithSpanKind(trace.SpanKindInternal), trace.WithNewRoot())
	defer func() {
		if r := recover(); r != nil {
			span.SetStatus(codes.Error, "")
			span.SetAttributes(
				attribute.String("error.type", ErrorTypePanic),
				attribute.String("exception.stacktrace", textsafe.Truncate(panicstack.Origin(string(debug.Stack())), maxJobStackLen)),
			)
			span.End()
			panic(r)
		}
		if err != nil {
			span.SetAttributes(attribute.String("error.type", ErrorType(err)))
			span.SetStatus(codes.Error, "")
		}
		span.End()
	}()
	return fn(ctx)
}
