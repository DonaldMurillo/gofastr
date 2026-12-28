// Package hook runs lifecycle shell hooks with timeouts and process-group cleanup.
package hook

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"slices"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/childexit"
)

const (
	EventSessionStart     Event = "SessionStart"
	EventUserPromptSubmit Event = "UserPromptSubmit"
	EventPreToolUse       Event = "PreToolUse"
	EventPostToolUse      Event = "PostToolUse"
	EventCompact          Event = "Compact"
	EventStop             Event = "Stop"
)

var (
	defaultTimeouts  = map[Event]time.Duration{EventSessionStart: 5 * time.Second, EventUserPromptSubmit: 5 * time.Second, EventStop: 5 * time.Second, EventCompact: 60 * time.Second}
	newHookProcGroup = startProcGroup
)

type (
	// Event names a point in a session where hooks run.
	Event string
	// Hook is one configured hook entry.
	Hook struct {
		Event Event

		// shell command, run via /bin/sh -c
		Command string
		SHA256  string
		// Source is "user", "project" or "builtin"; a "project" hook needs Runner.AllowProjectHooks.
		Source string

		// 0 = use DefaultTimeout(Event); negative is rejected by Register
		Timeout time.Duration
	}
	// Result is the outcome of running one hook.
	Result struct {
		Event           Event
		Command, Output string
		ExitCode        int
		TimedOut        bool
		Duration        time.Duration
	}
	// Runner runs hooks per event. Concurrency-safe.
	Runner struct {
		mu                sync.RWMutex
		byEvent           map[Event][]Hook
		AllowProjectHooks bool
	}
	cappedWriter struct {
		w          *bytes.Buffer
		max, wrote int
		marked     bool
	}
)

// DefaultTimeout / New / Register / HooksFor / Run configure and execute lifecycle shell hooks.
func DefaultTimeout(e Event) time.Duration { return cmp.Or(defaultTimeouts[e], 30*time.Second) }
func New() *Runner                         { return &Runner{byEvent: map[Event][]Hook{}} }

// Register adds a hook, errors on an empty Event or Command or a negative Timeout, and skips a "project" hook without error unless AllowProjectHooks is set.
func (r *Runner) Register(h Hook) error {
	if h.Event == "" || h.Command == "" {
		return errors.New("hook: Event and Command are required")
	}
	if h.Timeout < 0 {
		return fmt.Errorf("hook: Timeout must be >= 0 (got %v)", h.Timeout)
	}
	if h.Source == "project" && !r.AllowProjectHooks {
		return nil
	}
	r.mu.Lock()
	r.byEvent[h.Event] = append(r.byEvent[h.Event], h)
	r.mu.Unlock()
	return nil
}
func (r *Runner) HooksFor(e Event) []Hook {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.byEvent[e])
}

// Run runs every hook for e in registration order and returns one Result per hook; the caller publishes HookTimeout and HookError events.
func (r *Runner) Run(ctx context.Context, e Event, env []string) []Result {
	hooks := r.HooksFor(e)
	results := make([]Result, len(hooks))
	for i, h := range hooks {
		results[i] = runOne(ctx, h, env)
	}
	return results
}
func runOne(ctx context.Context, h Hook, env []string) Result {
	//gofastr:allow(optzero) Register rejects a negative Timeout before a hook can reach runOne
	cmdCtx, cancel := context.WithDeadline(ctx, time.Now().Add(cmp.Or(h.Timeout, DefaultTimeout(h.Event))))
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, "/bin/sh", "-c", h.Command)
	if len(env) > 0 {
		cmd.Env = append(cmd.Environ(), env...)
	}
	start := time.Now()
	pg, pgErr := newHookProcGroup(cmd)
	if pgErr != nil {
		msg := textsafe.ScrubControlBytes(pgErr.Error())
		slog.Default().ErrorContext(ctx, "hook: start process group failed", "event", h.Event, "err", msg)
		return Result{Event: h.Event, Command: h.Command, ExitCode: -1, Output: "hook: start process group: " + msg, Duration: time.Since(start)}
	}
	var buf bytes.Buffer
	cmd.WaitDelay, cmd.Stdout = 5*time.Second, &cappedWriter{w: &buf, max: 64 * 1024}
	cmd.Stderr = cmd.Stdout
	exited := childexit.Watch(cmd)
	err := childexit.Err(cmd.Run())
	dur, timedOut := time.Since(start), !exited() && cmdCtx.Err() == context.DeadlineExceeded
	pg.release(timedOut)
	res := Result{Event: h.Event, Command: h.Command, Output: buf.String(), Duration: dur, TimedOut: timedOut}
	if !timedOut && err != nil {
		res.ExitCode = -1
		if exitErr, ok := err.(*exec.ExitError); ok {
			res.ExitCode = exitErr.ExitCode()
		}
	}
	return res
}
func (c *cappedWriter) Write(p []byte) (int, error) {
	if rem := c.max - c.wrote; len(p) > rem {
		_, _ = c.w.Write(p[:rem])
		if !c.marked {
			_, _ = c.w.Write([]byte("\n[hook output truncated]\n"))
			c.marked = true
		}
		c.wrote = c.max
		return len(p), nil
	}
	n, err := c.w.Write(p)
	c.wrote += n
	return n, err
}

// Summary / TrimOutput format a hook Result for display.
func (r Result) Summary() string {
	switch {
	case r.TimedOut:
		return fmt.Sprintf("hook %s timed out after %s", r.Event, r.Duration)
	case r.ExitCode != 0:
		return fmt.Sprintf("hook %s exit %d after %s", r.Event, r.ExitCode, r.Duration)
	default:
		return fmt.Sprintf("hook %s ok in %s", r.Event, r.Duration)
	}
}

// TrimOutput returns the first n bytes of Output, ellipsizing if cut.
func (r Result) TrimOutput(n int) string {
	if len(r.Output) <= n {
		return r.Output
	}
	return r.Output[:n] + "…"
}
