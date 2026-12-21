package queue

import (
	"context"
	"fmt"
	"log/slog"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/core/tracing"
)

// captureTraceParent validates and canonicalizes any caller-supplied
// job.TraceParent (clearing malformed values) and otherwise stamps it from
// ctx's active span.
func captureTraceParent(ctx context.Context, job *Job) {
	if job.TraceParent != "" {
		link, ok := producerSpanLink(job.TraceParent)
		if !ok {
			job.TraceParent = ""
			return
		}
		carrier := propagation.MapCarrier{}
		propagation.TraceContext{}.Inject(trace.ContextWithSpanContext(context.Background(), link.SpanContext), carrier)
		job.TraceParent = carrier.Get("traceparent")
		return
	}
	if ctx == nil {
		return
	}
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return
	}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	job.TraceParent = carrier.Get("traceparent")
}

func producerSpanLink(traceParent string) (trace.Link, bool) {
	if traceParent == "" {
		return trace.Link{}, false
	}
	extracted := propagation.TraceContext{}.Extract(context.Background(), propagation.MapCarrier{"traceparent": traceParent})
	sc := trace.SpanContextFromContext(extracted)
	if !sc.IsValid() {
		return trace.Link{}, false
	}
	return trace.Link{SpanContext: sc}, true
}

func invokeRecovering(ctx context.Context, log *slog.Logger, h Handler, job Job) (err error) {
	jobType := textsafe.ScrubControlBytes(job.Type)
	opts := []trace.SpanStartOption{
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
	}
	if link, ok := producerSpanLink(job.TraceParent); ok {
		opts = append(opts, trace.WithLinks(link), trace.WithAttributes(
			attribute.String("gofastr.queue.producer_trace_id", link.SpanContext.TraceID().String()),
		))
	}
	ctx, span := otel.Tracer("github.com/DonaldMurillo/gofastr/battery/queue").Start(ctx, "process "+jobType, opts...)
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
