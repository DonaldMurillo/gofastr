package a

import "log/slog"

// A test's recover-and-log ships nothing.
func logInTest() {
	defer func() {
		if r := recover(); r != nil {
			slog.Warn("panic", "value", r)
		}
	}()
	maybePanic()
}
