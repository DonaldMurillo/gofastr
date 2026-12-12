package queue

import (
	"context"
	"fmt"
	"log/slog"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/core/tracing"
)

func invokeRecovering(ctx context.Context, log *slog.Logger, h Handler, job Job) (err error) {
	jobType := textsafe.ScrubControlBytes(job.Type)
	ctx, span := otel.Tracer("github.com/DonaldMurillo/gofastr/battery/queue").Start(ctx, "process "+jobType,
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithNewRoot(),
		trace.WithAttributes(
			attribute.String("messaging.system", "gofastr"),
			attribute.String("messaging.operation.type", "process"),
			attribute.String("messaging.destination.name", jobType),
			attribute.String("messaging.message.id", textsafe.ScrubControlBytes(job.ID)),
			attribute.String("gofastr.queue.lane", textsafe.ScrubControlBytes(job.Lane)),
			attribute.Int("gofastr.queue.attempts", job.Attempts),
		),
	)
	defer func() {
		if r := recover(); r != nil {
			textsafe.LogRecovered(ctx, log, "queue: job handler panicked", r, nil,
				"job_type", jobType,
				"job_id", textsafe.ScrubControlBytes(job.ID),
			)
			err = fmt.Errorf("queue: handler for %q panicked (%T)", jobType, r)
			span.SetAttributes(attribute.String("error.type", tracing.ErrorTypePanic))
			span.SetStatus(codes.Error, "")
		} else if err != nil {
			span.SetAttributes(attribute.String("error.type", tracing.ErrorType(err)))
			span.SetStatus(codes.Error, "")
		}
		span.End()
	}()
	return h(ctx, job)
}

func scrubErr(err error) string {
	if err == nil {
		return ""
	}
	return textsafe.ScrubControlBytes(err.Error())
}
