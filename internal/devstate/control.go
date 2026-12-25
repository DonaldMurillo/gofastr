package devstate

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
	"github.com/DonaldMurillo/gofastr/internal/filelock"
)

// KeyHeader carries Proof from gofastr dev mcp to the app.
const KeyHeader = "X-Gofastr-Dev-Key"

const (
	keyFile     = "key"
	restartFile = "restart"
	askLockFile = "restart.lock"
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

// Proof shows the app process pid that its caller can read the record, or is "" without a key. It is of no use for any
// other process, so a stranger that took the app's port learns nothing it could send to the app that comes next.
func Proof(dir string, pid int) string {
	key := Key(dir)
	if key == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(key))
	fmt.Fprint(mac, pid)
	return hex.EncodeToString(mac.Sum(nil))
}

func (r *Recorder) newKey() error { return r.write(keyFile, []byte(rand.Text())) }

// RequestRestart asks the loop that records in dir to rebuild and start the app again. State.Restart holds the id once
// a build answers it. Requests made while one waits are one, with one id.
func RequestRestart(dir string) (id string, err error) {
	root, err := openRecord(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	lock, err := root.OpenFile(askLockFile, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if err := filelock.Lock(lock); err != nil {
		return "", err
	}
	if waiting, err := root.ReadFile(restartFile); err == nil && len(waiting) > 0 {
		return string(waiting), nil
	}
	id = rand.Text()
	return id, atomicfile.WriteFileAt(root, restartFile, []byte(id), 0o600, atomicfile.Mode(0o600))
}

// Restarts sends the id of each restart asked for until ctx ends. It is nil, which never sends, for a nil Recorder.
func (r *Recorder) Restarts(ctx context.Context) <-chan string {
	if r == nil {
		return nil
	}
	asked := make(chan string)
	go func() {
		tick := time.NewTicker(restartPoll)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			id, err := r.root.ReadFile(restartFile)
			if err != nil || r.root.Remove(restartFile) != nil {
				continue
			}
			select {
			case asked <- string(id):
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

// printed is one file of the recorded output, empty when there is none.
type printed struct {
	file os.FileInfo
	text []byte
}

// in reports whether p goes on from m. A file made later can get a deleted one's identity, so the text up to the mark
// has to match too.
func (m Mark) in(p printed) bool {
	return m.file != nil && p.file != nil && os.SameFile(m.file, p.file) && bytes.HasPrefix(p.text, m.head)
}

// readBoth reads the two files of the output. The newer can become the older one between the reads, and is then read
// again, or its text would be in both.
func readBoth(read func(name string) (printed, error)) (older, newer printed, err error) {
	for range 3 {
		if newer, err = read(outputFile); err != nil {
			return older, newer, err
		}
		if older, err = read(olderFile); err != nil {
			return older, newer, err
		}
		if newer.file == nil || older.file == nil || !os.SameFile(newer.file, older.file) {
			return older, newer, nil
		}
	}
	return older, printed{}, nil
}

// MarkOutput is the end of the output recorded in dir so far.
func MarkOutput(dir string) Mark {
	p, err := readIdentified(dir, outputFile)
	if err != nil {
		return Mark{}
	}
	return Mark{p.file, p.text}
}

// Since is what was printed after m, newest kept, as plain text.
func Since(dir string, m Mark) (string, error) {
	older, newer, err := readBoth(func(name string) (printed, error) { return readIdentified(dir, name) })
	if err != nil {
		return "", err
	}
	var text []byte
	switch {
	case m.in(newer):
		text = newer.text[len(m.head):]
	case m.in(older):
		text = append(older.text[len(m.head):], newer.text...)
	default:
		text = append(older.text, newer.text...)
	}
	out := Query{AllBuilds: true}.pick(string(text))
	return clip(strings.Join(out, "\n")), nil
}

func readIdentified(dir, name string) (printed, error) {
	root, err := openRecord(dir)
	if err != nil {
		return printed{}, noneYet(err)
	}
	defer root.Close()
	f, err := root.Open(name)
	if err != nil {
		return printed{}, noneYet(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return printed{}, err
	}
	text, err := io.ReadAll(f)
	return printed{info, text}, err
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

// RestartTool, CallTool, RecipesTool, VerifyTool and the tools that start with BrowserPrefix are the bridge's own.
const (
	RestartTool   = "dev_restart"
	CallTool      = "dev_call"
	RecipesTool   = "dev_recipes"
	VerifyTool    = "dev_verify"
	BrowserPrefix = "browser_"
)

// Reserved reports whether gofastr dev mcp answers name itself or keeps it to itself, so that no tool of the app's own
// can be called by it.
func Reserved(name string) bool {
	switch name {
	case StatusTool, OutputTool, RestartTool, CallTool, RecipesTool, VerifyTool, SessionTool:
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
