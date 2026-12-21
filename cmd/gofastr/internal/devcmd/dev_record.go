package devcmd

import (
	"context"
	"os"

	"golang.org/x/term"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/internal/devmode"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
)

// recordDevLoop starts the record the dev MCP tools read and returns its close. There is none with MCP off, in a
// shared preview, or without a hold, whose phases it follows.
func recordDevLoop(hold *devHold, dir, addr, shareMode string) func() {
	if hold == nil || shareMode != "" || devmode.OptedOut(dev.MCPOptOutEnv) || devmode.ProductionLike() {
		return func() {}
	}
	record, err := devstate.NewRecorder(dir, addr)
	if err != nil {
		cli.Warn("dev_status and dev_output are off: %v", err)
		return func() {}
	}
	hold.mu.Lock()
	hold.record = record
	hold.mu.Unlock()
	return record.Close
}

// restarts sends once for each restart gofastr dev mcp asks for. It is nil, which never sends, without a record.
func (h *devHold) restarts(ctx context.Context) <-chan struct{} {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	record := h.record
	h.mu.Unlock()
	return record.Restarts(ctx)
}

// recordEnv points the app at the record. Its stderr is then a pipe, so it is told when a terminal reads the other end.
func recordEnv(env []string, record *devstate.Recorder) []string {
	if record == nil {
		return env
	}
	env = append(env, devstate.DirEnv+"="+record.Dir())
	if term.IsTerminal(int(os.Stderr.Fd())) {
		env = append(env, devmode.TerminalEnv+"=1")
	}
	return env
}
