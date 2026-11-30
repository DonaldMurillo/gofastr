package logsink

import (
	"log/slog"
	"net/http"
)

// A test log line ships nothing: quiet.
func logInTest(r *http.Request) { slog.Info("test", "path", r.URL.Path) }
