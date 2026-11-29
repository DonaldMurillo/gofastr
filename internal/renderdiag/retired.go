package renderdiag

import (
	"context"
	"log/slog"
)

type retiredReporterKey struct{}

// WithRetiredReporter installs a request-local reporter for retired
// markup names.
func WithRetiredReporter(ctx context.Context, report func(string)) context.Context {
	return context.WithValue(ctx, retiredReporterKey{}, report)
}

// HasRetiredReporter reports whether ctx carries a retired-markup reporter.
func HasRetiredReporter(ctx context.Context) bool {
	_, ok := ctx.Value(retiredReporterKey{}).(func(string))
	return ok
}

// ReportRetired delivers message to the request's retired-markup
// reporter, or logs it at warn level when none is installed.
func ReportRetired(ctx context.Context, message string) {
	if report, ok := ctx.Value(retiredReporterKey{}).(func(string)); ok {
		report(message)
		return
	}
	slog.WarnContext(ctx, message)
}
