// Package otelspan feeds finished OpenTelemetry spans to a
// telemetry.Collector:
//
//	sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(otelspan.New(collector)))
package otelspan

import (
	"context"
	"net/http"
	"slices"
	"strconv"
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

// OnStart tells the collector which span this one started under, so a
// request that ends first still gets the steps under its open spans.
func (p *Processor) OnStart(_ context.Context, s sdktrace.ReadWriteSpan) {
	sc, parent := s.SpanContext(), s.Parent()
	root := !parent.IsValid() || parent.IsRemote()
	parentID := ""
	if !root {
		parentID = parent.SpanID().String()
	}
	p.c.SpanStarted(sc.TraceID().String(), sc.SpanID().String(), parentID, root)
}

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
	attrs := s.Attributes()
	e.Span.Attrs = make([]telemetry.Attr, 0, len(attrs))
	var method, route, errCode, errType string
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
		case "error.code":
			errCode = kv.Value.AsString()
		case "error.type":
			errType = kv.Value.AsString()
		case "exception.stacktrace":
			e.Stack = kv.Value.AsString()
			continue
		}
		e.Span.Attrs = append(e.Span.Attrs, telemetry.Attr{Key: string(kv.Key), Value: kv.Value.Emit()})
	}
	if e.Error {
		e.Err, e.Stack = spanFailureMeta(s.Events(), e.Status, errCode, errType, e.Stack)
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

func spanFailureMeta(events []sdktrace.Event, status int, errCode, errType, stack string) (string, string) {
	errMeta := firstNonEmpty(errCode, errType)
	evType, evStack := exceptionEventMeta(events)
	errMeta = firstNonEmpty(errMeta, evType)
	stack = firstNonEmpty(stack, evStack)
	if status >= 400 && (errMeta == "" || errMeta == strconv.Itoa(status)) {
		errMeta = firstNonEmpty(http.StatusText(status), strconv.Itoa(status))
	}
	return errMeta, stack
}

func exceptionEventMeta(events []sdktrace.Event) (errType, stack string) {
	for _, ev := range events {
		if ev.Name != "exception" {
			continue
		}
		for _, kv := range ev.Attributes {
			switch kv.Key {
			case "exception.type":
				errType = firstNonEmpty(errType, kv.Value.AsString())
			case "exception.stacktrace":
				stack = firstNonEmpty(stack, kv.Value.AsString())
			}
		}
	}
	return errType, stack
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func readableRoute(route string) string {
	if method, found := strings.CutSuffix(route, "unmatched"); found && (method == "" || strings.HasSuffix(method, " ")) {
		return method + "(no route)"
	}
	return strings.TrimSuffix(route, "{$}")
}
