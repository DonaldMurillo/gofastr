// Package semcov records what a test run reached into a coverage manifest.
package semcov

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/internal/coverageroot"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

// FileName is the manifest's path under the coverage root; Version is its schema.
const (
	FileName = ".gofastr/semantic-coverage.json"
	Version  = 1
)

const lockName = ".gofastr/semantic-coverage.lock"

// Manifest is what a test run touched; Permissions lists every permission
// evaluated, whatever the verdict.
type Manifest struct {
	Version int `json:"version"`
	// Routes maps a route pattern to the HTTP methods served through it.
	Routes      map[string][]string `json:"routes"`
	Permissions []string            `json:"permissions"`
	// Entities maps an entity name to the CRUD operations exercised.
	Entities map[string][]string `json:"entities"`
	// Hooks maps an entity name to the lifecycle hooks that fired.
	Hooks map[string][]string `json:"hooks,omitempty"`
	// Events are the event types published during the run.
	Events []string `json:"events,omitempty"`
	// Roles are the roles a caller held during a permission check.
	Roles []string `json:"roles,omitempty"`
}

func newManifest() *Manifest {
	return &Manifest{
		Version:  Version,
		Routes:   map[string][]string{},
		Entities: map[string][]string{},
		Hooks:    map[string][]string{},
	}
}

var (
	enabled        atomic.Bool
	mu             sync.Mutex
	current        *Manifest
	dir            string
	dirty          bool
	screenObserver atomic.Pointer[func(pattern string)]
)

// SetScreenObserver installs fn to observe UIHost screen matches without
// requiring callers to import framework/uihost; nil clears it.
func SetScreenObserver(fn func(pattern string)) {
	if fn == nil {
		screenObserver.Store(nil)
		return
	}
	screenObserver.Store(&fn)
}

// ScreenObserver returns the currently installed screen observer, or nil.
func ScreenObserver() func(pattern string) {
	fn := screenObserver.Load()
	if fn == nil {
		return nil
	}
	return *fn
}

// Enable turns recording on into root, [DefaultDir] for "", keeping data.
func Enable(root string) {
	mu.Lock()
	defer mu.Unlock()
	if root == "" {
		root = DefaultDir()
	}
	if current != nil && dir != root {
		dirty = true
	}
	dir = root
	if current == nil {
		if existing, err := readFrom(root); err == nil {
			current = existing
		} else {
			current = newManifest()
		}
	}
	enabled.Store(true)
}

// Enabled reports whether recording is on.
func Enabled() bool { return enabled.Load() }

// Disable stops recording and keeps what was recorded for [Flush].
func Disable() { enabled.Store(false) }

// RecordRoute notes that a request was served by the route pattern.
func RecordRoute(method, pattern string) {
	if !enabled.Load() || pattern == "" {
		return
	}
	method = strings.ToUpper(strings.TrimSpace(method))
	mu.Lock()
	defer mu.Unlock()
	if current == nil || !enabled.Load() {
		return
	}
	if addTo(current.Routes, normalizePattern(pattern), method) {
		dirty = true
	}
}

// RecordPermission notes that a permission was evaluated.
func RecordPermission(permission string) {
	if !enabled.Load() {
		return
	}
	recordTrimmed(permission, func(manifest *Manifest) *[]string { return &manifest.Permissions })
}

// RecordEntityOp notes that an entity's CRUD operation ran.
func RecordEntityOp(entity, op string) {
	recordLowercased(entity, op, func(m *Manifest) map[string][]string { return m.Entities })
}

