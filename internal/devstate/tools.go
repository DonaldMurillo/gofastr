package devstate

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// The names of the dev-loop MCP tools.
const (
	StatusTool = "dev_status"
	OutputTool = "dev_output"
)

const (
	defaultOutputLines = 100
	maxOutputLines     = 1000
	maxOutputBytes     = 64 << 10
	crashTailLines     = 40
)

// Tool is one MCP tool over a record, in the shape both core/mcp registrars take.
type Tool struct {
	Name, Description string
	Schema            map[string]any
	Handler           func(ctx context.Context, params map[string]any) (any, error)
}

// Tools are the read-only tools over the record in dir.
func Tools(dir string) []Tool {
	return []Tool{
		{
			Name: StatusTool,
			Description: "Report what gofastr dev is doing now: phase (building, build-failed, starting, running, exited, stopped), " +
				"the build number, the app's URL, and why it is down: `error` holds the compiler or gate output, and " +
				"`output` the last lines the app printed before it exited. Call it after a save, or when the app does not answer.",
			Schema: map[string]any{"type": "object"},
			Handler: func(context.Context, map[string]any) (any, error) {
				return Status(dir), nil
			},
		},
		{
			Name: OutputTool,
			Description: "Return the last lines gofastr dev printed: build output, the app's stdout and stderr, request panics with their stacks, " +
				"and background errors. Covers the current build unless `all_builds` is true. Call it to find out why a request answered 500.",
			Schema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"lines":      map[string]any{"type": "integer", "minimum": 1, "description": "Lines to return, newest last. Default 100, at most 1000."},
					"contains":   map[string]any{"type": "string", "description": "Keep only lines that hold this text, in any letter case."},
					"all_builds": map[string]any{"type": "boolean", "description": "Include the output of earlier builds. Default false."},
				},
			},
			Handler: func(_ context.Context, params map[string]any) (any, error) {
				lines, contains, allBuilds := float64(defaultOutputLines), "", false
				if err := errors.Join(Arg(params, "lines", &lines), Arg(params, "contains", &contains), Arg(params, "all_builds", &allBuilds)); err != nil {
					return nil, err
				}
				return Output(dir, Query{Lines: int(min(max(lines, 1), maxOutputLines)), Contains: contains, AllBuilds: allBuilds})
			},
		},
	}
}

// Arg reads an optional argument into dst, which keeps its default when the key is absent.
func Arg[T any](params map[string]any, key string, dst *T) error {
	v, present := params[key]
	if !present {
		return nil
	}
	t, ok := v.(T)
	if !ok {
		return fmt.Errorf("%s: got a %T, want a %T", key, v, *dst)
	}
	*dst = t
	return nil
}

// Status is dev_status's answer.
func Status(dir string) map[string]any {
	s, err := Read(dir)
	if err != nil {
		return map[string]any{
			"phase": Stopped,
			"next":  "gofastr dev is not running for this project, or runs with MCP off. Start `gofastr dev` once, in the background.",
		}
	}
	phase := s.Phase
	if phase == Running && !Listening(s.Addr) {
		phase = "starting"
	}
	out := map[string]any{
		"phase":      phase,
		"build":      s.Build,
		"changed_at": s.ChangedAt.Format(time.RFC3339),
	}
	if phase != Stopped {
		out["url"] = URL(s.Addr)
	}
	if s.AppPID != 0 {
		out["app_pid"] = s.AppPID
	}
	if s.Detail != "" {
		out["error"] = s.Detail
	}
	if s.OutputError != "" {
		out["output_error"] = s.OutputError
	}
	switch phase {
	case Building, "starting":
		out["next"] = "Wait a moment and ask again."
	case BuildFailed:
		out["next"] = "Fix `error` and save. gofastr dev rebuilds on every save; do not start another one."
	case Exited:
		if tail, err := Output(dir, Query{Lines: crashTailLines}); err == nil {
			out["output"] = tail["output"]
		}
		out["next"] = "`output` ends with what the app printed before it exited. Fix it and save; gofastr dev restarts the app."
	case Stopped:
		out["next"] = "gofastr dev has stopped, or was started again with MCP off. If nothing serves the app, start `gofastr dev` once, in the background."
	}
	return out
}

// OpenStatus is Status for a caller without the loop's key: what the app printed can hold panic text.
func OpenStatus(dir string) map[string]any {
	out := Status(dir)
	if _, printed := out["output"]; printed {
		delete(out, "output")
		out["next"] = "Call dev_output for what the app printed before it exited."
	}
	return out
}

// Query selects lines of the recorded output.
type Query struct {
	Lines     int
	Contains  string
	AllBuilds bool
}

// Output is dev_output's answer.
func Output(dir string, q Query) (map[string]any, error) {
	text, err := readOutput(dir)
	if err != nil {
		return nil, err
	}
	lines := q.pick(text)
	truncated := len(lines) > q.Lines
	if truncated {
		lines = lines[len(lines)-q.Lines:]
	}
	joined := strings.Join(lines, "\n")
	cut := clip(joined)
	return map[string]any{"output": cut, "truncated": truncated || len(cut) < len(joined)}, nil
}

// clip keeps the last maxOutputBytes of text.
func clip(text string) string {
	if len(text) <= maxOutputBytes {
		return text
	}
	return strings.ToValidUTF8(text[len(text)-maxOutputBytes:], "")
}

func readOutput(dir string) (string, error) {
	older, newer, err := readBoth(func(name string) (printed, error) { return readIdentified(dir, name) })
	return string(older.text) + string(newer.text), err
}

// pick returns the lines of text q asks for, as plain text.
func (q Query) pick(text string) []string {
	if !q.AllBuilds {
		if i := strings.LastIndex("\n"+text, "\n"+buildMarker); i >= 0 {
			text = text[i:]
		}
	}
	text = strings.TrimRight(strings.ToValidUTF8(textsafe.StripANSI(text), ""), "\n")
	if text == "" {
		return nil
	}
	want := strings.ToLower(q.Contains)
	return slices.DeleteFunc(strings.Split(text, "\n"), func(l string) bool {
		return !strings.Contains(strings.ToLower(l), want)
	})
}

// LocalAddr is addr as a client on this machine dials it: a wildcard or empty host becomes 127.0.0.1.
func LocalAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		if _, convErr := strconv.Atoi(addr); convErr != nil {
			return addr
		}
		host, port = "", addr
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

// URL is the app's address for a browser on this machine.
func URL(addr string) string { return "http://" + LocalAddr(addr) }

// Listening reports whether something accepts connections on addr.
func Listening(addr string) bool {
	c, err := net.DialTimeout("tcp", LocalAddr(addr), 500*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}
