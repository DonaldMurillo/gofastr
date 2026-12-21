package telemetry

import (
	"encoding/json"
	"errors"
	"os"
	"sync"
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

const triageFile = "triage.json"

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
	ts := &TriageStore{root: root, items: map[string]IssueTriage{}}
	if b, err := root.ReadFile(triageFile); err == nil && len(b) > 0 {
		if err := json.Unmarshal(b, &ts.items); err != nil {
			_ = root.Close()
			return nil, err
		}
	}
	return ts, nil
}

// Close releases the directory root.
func (ts *TriageStore) Close() error {
	if ts == nil || ts.root == nil {
		return nil
	}
	return ts.root.Close()
}

// EffectiveStatus returns the issue's current status, automatically deriving
// IssueRegressed when a resolved issue recurs after resolution and unmuting
// expired mutes.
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
	if ts == nil || issueID == "" {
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
	prev, hadPrev := ts.items[issueID]
	applyTriageUpdate(ts.items, issueID, status, release, mutedUntil, at)
	data, err := json.Marshal(ts.items)
	if err == nil {
		err = persistTriage(ts.root, data)
	}
	if err != nil {
		if hadPrev {
			ts.items[issueID] = prev
		} else {
			delete(ts.items, issueID)
		}
	}
	return err
}

func applyTriageUpdate(items map[string]IssueTriage, issueID string, status IssueStatus, release string, mutedUntil, now time.Time) {
	if status == IssueOpen {
		delete(items, issueID)
		return
	}
	rec := IssueTriage{Status: status, UpdatedAt: now, MutedUntil: mutedUntil}
	if status == IssueResolved {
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
	if err := errors.Join(werr, f.Close()); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return root.Rename(tmp, triageFile)
}