// recordLowercased notes an (a, b) pair, both lower-cased, into the
// manifest map the selector picks, following recordTrimmed's pattern.
func recordLowercased(a, b string, m func(*Manifest) map[string][]string) {
	if !enabled.Load() || a == "" || b == "" {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if current == nil || !enabled.Load() {
		return
	}
	if addTo(m(current), strings.ToLower(a), strings.ToLower(b)) {
		dirty = true
	}
}

// RecordRole notes that a caller held a role during a permission check.
func RecordRole(role string) {
	if !enabled.Load() {
		return
	}
	recordTrimmed(role, func(manifest *Manifest) *[]string { return &manifest.Roles })
}

// RecordEvent notes that an event type was published on the bus.
func RecordEvent(eventType string) {
	if !enabled.Load() {
		return
	}
	recordTrimmed(eventType, func(manifest *Manifest) *[]string { return &manifest.Events })
}

func recordTrimmed(value string, field func(*Manifest) *[]string) {
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if current == nil || !enabled.Load() {
		return
	}
	dst := field(current)
	if !slices.Contains(*dst, value) {
		*dst = append(*dst, value)
		slices.Sort(*dst)
		dirty = true
	}
}

// RecordHook notes that a registered lifecycle hook ran for an entity.
func RecordHook(entity, hookType string) {
	recordLowercased(entity, hookType, func(m *Manifest) map[string][]string { return m.Hooks })
}

func addTo(m map[string][]string, key, value string) bool {
	if key == "" || value == "" {
		return false
	}
	if slices.Contains(m[key], value) {
		return false
	}
	m[key] = append(m[key], value)
	slices.Sort(m[key])
	return true
}

// Flush merges what was recorded since the last write into the manifest.
func Flush() error {
	mu.Lock()
	defer mu.Unlock()
	if current == nil || dir == "" || !dirty {
		return nil
	}
	lock, err := coverageroot.LockManifest(filepath.Join(dir, lockName), "semcov")
	if err != nil {
		return err
	}
	defer lock.Close()
	merged := current
	if onDisk, err := readFrom(dir); err == nil {
		merged = mergeManifests(onDisk, current)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := writeTo(dir, merged); err != nil {
		return err
	}
	current, dirty = merged, false
	return nil
}

func mergeManifests(a, b *Manifest) *Manifest {
	out := newManifest()
	for _, src := range []*Manifest{a, b} {
		if src == nil {
			continue
		}
		for k, vals := range src.Routes {
			for _, v := range vals {
				addTo(out.Routes, k, v)
			}
		}
		for k, vals := range src.Entities {
			for _, v := range vals {
				addTo(out.Entities, k, v)
			}
		}
		for k, vals := range src.Hooks {
			for _, v := range vals {
				addTo(out.Hooks, k, v)
			}
		}
		for _, perm := range src.Permissions {
			if !slices.Contains(out.Permissions, perm) {
				out.Permissions = append(out.Permissions, perm)
			}
		}
		for _, evt := range src.Events {
			if !slices.Contains(out.Events, evt) {
				out.Events = append(out.Events, evt)
			}
		}
		for _, role := range src.Roles {
			if !slices.Contains(out.Roles, role) {
				out.Roles = append(out.Roles, role)
			}
		}
	}
	slices.Sort(out.Permissions)
	slices.Sort(out.Events)
	slices.Sort(out.Roles)
	return out
}

func writeTo(root string, m *Manifest) error {
	return coverageroot.WriteManifest(filepath.Join(root, FileName), "semcov", m, fileperm.RestrictOpenFile)
}

// Read loads the manifest under root; a missing one is fs.ErrNotExist.
func Read(root string) (*Manifest, error) { return readFrom(root) }

// VerificationFile keeps a full app run separate from a workspace's shared test manifest.
func VerificationFile(root string) string {
	if d := coverageroot.Override(overrideKeys...); d != "" {
		return filepath.Join(d, FileName)
	}
	if _, found := workspaceRoot(root); found {
		return filepath.Join(root, ".gofastr", "verified-semantic-coverage.json")
	}
	return filepath.Join(root, FileName)
}

// ReadFor uses the latest full app run, falling back to the ordinary test manifest.
func ReadFor(root string) (*Manifest, error) {
	path := VerificationFile(root)
	m, err := readManifest(path)
	if errors.Is(err, fs.ErrNotExist) && path != filepath.Join(root, FileName) {
		return Read(DirFor(root))
	}
	return m, err
}

func readFrom(root string) (*Manifest, error) {
	return readManifest(filepath.Join(root, FileName))
}

func readManifest(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("semcov: parse %s: %w", path, err)
	}
	if m.Version > Version {
		return nil, fmt.Errorf("semcov: manifest is version %d, this build understands %d: delete %s and re-run the tests",
			m.Version, Version, path)
	}
	if m.Routes == nil {
		m.Routes = map[string][]string{}
	}
	if m.Entities == nil {
		m.Entities = map[string][]string{}
	}
	if m.Hooks == nil {
		m.Hooks = map[string][]string{}
	}
	return &m, nil
}

// Reset clears what was recorded and turns recording off, for tests.
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	current = nil
	dir = ""
	dirty = false
	enabled.Store(false)
	screenObserver.Store(nil)
}

// CoveredRoute reports whether method was served through pattern.
func (m *Manifest) CoveredRoute(method, pattern string) bool {
	if m == nil {
		return false
	}
	return slices.Contains(m.Routes[normalizePattern(pattern)], strings.ToUpper(strings.TrimSpace(method)))
}

// CoveredEntity reports whether any operation ran on the entity.
func (m *Manifest) CoveredEntity(name string) bool {
	if m == nil {
		return false
	}
	return len(m.Entities[strings.ToLower(name)]) > 0
}

// CoveredHook reports whether an entity's lifecycle hook fired.
func (m *Manifest) CoveredHook(entity, hookType string) bool {
	if m == nil {
		return false
	}
	return slices.Contains(m.Hooks[strings.ToLower(entity)], strings.ToLower(hookType))
}

// CoveredEvent reports whether an event type was published.
func (m *Manifest) CoveredEvent(eventType string) bool {
	if m == nil {
		return false
	}
	return slices.Contains(m.Events, strings.TrimSpace(eventType))
}

// CoveredRole reports whether a caller ever held the role during a check.
func (m *Manifest) CoveredRole(role string) bool {
	if m == nil {
		return false
	}
	return slices.Contains(m.Roles, strings.TrimSpace(role))
}

// CoveredPermission reports whether a permission was evaluated.
func (m *Manifest) CoveredPermission(p string) bool {
	if m == nil {
		return false
	}
	return slices.Contains(m.Permissions, strings.TrimSpace(p))
}

func normalizePattern(p string) string {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if len(p) > 1 {
		p = strings.TrimSuffix(p, "/")
	}
	if p == "" {
		return "/"
	}
	return p
}

// DirFor is the coverage root a writer in the project at root resolves.
func DirFor(root string) string {
	if v := coverageroot.Override(overrideKeys...); v != "" {
		return v
	}
	if d, ok := workspaceRoot(root); ok {
		return d
	}
	return root
}

func workspaceRoot(root string) (string, bool) {
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	return coverageroot.FindUp(root, "go.work")
}

var overrideKeys = []string{"GOFASTR_SEMANTIC_COVERAGE_DIR", coverageroot.AxeDirEnv}

// DefaultDir is GOFASTR_SEMANTIC_COVERAGE_DIR, else axecov.DefaultDir.
func DefaultDir() string {
	return coverageroot.Resolve(overrideKeys...)
}
