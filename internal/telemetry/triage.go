package telemetry

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// IssueStatus is the operator triage state of a grouped issue.
type IssueStatus string

const (
	IssueOpen      IssueStatus = "open"
	IssueResolved  IssueStatus = "resolved"
	IssueMuted     IssueStatus = "muted"
	IssueRegressed IssueStatus = "regressed" // derived when a resolved issue recurs
)

// IssueTriage records one issue's persisted triage state.
type IssueTriage struct {
	Status          IssueStatus `json:"status"`
	ResolvedRelease string      `json:"resolved_release,omitempty"`
	MutedUntil      time.Time   `json:"muted_until,omitempty"`
	UpdatedAt       time.Time   `json:"updated_at"`
}

const (
	triageFile       = "triage.json"
	maxTriageEntries = 2000
	maxTriageBytes   = 256 << 10
	maxTriageRelease = 128
)

// TriageStore holds operator triage state (open, resolved, muted) in a tiny
// atomic JSON file inside the telemetry directory.
type TriageStore struct {
	root  *os.Root
	mu    sync.RWMutex
	items map[string]IssueTriage
}

// OpenTriage loads or initializes triage.json inside dir.
func OpenTriage(dir string) (*TriageStore, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	items, err := loadTriageFile(root)
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	return &TriageStore{root: root, items: items}, nil
}

const maxTriageBackups = 3

// OpenTriageRecover loads triage.json, quarantining corrupt files as backups.
func OpenTriageRecover(dir string) (*TriageStore, string, error) {
	return openTriageRecoverWith(dir, loadTriageFile)
}

func openTriageRecoverWith(dir string, load func(*os.Root) (map[string]IssueTriage, error)) (*TriageStore, string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", err
	}
	items, loadErr := load(root)
	if loadErr == nil {
		return &TriageStore{root: root, items: items}, "", nil
	}
	if errors.Is(loadErr, syscall.EMFILE) || errors.Is(loadErr, syscall.ENFILE) {
		return &TriageStore{root: root, items: map[string]IssueTriage{}}, "", loadErr
	}
	backup := fmt.Sprintf("%s.corrupt.%d", triageFile, time.Now().UTC().UnixNano())
	if rerr := root.Rename(triageFile, backup); rerr != nil {
		backup = ""
	} else {
		pruneTriageBackups(root, dir)
	}
	return &TriageStore{root: root, items: map[string]IssueTriage{}}, backup, loadErr
}

func pruneTriageBackups(root *os.Root, dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	prefix := triageFile + ".corrupt."
	var backups []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) {
			backups = append(backups, e.Name())
		}
	}
	if len(backups) <= maxTriageBackups {
		return
	}
	slices.Sort(backups)
	for _, name := range backups[:len(backups)-maxTriageBackups] {
		_ = root.Remove(name)
	}
}

func loadTriageFile(root *os.Root) (map[string]IssueTriage, error) {
	f, err := root.Open(triageFile)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]IssueTriage{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxTriageBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxTriageBytes {
		return nil, errors.New("telemetry: triage state exceeds size limit")
	}
	var items map[string]IssueTriage
	if err := json.Unmarshal(b, &items); err != nil {
		return nil, err
	}
	if items == nil {
		return nil, errors.New("telemetry: triage state must be a JSON object")
	}
	if err := validateTriageMap(items); err != nil {
		return nil, err
	}
	return items, nil
}

func validateTriageMap(items map[string]IssueTriage) error {
	if len(items) > maxTriageEntries {
		return errors.New("telemetry: triage state exceeds entry limit")
	}
	for id, rec := range items {
		if !isValidTriageID(id) || (rec.Status != IssueResolved && rec.Status != IssueMuted) {
			return errors.New("telemetry: invalid triage state entry")
		}
	}
	return nil
}

