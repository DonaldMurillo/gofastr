package devstate

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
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
type Mark struct {
	file os.FileInfo
	head []byte
}

// in reports whether data, read from file, goes on from m. A file made later can get a deleted one's identity, so the
// text up to the mark has to match too.
func (m Mark) in(file os.FileInfo, data []byte) bool {
	return m.file != nil && file != nil && os.SameFile(m.file, file) && bytes.HasPrefix(data, m.head)
}

// MarkOutput is the end of the output recorded in dir so far.
func MarkOutput(dir string) Mark {
	file, data, err := readIdentified(dir, outputFile)
	if err != nil {
		return Mark{}
	}
	return Mark{file, data}
}

// Since is what was printed after m, newest kept, as plain text.
func Since(dir string, m Mark) (string, error) {
	file, text, err := readIdentified(dir, outputFile)
	if err != nil {
		return "", err
	}
	if m.in(file, text) {
		text = text[len(m.head):]
	} else {
		older, old, err := readIdentified(dir, olderFile)
		if err != nil {
			return "", err
		}
		if m.in(older, old) {
			old = old[len(m.head):]
		}
		text = append(old, text...)
	}
	out := Query{AllBuilds: true}.pick(string(text))
	return clip(strings.Join(out, "\n")), nil
}

// readIdentified is a file of the recorded output and its identity, both empty when there is none.
func readIdentified(dir, name string) (os.FileInfo, []byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, noneYet(err)
	}
	defer root.Close()
	f, err := root.Open(name)
	if err != nil {
		return nil, nil, noneYet(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	data, err := io.ReadAll(f)
	return info, data, err
}

func noneYet(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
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
