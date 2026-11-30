// Package otelspan feeds finished OpenTelemetry spans to a
// telemetry.Collector:
//
//	sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(otelspan.New(collector)))
package otelspan

import (
	"context"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/DonaldMurillo/gofastr/internal/telemetry"
)

// Processor is an sdktrace.SpanProcessor that hands every finished span
// to the collector.
type Processor struct {
	c     *telemetry.Collector
	quiet []string
}

// New returns a processor writing to c. A request whose path starts
// with one of quietPrefixes is kept only when it fails or is slow.
func New(c *telemetry.Collector, quietPrefixes ...string) *Processor {
	return &Processor{c: c, quiet: slices.Clone(quietPrefixes)}
}

// OnStart does nothing.
func (*Processor) OnStart(context.Context, sdktrace.ReadWriteSpan) {}

// OnEnd hands the span to the collector.
func (p *Processor) OnEnd(s sdktrace.ReadOnlySpan) {
	sc, parent := s.SpanContext(), s.Parent()
	e := telemetry.SpanEnd{
		TraceID: sc.TraceID().String(),
		Start:   s.StartTime(),
		Root:    !parent.IsValid() || parent.IsRemote(),
		Error:   s.Status().Code == codes.Error,
		Route:   s.Name(),
		Span: telemetry.Span{
			SpanID: sc.SpanID().String(),
			Name:   s.Name(),
			Dur:    s.EndTime().Sub(s.StartTime()),
		},
	}
	if parent.IsValid() {
		e.Span.ParentID = parent.SpanID().String()
	}
	if e.Error {
		e.Err = s.Status().Description
		for _, ev := range s.Events() {
			if e.Err != "" {
				break
			}
			for _, kv := range ev.Attributes {
				if ev.Name == "exception" && kv.Key == "exception.message" {
					e.Err = kv.Value.AsString()
				}
			}
		}
		for _, ev := range s.Events() {
			for _, kv := range ev.Attributes {
				if ev.Name == "exception" && kv.Key == "exception.stacktrace" && e.Stack == "" {
					e.Stack = kv.Value.AsString()
				}
			}
		}
	}
	attrs := s.Attributes()
	e.Span.Attrs = make([]telemetry.Attr, 0, len(attrs))
	var method, route string
	for _, kv := range attrs {
		switch kv.Key {
		case "http.status_code", "http.response.status_code":
			e.Status = int(kv.Value.AsInt64())
		case "http.method", "http.request.method":
			method = kv.Value.AsString()
		case "http.route":
			route = kv.Value.AsString()
		case "http.target", "url.path":
			e.Path = kv.Value.AsString()
		case "exception.stacktrace":
			e.Stack = kv.Value.AsString()
			continue
		}
		e.Span.Attrs = append(e.Span.Attrs, telemetry.Attr{Key: string(kv.Key), Value: kv.Value.Emit()})
	}
	if route != "" {
		e.Route = route
		if method != "" && !strings.Contains(route, " ") {
			e.Route = method + " " + route
		}
		e.Route = readableRoute(e.Route)
	}
	e.Stray = e.Root && s.SpanKind() == trace.SpanKindClient
	e.Job = s.SpanKind() != trace.SpanKindServer
	e.Quiet = e.Root && slices.ContainsFunc(p.quiet, func(prefix string) bool { return telemetry.Under(e.Path, prefix) })
	p.c.SpanEnded(e)
}

// Shutdown has nothing to flush.
func (*Processor) Shutdown(context.Context) error { return nil }

// ForceFlush has nothing to flush.
func (*Processor) ForceFlush(context.Context) error { return nil }

func readableRoute(route string) string {
	if method, found := strings.CutSuffix(route, "unmatched"); found && (method == "" || strings.HasSuffix(method, " ")) {
		return method + "(no route)"
	}
	return strings.TrimSuffix(route, "{$}")
}
