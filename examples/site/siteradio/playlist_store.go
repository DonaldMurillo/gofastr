package siteradio

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/framework"
)

// MediaStoreName is the framework.Battery name for a site's radio playlist store.
const MediaStoreName = "site-radio-playlist"

const (
	playlistSchemaVersion = 1
	maxPlaylistFileBytes  = 64 << 10
)

var (
	ErrUnknownTrack   = errors.New("siteradio: unknown track id")
	ErrDuplicateTrack = errors.New("siteradio: duplicate track id")
	ErrUnknownTag     = errors.New("siteradio: unknown track tag")
)

// PlaylistEntry pairs a compiled catalog track with its current site visibility.
type PlaylistEntry struct {
	Track   Track
	Visible bool
}

// TagSummary reports how many catalog tracks carry a tag and how many are live.
type TagSummary struct {
	Tag     string
	Total   int
	Visible int
}

type playlistFile struct {
	Version int      `json:"version"`
	Order   []string `json:"order"`
	Hidden  []string `json:"hidden,omitempty"`
}

// MediaStore holds the runtime display order and visibility overrides for the
// public GoFastr FM catalog. Only track IDs from the compiled catalog are ever
// accepted or emitted; track metadata and audio URLs stay immutable in code.
type MediaStore struct {
	catalog  []Track
	byID     map[string]Track
	dir      string
	fileName string

	mu           sync.Mutex
	order        []string
	hidden       map[string]bool
	manifest     atomic.Pointer[[]byte]
	visibleCount atomic.Int32
}

// Name implements framework.Battery.
func (*MediaStore) Name() string { return MediaStoreName }

// Init implements framework.Battery.
func (*MediaStore) Init(*framework.App) error { return nil }

// MediaStoreFromApp returns the MediaStore battery registered on app, or nil.
func MediaStoreFromApp(app *framework.App) *MediaStore {
	if app == nil || app.Batteries == nil {
		return nil
	}
	store, err := framework.GetAs[*MediaStore](app.Batteries, MediaStoreName)
	if err != nil {
		return nil
	}
	return store
}

// DefaultMediaStore returns an in-memory store with the release catalog in
// default order and all tracks visible.
func DefaultMediaStore() *MediaStore {
	store, err := NewMediaStore("")
	if err != nil {
		panic("siteradio: default media store: " + err.Error())
	}
	return store
}

// NewMediaStore builds a MediaStore backed by path when non-empty. Missing
// files start from the default catalog; corrupt files log a warning and fall
// back to defaults instead of failing startup.
func NewMediaStore(path string) (*MediaStore, error) {
	return newMediaStore(MediaCatalog(), path)
}

func newMediaStore(catalog []Track, path string) (*MediaStore, error) {
	s := &MediaStore{
		catalog: make([]Track, len(catalog)),
		byID:    make(map[string]Track, len(catalog)),
	}
	for i, tr := range catalog {
		tr.Tags = slices.Clone(tr.Tags)
		s.catalog[i] = tr
		s.byID[tr.ID] = tr
	}
	s.order, s.hidden = s.reconcile(nil, nil)

	if trimmed := strings.TrimSpace(path); trimmed != "" {
		clean := filepath.Clean(trimmed)
		base := filepath.Base(clean)
		if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
			return nil, fmt.Errorf("siteradio: invalid playlist path %q", path)
		}
		s.dir = filepath.Dir(clean)
		s.fileName = base
		if err := os.MkdirAll(s.dir, 0o700); err != nil {
			return nil, fmt.Errorf("siteradio: create playlist dir: %w", err)
		}
		s.loadExisting()
	}

	s.rebuildLocked()
	return s, nil
}

func (s *MediaStore) loadExisting() {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		slog.Warn("siteradio: open playlist dir failed; using defaults", "err", err)
		return
	}
	defer func() { _ = root.Close() }()

	f, err := root.Open(s.fileName)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("siteradio: read playlist file failed; using defaults", "err", err)
		}
		return
	}
	defer func() { _ = f.Close() }()

	raw, err := io.ReadAll(io.LimitReader(f, maxPlaylistFileBytes+1))
	if err != nil || len(raw) > maxPlaylistFileBytes {
		slog.Warn("siteradio: playlist file unreadable or oversized; using defaults")
		return
	}
	var saved playlistFile
	if err := json.Unmarshal(raw, &saved); err != nil {
		slog.Warn("siteradio: invalid playlist JSON; using defaults", "err", err)
		return
	}
	s.order, s.hidden = s.reconcile(saved.Order, saved.Hidden)
}

func (s *MediaStore) reconcile(order, hidden []string) ([]string, map[string]bool) {
	seen := make(map[string]bool, len(s.catalog))
	out := make([]string, 0, len(s.catalog))
	for _, id := range order {
		if _, ok := s.byID[id]; !ok || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, tr := range s.catalog {
		if !seen[tr.ID] {
			seen[tr.ID] = true
			out = append(out, tr.ID)
		}
	}
	hiddenSet := make(map[string]bool, len(hidden))
	for _, id := range hidden {
		if _, ok := s.byID[id]; ok {
			hiddenSet[id] = true
		}
	}
	return out, hiddenSet
}

func (s *MediaStore) rebuildLocked() {
	visible := make([]Track, 0, len(s.order))
	for _, id := range s.order {
		if s.hidden[id] {
			continue
		}
		if tr, ok := s.byID[id]; ok {
			visible = append(visible, tr)
		}
	}
	encoded := manifestJSON(visible)
	s.manifest.Store(&encoded)
	s.visibleCount.Store(int32(len(visible)))
}

// ManifestJSON returns the current pre-encoded /radio/manifest.json payload.
func (s *MediaStore) ManifestJSON() []byte {
	if p := s.manifest.Load(); p != nil {
		return *p
	}
	return manifestJSON(nil)
}

// HasVisibleTracks reports whether at least one track is enabled for the site.
func (s *MediaStore) HasVisibleTracks() bool {
	return s.visibleCount.Load() > 0
}

// Entries returns every catalog track in current order with its visibility flag.
func (s *MediaStore) Entries() []PlaylistEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]PlaylistEntry, 0, len(s.order))
	for _, id := range s.order {
		tr := s.byID[id]
		tr.Tags = slices.Clone(tr.Tags)
		out = append(out, PlaylistEntry{Track: tr, Visible: !s.hidden[id]})
	}
	return out
}

