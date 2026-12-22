// Package devstate is the record `gofastr dev` keeps of its loop: the phase, the build count and the output of the
// builds and the app. It outlives each app process, so a crash can be read after the fact.
package devstate

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
	"github.com/DonaldMurillo/gofastr/internal/procalive"
)

// DirEnv hands the app the absolute directory of its loop's record.
const DirEnv = "GOFASTR_DEV_STATE"

// The phases of the loop. Stopped is also what Read reports when the recording process is gone.
const (
	Building    = "building"
	BuildFailed = "build-failed"
	Running     = "running"
	Exited      = "exited"
	Stopped     = "stopped"
)

const (
	stateFile  = "state.json"
	outputFile = "output.log"
	olderFile  = "output.old.log"

	buildMarker = "=== gofastr dev: build "
)

// maxOutputFile is the size at which output.log becomes output.old.log; a var so tests can shrink it.
var maxOutputFile = 1 << 20

// State is one snapshot of the loop.
type State struct {
	PID       int       `json:"pid"`
	Addr      string    `json:"addr"`
	Phase     string    `json:"phase"`
	Build     int       `json:"build"`
	AppPID    int       `json:"app_pid,omitempty"`
	ChangedAt time.Time `json:"changed_at"`
	Detail    string    `json:"detail,omitempty"`
	// OutputError says why the recorded output has a gap.
	OutputError string `json:"output_error,omitempty"`
}

// Dir is where the loop for projectDir keeps its record.
func Dir(projectDir string) string { return filepath.Join(projectDir, ".gofastr", "dev") }

// Recorder writes the record. A nil Recorder records nothing.
type Recorder struct {
	dir  string
	root *os.Root

	mu     sync.Mutex
	state  State
	out    *os.File
	size   int
	closed bool
}

// OwnedError refuses a second recorder for a project whose loop is still running.
type OwnedError struct{ State State }

func (e *OwnedError) Error() string {
	return fmt.Sprintf("another gofastr dev (pid %d, %s) records this project", e.State.PID, e.State.Addr)
}

// NewRecorder starts an empty record for projectDir, in its first build.
func NewRecorder(projectDir, addr string) (*Recorder, error) {
	abs, err := filepath.Abs(projectDir)
	if err != nil {
		return nil, err
	}
	dir := Dir(abs)
	if prev, err := Read(dir); err == nil && prev.Phase != Stopped && prev.PID != os.Getpid() {
		return nil, &OwnedError{prev}
	}
	project, err := os.OpenRoot(abs)
	if err != nil {
		return nil, err
	}
	defer project.Close()
	if err := project.MkdirAll(filepath.Join(".gofastr", "dev"), 0o700); err != nil {
		return nil, err
	}
	// MkdirAll leaves the mode of a directory that was already there.
	if err := project.Chmod(filepath.Join(".gofastr", "dev"), 0o700); err != nil {
		return nil, err
	}
	root, err := project.OpenRoot(filepath.Join(".gofastr", "dev"))
	if err != nil {
		return nil, err
	}
	r := &Recorder{dir: dir, root: root, state: State{PID: os.Getpid(), Addr: addr}}
	if err := r.start(); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

func (r *Recorder) start() error {
	if err := r.root.Remove(olderFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := r.write(".gitignore", []byte("*\n")); err != nil {
		return err
	}
	if err := r.newKey(); err != nil {
		return err
	}
	if err := r.root.Remove(restartFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.openOutput(); err != nil {
		return err
	}
	return r.phaseLocked(Building, "")
}

func (r *Recorder) write(name string, data []byte) error {
	return atomicfile.WriteFileAt(r.root, name, data, 0o600, atomicfile.Mode(0o600))
}

// openOutput replaces output.log instead of truncating it, so a link planted at the name is dropped, not followed.
func (r *Recorder) openOutput() error {
	if err := r.root.Remove(outputFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := r.root.OpenFile(outputFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	r.out, r.size = f, 0
	return nil
}

// Dir is the record's absolute directory, or "" for a nil Recorder.
func (r *Recorder) Dir() string {
	if r == nil {
		return ""
	}
	return r.dir
}

// Phase records a new phase. Building starts the next build.
func (r *Recorder) Phase(phase, detail string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_ = r.phaseLocked(phase, detail)
}

// Started records that the app process of the current build is up.
func (r *Recorder) Started(pid int) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state.AppPID = pid
	_ = r.phaseLocked(Running, "")
}

func (r *Recorder) phaseLocked(phase, detail string) error {
	if phase == Building {
		r.state.Build++
		r.appendLocked(fmt.Appendf(nil, "%s%d ===\n", buildMarker, r.state.Build))
	}
	if phase != Running {
		r.state.AppPID = 0
	}
	r.state.Phase, r.state.Detail, r.state.ChangedAt = phase, detail, time.Now().UTC()
	data, err := json.Marshal(r.state)
	if err != nil {
		return err
	}
	return r.write(stateFile, data)
}

// Tee returns a writer that passes everything to w and keeps a copy in the record. A failed copy never fails the write.
func (r *Recorder) Tee(w io.Writer) io.Writer {
	if r == nil {
		return w
	}
	return tee{w, r}
}

type tee struct {
	w io.Writer
	r *Recorder
}

func (t tee) Write(p []byte) (int, error) {
	t.r.mu.Lock()
	t.r.appendLocked(p)
	t.r.mu.Unlock()
	return t.w.Write(p)
}

func (r *Recorder) appendLocked(p []byte) {
	if r.out == nil {
		return
	}
	if r.size > 0 && r.size+len(p) > maxOutputFile {
		_ = r.out.Close()
		r.out = nil
		_ = r.root.Remove(olderFile)
		_ = r.root.Rename(outputFile, olderFile)
		if err := r.openOutput(); err != nil {
			r.state.OutputError = err.Error()
			return
		}
	}
	n, err := r.out.Write(p)
	r.size += n
	if err != nil {
		r.state.OutputError = err.Error()
	}
}

// Close marks the loop stopped and keeps the output for whoever asks why.
func (r *Recorder) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.closed = true
	_ = r.phaseLocked(Stopped, "")
	if r.out != nil {
		_ = r.out.Close()
		r.out = nil
	}
	_ = r.root.Close()
}

// readRecord reads through a root on dir, so a link a checkout ships in place of the record leads nowhere.
func readRecord(dir, name string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.ReadFile(name)
}

// Read returns the record in dir. A loop that died without saying so reads as Stopped.
func Read(dir string) (State, error) {
	var s State
	data, err := readRecord(dir, stateFile)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, err
	}
	if s.PID != os.Getpid() && !procalive.Alive(s.PID) {
		s.Phase, s.AppPID = Stopped, 0
	}
	return s, nil
}