func isValidTriageID(id string) bool {
	if len(id) != 16 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Close releases the directory root.
func (ts *TriageStore) Close() error {
	if ts == nil || ts.root == nil {
		return nil
	}
	return ts.root.Close()
}

// EffectiveStatus derives the current issue status including regression and mute expiry.
func (ts *TriageStore) EffectiveStatus(issueID string, lastSeen time.Time, now time.Time) IssueStatus {
	if ts == nil || issueID == "" {
		return IssueOpen
	}
	ts.mu.RLock()
	st, ok := ts.items[issueID]
	ts.mu.RUnlock()
	if !ok {
		return IssueOpen
	}
	switch st.Status {
	case IssueResolved:
		if !lastSeen.IsZero() && lastSeen.After(st.UpdatedAt) {
			return IssueRegressed
		}
		return IssueResolved
	case IssueMuted:
		if !st.MutedUntil.IsZero() && now.After(st.MutedUntil) {
			return IssueOpen
		}
		return IssueMuted
	default:
		return IssueOpen
	}
}

// Set updates issueID's triage state and persists atomically.
func (ts *TriageStore) Set(issueID string, status IssueStatus, release string, muteFor time.Duration, now time.Time) error {
	if ts == nil || !isValidTriageID(issueID) {
		return errors.New("telemetry: triage unavailable")
	}
	if status != IssueOpen && status != IssueResolved && status != IssueMuted {
		return errors.New("telemetry: unknown triage status")
	}
	if muteFor < 0 {
		return errors.New("telemetry: negative mute duration")
	}
	at := now.UTC()
	var mutedUntil time.Time
	if status == IssueMuted && muteFor > 0 {
		mutedUntil = at.Add(muteFor)
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	backup := cloneTriageMap(ts.items)
	pruneTriageMap(ts.items, at, issueID, status != IssueOpen)
	applyTriageUpdate(ts.items, issueID, status, release, mutedUntil, at)
	data, err := marshalBoundedTriage(ts.items, issueID)
	if err == nil {
		err = persistTriage(ts.root, data)
	}
	if err != nil {
		ts.items = backup
	}
	return err
}

func cloneTriageMap(m map[string]IssueTriage) map[string]IssueTriage {
	out := make(map[string]IssueTriage, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func pruneTriageMap(items map[string]IssueTriage, now time.Time, keepID string, adding bool) {
	for id, rec := range items {
		if rec.Status == IssueMuted && !rec.MutedUntil.IsZero() && now.After(rec.MutedUntil) {
			delete(items, id)
		}
	}
	if !adding {
		return
	}
	if _, exists := items[keepID]; exists || len(items) < maxTriageEntries {
		return
	}
	evictOldestTriage(items)
}

func evictOldestTriageExcept(items map[string]IssueTriage, keepID string) bool {
	var oldestID string
	var oldestAt time.Time
	for id, rec := range items {
		if id == keepID {
			continue
		}
		if oldestID == "" || rec.UpdatedAt.Before(oldestAt) || (rec.UpdatedAt.Equal(oldestAt) && id < oldestID) {
			oldestID, oldestAt = id, rec.UpdatedAt
		}
	}
	if oldestID == "" {
		return false
	}
	delete(items, oldestID)
	return true
}

func evictOldestTriage(items map[string]IssueTriage) {
	evictOldestTriageExcept(items, "")
}

func marshalBoundedTriage(items map[string]IssueTriage, keepID string) ([]byte, error) {
	for {
		data, err := json.Marshal(items)
		if err != nil {
			return nil, err
		}
		if len(data) <= maxTriageBytes {
			return data, nil
		}
		if !evictOldestTriageExcept(items, keepID) {
			return nil, errors.New("telemetry: triage state exceeds size limit")
		}
	}
}

func applyTriageUpdate(items map[string]IssueTriage, issueID string, status IssueStatus, release string, mutedUntil, now time.Time) {
	if status == IssueOpen {
		delete(items, issueID)
		return
	}
	rec := IssueTriage{Status: status, UpdatedAt: now, MutedUntil: mutedUntil}
	if status == IssueResolved {
		if len(release) > maxTriageRelease {
			release = release[:maxTriageRelease]
		}
		rec.ResolvedRelease = release
	}
	items[issueID] = rec
}

func persistTriage(root *os.Root, data []byte) error {
	tmp := triageFile + extTmp
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	serr := f.Sync()
	if err := errors.Join(werr, serr, f.Close()); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return root.Rename(tmp, triageFile)
}