// VisibleTracks returns only enabled tracks in their configured order.
func (s *MediaStore) VisibleTracks() []Track {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Track, 0, len(s.order))
	for _, id := range s.order {
		if s.hidden[id] {
			continue
		}
		tr := s.byID[id]
		tr.Tags = slices.Clone(tr.Tags)
		out = append(out, tr)
	}
	return out
}

// Tags returns sorted summaries for every metadata tag in the catalog.
func (s *MediaStore) Tags() []TagSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	byTag := make(map[string]*TagSummary)
	for _, tr := range s.catalog {
		vis := !s.hidden[tr.ID]
		for _, tag := range tr.Tags {
			sum, ok := byTag[tag]
			if !ok {
				sum = &TagSummary{Tag: tag}
				byTag[tag] = sum
			}
			sum.Total++
			if vis {
				sum.Visible++
			}
		}
	}
	out := make([]TagSummary, 0, len(byTag))
	for _, sum := range byTag {
		out = append(out, *sum)
	}
	slices.SortFunc(out, func(a, b TagSummary) int { return strings.Compare(a.Tag, b.Tag) })
	return out
}

// Save replaces track order and visibility after strict validation against the
// compiled catalog. Tracks omitted from order (e.g. across a deploy) are
// appended in default catalog order.
func (s *MediaStore) Save(order []string, visible map[string]bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	seen := make(map[string]bool, len(order))
	for _, id := range order {
		if _, ok := s.byID[id]; !ok {
			return fmt.Errorf("%w: %q", ErrUnknownTrack, id)
		}
		if seen[id] {
			return fmt.Errorf("%w: %q", ErrDuplicateTrack, id)
		}
		seen[id] = true
	}
	for id := range visible {
		if _, ok := s.byID[id]; !ok {
			return fmt.Errorf("%w: %q", ErrUnknownTrack, id)
		}
	}

	nextOrder, _ := s.reconcile(order, nil)
	nextHidden := make(map[string]bool, len(s.catalog))
	for _, id := range nextOrder {
		if !visible[id] {
			nextHidden[id] = true
		}
	}
	return s.commitLocked(nextOrder, nextHidden)
}

// SetTagVisible shows or hides all tracks carrying tag while keeping the
// current order intact.
func (s *MediaStore) SetTagVisible(tag string, visible bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	matched := 0
	nextHidden := make(map[string]bool, len(s.hidden))
	for id, isHidden := range s.hidden {
		if isHidden {
			nextHidden[id] = true
		}
	}
	for _, tr := range s.catalog {
		if slices.Contains(tr.Tags, tag) {
			matched++
			if visible {
				delete(nextHidden, tr.ID)
			} else {
				nextHidden[tr.ID] = true
			}
		}
	}
	if matched == 0 {
		return fmt.Errorf("%w: %q", ErrUnknownTag, tag)
	}
	return s.commitLocked(slices.Clone(s.order), nextHidden)
}

// SetAllVisible shows or hides every track while preserving the current order.
func (s *MediaStore) SetAllVisible(visible bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	nextHidden := make(map[string]bool)
	if !visible {
		for _, tr := range s.catalog {
			nextHidden[tr.ID] = true
		}
	}
	return s.commitLocked(slices.Clone(s.order), nextHidden)
}

// Reset restores the compiled release order with every track visible.
func (s *MediaStore) Reset() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	nextOrder, nextHidden := s.reconcile(nil, nil)
	return s.commitLocked(nextOrder, nextHidden)
}

func (s *MediaStore) commitLocked(order []string, hidden map[string]bool) error {
	if s.fileName != "" {
		if err := s.persistLocked(order, hidden); err != nil {
			return err
		}
	}
	s.order = order
	s.hidden = hidden
	s.rebuildLocked()
	return nil
}

func (s *MediaStore) persistLocked(order []string, hidden map[string]bool) error {
	hiddenList := make([]string, 0, len(hidden))
	for _, id := range order {
		if hidden[id] {
			hiddenList = append(hiddenList, id)
		}
	}
	raw, err := json.MarshalIndent(playlistFile{
		Version: playlistSchemaVersion,
		Order:   order,
		Hidden:  hiddenList,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("siteradio: marshal playlist: %w", err)
	}
	raw = append(raw, '\n')

	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return fmt.Errorf("siteradio: open playlist dir: %w", err)
	}
	defer func() { _ = root.Close() }()

	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return fmt.Errorf("siteradio: mint temp name: %w", err)
	}
	tmpName := "." + s.fileName + "." + hex.EncodeToString(rnd[:]) + ".tmp"
	f, err := root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("siteradio: create temp playlist: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = f.Close()
			_ = root.Remove(tmpName)
		}
	}()
	if _, err := f.Write(raw); err != nil {
		return fmt.Errorf("siteradio: write playlist: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("siteradio: sync playlist: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("siteradio: close playlist: %w", err)
	}
	if err := root.Rename(tmpName, s.fileName); err != nil {
		return fmt.Errorf("siteradio: commit playlist: %w", err)
	}
	cleanup = false
	return nil
}
