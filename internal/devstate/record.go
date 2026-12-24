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
	"github.com/DonaldMurillo/gofastr/internal/filelock"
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
	lockFile   = "lock"

	buildMarker = "=== gofastr dev: build "
)

// maxOutputFile is the size at which output.log becomes output.old.log; a var so tests can shrink it.
var maxOutputFile = 1 << 20

// State is one snapshot of the loop.
type State struct {
	PID int `json:"pid"`
	// Start tells the loop's process from a later one that was given its PID.
	Start     uint64    `json:"start,omitempty"`
	Addr      string    `json:"addr"`
	Phase     string    `json:"phase"`
	Build     int       `json:"build"`
	AppPID    int       `json:"app_pid,omitempty"`
	ChangedAt time.Time `json:"changed_at"`
	Detail    string    `json:"detail,omitempty"`
	// OutputError says why the recorded output has a gap.
	OutputError string `json:"output_error,omitempty"`
	// Restart is the id of the last restart request a build was started for.
	Restart string `json:"restart,omitempty"`
}

// Dir is where the loop for projectDir keeps its record.
func Dir(projectDir string) string { return filepath.Join(projectDir, ".gofastr", "dev") }

// Recorder writes the record. A nil Recorder records nothing.
type Recorder struct {
	dir  string
	root *os.Root
	lock *os.File

	mu      sync.Mutex
	state   State
	out     *os.File
	size    int
	midLine bool
	unsaved bool
	closed  bool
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
	dir := Dir(abs)
	lock, err := own(root, dir)
	if err != nil {
		root.Close()
		return nil, err
	}
	self := procalive.Identify(os.Getpid())
	r := &Recorder{dir: dir, root: root, lock: lock, state: State{PID: self.PID, Start: self.Start, Addr: addr}}
	if err := r.start(); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

// own takes the lock that a recorder holds until it closes or its process ends. There is no record without one.
func own(root *os.Root, dir string) (*os.File, error) {
	f, err := root.OpenFile(lockFile, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	free, err := filelock.TryLock(f)
	if err == nil && !free {
		prev, _ := Read(dir)
		err = &OwnedError{prev}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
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
		marker := fmt.Sprintf("%s%d ===\n", buildMarker, r.state.Build)
		if r.midLine {
			marker = "\n" + marker
		}
		r.appendLocked([]byte(marker))
	}
	if phase != Running {
		r.state.AppPID = 0
	}
	r.state.Phase, r.state.Detail, r.state.ChangedAt = phase, detail, time.Now().UTC()
	return r.saveLocked()
}

func (r *Recorder) saveLocked() error {
	data, err := json.Marshal(r.state)
	if err == nil {
		err = r.write(stateFile, data)
	}
	r.unsaved = err != nil
	return err
}

// Restarting records that the next build answers the restart request id.
func (r *Recorder) Restarting(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state.Restart = id
}

// Tee returns a writer that passes everything to w and keeps a copy in the record while the build of now is the current
// one, so what an earlier app still prints never shows as a later one's. A failed copy never fails the write.
func (r *Recorder) Tee(w io.Writer) io.Writer {
	if r == nil {
		return w
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return tee{w, r, r.state.Build}
}

type tee struct {
	w     io.Writer
	r     *Recorder
	build int
}

func (t tee) Write(p []byte) (int, error) {
	t.r.mu.Lock()
	if t.r.state.Build == t.build {
		t.r.appendLocked(p)
	}
	t.r.mu.Unlock()
	return t.w.Write(p)
}

// appendLocked copies p, and saves why a copy failed at once: an app that keeps running has no next phase to carry it.
func (r *Recorder) appendLocked(p []byte) {
	if r.closed {
		return
	}
	if err := r.copyLocked(p); err != nil && err.Error() != r.state.OutputError {
		r.state.OutputError, r.unsaved = err.Error(), true
	}
	if r.unsaved {
		_ = r.saveLocked()
	}
}

func (r *Recorder) copyLocked(p []byte) error {
	p = p[max(0, len(p)-maxOutputFile):]
	if r.out != nil && r.size > 0 && r.size+len(p) > maxOutputFile {
		_ = r.out.Close()
		r.out = nil
		_ = r.root.Remove(olderFile)
		_ = r.root.Rename(outputFile, olderFile)
	}
	if r.out == nil {
		if err := r.openOutput(); err != nil {
			return err
		}
	}
	n, err := r.out.Write(p)
	r.size += n
	if n > 0 {
		r.midLine = p[n-1] != '\n'
	}
	return err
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
	_ = r.lock.Close()
	_ = r.root.Close()
}

// openRecord opens dir from the root of its project, so a link that a checkout ships in place of the record, or of a
// directory above it, never leads into another project.
func openRecord(dir string) (*os.Root, error) {
	project, err := os.OpenRoot(filepath.Dir(filepath.Dir(dir)))
	if err != nil {
		return nil, err
	}
	defer project.Close()
	return project.OpenRoot(filepath.Join(".gofastr", "dev"))
}

func readRecord(dir, name string) ([]byte, error) {
	root, err := openRecord(dir)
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
	if !(procalive.Identity{PID: s.PID, Start: s.Start}).Alive() {
		s.Phase, s.AppPID = Stopped, 0
	}
	return s, nil
}
