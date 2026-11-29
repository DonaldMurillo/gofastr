package a

import "log/slog"

func isErr(v any) bool { _, ok := v.(error); return ok }

// A bool result cannot carry the panicked-on bytes into the log.
func boolCarrier() {
	defer func() {
		if r := recover(); r != nil {
			slog.Warn("panic", "was_error", isErr(r))
		}
	}()
	maybePanic()
}
