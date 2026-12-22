package devstate

import (
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
)

// KeyHeader carries the loop's key from gofastr dev mcp to the app. Only a process that can read the record has it.
const KeyHeader = "X-Gofastr-Dev-Key"

const (
	keyFile     = "key"
	restartFile = "restart"
)

// restartPoll is how often the loop looks for a restart request; a var so tests can shorten it.
var restartPoll = 250 * time.Millisecond

// Key is the secret of the loop that records in dir, or "" when it has none. A new loop makes a new one.
func Key(dir string) string {
	data, err := readRecord(dir, keyFile)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func (r *Recorder) newKey() error { return r.write(keyFile, []byte(rand.Text())) }

// RequestRestart asks the loop that records in dir to rebuild and start the app again.
func RequestRestart(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return atomicfile.WriteFileAt(root, restartFile, []byte("1\n"), 0o600, atomicfile.Mode(0o600))
}

// Restarts sends once for each restart asked for until ctx ends; requests made while one waits are one. It is nil, which
// never sends, for a nil Recorder.
func (r *Recorder) Restarts(ctx context.Context) <-chan struct{} {
	if r == nil {
		return nil
	}
	asked := make(chan struct{})
	go func() {
		tick := time.NewTicker(restartPoll)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			if r.root.Remove(restartFile) != nil {
				continue
			}
			select {
			case asked <- struct{}{}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return asked
}

// Mark is a place in the recorded output that Since reads on from.
type Mark struct{ size int }

// MarkOutput is the end of the output recorded in dir so far.
func MarkOutput(dir string) Mark {
	data, err := readRecord(dir, outputFile)
	if err != nil {
		return Mark{}
	}
	return Mark{len(data)}
}

// Since is what was printed after m, newest kept, as plain text.
func Since(dir string, m Mark) (string, error) {
	now, err := readRecord(dir, outputFile)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if len(now) < m.size {
		old, err := readRecord(dir, olderFile)
		if err != nil {
			return "", err
		}
		now, m.size = append(old, now...), min(m.size, len(old))
	}
	out := Query{AllBuilds: true}.pick(string(now[m.size:]))
	return clip(strings.Join(out, "\n")), nil
}

// SessionTool is the app tool gofastr dev mcp signs its browser in with. It stays off the bridge's own list, so no
// session reaches the agent.
const SessionTool = "dev_session"

// RestartTool, CallTool and the tools that start with BrowserPrefix are the bridge's own.
const (
	RestartTool   = "dev_restart"
	CallTool      = "dev_call"
	BrowserPrefix = "browser_"
)

// Reserved reports whether gofastr dev mcp answers name itself or keeps it to itself, so that no tool of the app's own
// can be called by it.
func Reserved(name string) bool {
	switch name {
	case StatusTool, OutputTool, RestartTool, CallTool, SessionTool:
		return true
	}
	return strings.HasPrefix(name, BrowserPrefix)
}

// Session is SessionTool's answer: the cookie that carries the session.
type Session struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Secure bool   `json:"secure"`
}
