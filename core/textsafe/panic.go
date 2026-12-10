package textsafe

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
)

const maxPanicStackLen = 64 << 10

// PanicOrigin cuts a stack taken while a panic unwinds down to the frames from
// the function that panicked on, or returns stack unchanged when it holds no
// panic frame.
func PanicOrigin(stack string) string {
	i := strings.LastIndex(stack, "\npanic(")
	if i < 0 {
		return stack
	}
	rest := stack[i+1:]
	for range 2 {
		nl := strings.IndexByte(rest, '\n')
		if nl < 0 {
			return stack
		}
		rest = rest[nl+1:]
	}
	if rest == "" {
		return stack
	}
	return rest
}

// LogRecovered logs a recovered panic value once at the recover site with its
// scrubbed and capped value, Go type, and bounded origin stack. Pass a nil
// logger to use slog.Default, a nil ctx for context.Background, and nil stack
// to capture debug.Stack at the call site.
func LogRecovered(ctx context.Context, log *slog.Logger, msg string, v any, stack []byte, extra ...any) {
	if log == nil {
		log = slog.Default()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if len(stack) == 0 {
		stack = debug.Stack()
	}
	args := make([]any, 0, 6+len(extra))
	args = append(args,
		"panic", Recovered(v),
		"panic_type", fmt.Sprintf("%T", v),
		"stack", Truncate(PanicOrigin(string(stack)), maxPanicStackLen),
	)
	args = append(args, extra...)
	log.ErrorContext(ctx, msg, args...)
}

// LogPanic recovers a panic and logs msg, the Recovered value, Go type and origin stack; call it directly as a defer.
func LogPanic(ctx context.Context, msg string) {
	if recovered := recover(); recovered != nil {
		LogRecovered(ctx, nil, msg, recovered, nil)
	}
}
