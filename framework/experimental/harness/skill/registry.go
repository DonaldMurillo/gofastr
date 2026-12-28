// Package skill indexes and loads SKILL.md files across search paths.
package skill

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/skill/skillmd"
)

type (
	// Registry indexes skills by name: Load reads name and description, Activate the body, SupportingFile the tier-3 files.
	Registry struct {
		mu          sync.RWMutex
		skills      map[string]*entry
		searchPaths []string
	}
	entry struct {
		tier1                   skillmd.Tier1
		path, sha256, body, dir string
		bodyLoaded              bool
		triggers                []string
	}
)

// NewRegistry returns a Registry over searchPaths; a later path's skill replaces an earlier one of the same name.
func NewRegistry(searchPaths ...string) *Registry {
	return &Registry{skills: map[string]*entry{}, searchPaths: searchPaths}
}

// Load rescans the search paths, warning on stderr when a skill shadows another, and joins per-file errors.
func (r *Registry) Load() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.skills = map[string]*entry{}
	var errs []error
	for _, root := range r.searchPaths {
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr == nil && d != nil && !d.IsDir() && filepath.Base(path) == "SKILL.md" {
				if err := r.indexSkillLocked(path); err != nil {
					errs = append(errs, err)
				}
			}
			return nil
		})
	}
	return errors.Join(errs...)
}
func (r *Registry) indexSkillLocked(path string) error {
	s, err := skillmd.Parse(path)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if prev, exists := r.skills[s.Name]; exists && prev.path != path {
		fmt.Fprintf(os.Stderr, "skill: warning: %q from %s shadows the same-named skill from %s; the later path wins — verify both before trusting it\n", s.Name, path, prev.path)
	}
	r.skills[s.Name] = &entry{tier1: s.Tier1(), path: path, sha256: s.SHA256, triggers: s.Triggers, dir: s.Dir}
	return nil
}

// Tier1Catalog / Names / SHA256 inspect indexed skills.
func (r *Registry) Tier1Catalog() []skillmd.Tier1 {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]skillmd.Tier1, 0, len(r.skills))
	for _, e := range r.skills {
		out = append(out, e.tier1)
	}
	slices.SortFunc(out, func(a, b skillmd.Tier1) int { return cmp.Compare(a.Name, b.Name) })
	return out
}
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Sorted(maps.Keys(r.skills))
}
func (r *Registry) SHA256(name string) (string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if e, ok := r.skills[name]; ok {
		return e.sha256, true
	}
	return "", false
}

// Activate returns a skill's body, read from disk on the first call and cached after.
func (r *Registry) Activate(name string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.skills[name]
	if !ok {
		return "", fmt.Errorf("skill %q not loaded", name)
	}
	if !e.bodyLoaded {
		parsed, err := skillmd.Parse(e.path)
		if err != nil {
			return "", err
		}
		e.body, e.bodyLoaded = parsed.Body, true
	}
	return e.body, nil
}

// SupportingFile reads rel inside the named skill's directory and refuses any path or symlink that leaves it.
func (r *Registry) SupportingFile(name, rel string) ([]byte, error) {
	r.mu.RLock()
	e, ok := r.skills[name]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("skill %q not loaded", name)
	}
	clean := filepath.Clean(rel)
	if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
		return nil, fmt.Errorf("supporting file path %q escapes skill directory", rel)
	}
	root, err := os.OpenRoot(e.dir)
	if err != nil {
		return nil, fmt.Errorf("skill %q: open dir %q: %w", name, e.dir, err)
	}
	defer root.Close()
	return root.ReadFile(clean)
}

// MatchesTrigger returns, sorted, the skills with a trigger glob matching input or a keyword in it, case-insensitive.
func (r *Registry) MatchesTrigger(input string) []string {
	if input == "" {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []string
	low := strings.ToLower(input)
	for _, e := range r.skills {
		if triggersMatch(e.triggers, input, low) {
			out = append(out, e.tier1.Name)
		}
	}
	slices.Sort(out)
	return out
}
func triggersMatch(triggers []string, input, low string) bool {
	return slices.ContainsFunc(triggers, func(t string) bool {
		if t == "" {
			return false
		}
		if strings.ContainsAny(t, "/*") {
			ok, _ := filepath.Match(t, input)
			return ok
		}
		return strings.Contains(low, strings.ToLower(t))
	})
}
