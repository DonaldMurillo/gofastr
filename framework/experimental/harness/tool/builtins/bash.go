package builtins

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/internal/shellword"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
	"github.com/DonaldMurillo/gofastr/internal/childexit"
)

type bashImpl struct {
	SandboxFn      func(*exec.Cmd) *exec.Cmd
	ExtraBlocklist []string
}

// DefaultBashBlocklist names the credential-store commands Bash refuses to run.
var (
	DefaultBashBlocklist = strings.Fields("security secret-tool keyctl kwalletcli systemd-ask-password")
	bashWaitDelay        = 2 * time.Second
	commandWrappers      = strings.Fields("command env exec nohup sudo")
)

func (bashImpl) Name() string { return "Bash" }
func (bashImpl) Description() string {
	return "Execute a shell command. Output is captured and returned."
}
func (bashImpl) Mutating() bool { return true }
func (bashImpl) InputSchema() []byte {
	return []byte(`{"type":"object","properties":{"cmd":{"type":"string","description":"Shell command to run via /bin/sh -c"},"cwd":{"type":"string","description":"Working directory (default: harness CWD)"},"timeout_ms":{"type":"integer","description":"Timeout in milliseconds (default 120000; max 600000)"},"env":{"type":"object","description":"Additional environment variables","additionalProperties":{"type":"string"}}},"required":["cmd"],"additionalProperties":false}`)
}
func (b bashImpl) Run(ctx context.Context, call tool.ToolCall, _ tool.EventSink) (*tool.ToolResult, error) {
	args, err := decodeArgs[struct {
		Cmd, Cwd  string
		TimeoutMs int64 `json:"timeout_ms"`
		Env       map[string]string
	}]("Bash", call.Input)
	if err != nil {
		return nil, err
	}
	if args.Cmd == "" {
		return nil, errors.New("Bash: cmd is required")
	}
	if banned := b.blockedCommand(args.Cmd); banned != "" {
		return errf("Bash: command %q is blocked by default. Override at the permission preset if intentional.", banned)
	}
	const maxTimeout = 10 * time.Minute
	timeout := 2 * time.Minute
	if args.TimeoutMs > int64(maxTimeout/time.Millisecond) {
		timeout = maxTimeout
	} else if args.TimeoutMs > 0 {
		timeout = time.Duration(args.TimeoutMs) * time.Millisecond
	}
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, "/bin/sh", "-c", args.Cmd)
	cmd.Dir = args.Cwd
	if len(args.Env) > 0 {
		cmd.Env = cmd.Environ()
		for k, v := range args.Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	if b.SandboxFn != nil {
		cmd = b.SandboxFn(cmd)
	}
	killGroupOnCancel(cmd)
	cmd.WaitDelay = bashWaitDelay
	var out bytes.Buffer
	cmd.Stdout = &cappedWriter{w: &out, max: 1 << 20}
	cmd.Stderr = cmd.Stdout
	exited := childexit.Watch(cmd)
	start := time.Now()
	err = childexit.Err(cmd.Run())
	return bashResult(ctx, cmdCtx, exited(), err, timeout, time.Since(start), out.String())
}
func bashResult(ctx, cmdCtx context.Context, exited bool, err error, timeout, dur time.Duration, out string) (*tool.ToolResult, error) {
	switch {
	case !exited && cmdCtx.Err() == context.DeadlineExceeded:
		return errf("Bash: command exceeded timeout %s.\nPartial output:\n%s", timeout, out)
	case !exited && ctx.Err() != nil:
		return errf("Bash: cancelled mid-command after %s. The command may have already modified files.\nPartial output:\n%s", dur, out)
	case err == nil:
		return textResult(out), nil
	}
	msg := err.Error()
	if exitErr, ok := err.(*exec.ExitError); ok {
		msg = fmt.Sprintf("exit code %d", exitErr.ExitCode())
	}
	return errf("Bash: %s\nOutput:\n%s", msg, out)
}
func (b bashImpl) blockedCommand(cmd string) string {
	blocklist := slices.Concat(DefaultBashBlocklist, b.ExtraBlocklist)
	for _, leading := range segmentCommands(cmd) {
		if slices.Contains(blocklist, leading) {
			return leading
		}
		if base := filepath.Base(leading); slices.Contains(blocklist, base) {
			return base
		}
	}
	return ""
}
func leadingCommand(cmd string) string {
	s, _, _ := strings.Cut(strings.TrimLeft(cmd, " \t\n;|&("), " ")
	if i := strings.IndexAny(s, "\t\n"); i >= 0 {
		return s[:i]
	}
	return s
}
func segmentCommands(cmd string) []string {
	cmd = strings.NewReplacer("`", "\n", "$(", "(").Replace(cmd)
	var out []string
	for _, seg := range strings.FieldsFunc(cmd, func(r rune) bool { return strings.ContainsRune(";|&()\n", r) }) {
		for _, raw := range strings.Fields(seg) {
			f := shellword.Strip(raw)
			if i := strings.IndexByte(f, '='); slices.Contains(commandWrappers, f) || (i > 0 && !strings.ContainsRune(f[:i], '/')) {
				continue
			}
			out = append(out, f)
			break
		}
	}
	return out
}

type cappedWriter struct {
	w         interface{ Write([]byte) (int, error) }
	max, n    int
	truncated bool
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	if rem := c.max - c.n; len(p) > rem {
		_, _ = c.w.Write(p[:rem])
		c.n = c.max
		if !c.truncated {
			_, _ = c.w.Write([]byte("\n[output truncated]\n"))
			c.truncated = true
		}
		return len(p), nil
	}
	n, err := c.w.Write(p)
	c.n += n
	return n, err
}
