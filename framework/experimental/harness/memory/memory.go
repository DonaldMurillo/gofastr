package memory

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

	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

// Type is the kind of memory: user, feedback, project or reference.
type Type string

const (
	TypeUser      Type = "user"
	TypeFeedback  Type = "feedback"
	TypeProject   Type = "project"
	TypeReference Type = "reference"
)

// Entry is one memory file.
type Entry struct {
	Name, Description string
	Type              Type
	Body, Path        string
}

// Store keeps one markdown file per Entry, with frontmatter, plus a MEMORY.md index, under one root directory.
type Store struct {
	mu   sync.RWMutex
	root string
	by   map[string]*Entry
}

// New creates root if missing and loads every entry file in it.
func New(root string) (*Store, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	s := &Store{root: root, by: map[string]*Entry{}}
	return s, s.reload()
}

func (s *Store) sortedLocked() []*Entry {
	out := slices.Collect(maps.Values(s.by))
	slices.SortFunc(out, func(a, b *Entry) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

// All returns every loaded entry sorted by name.
func (s *Store) All() []*Entry { s.mu.RLock(); defer s.mu.RUnlock(); return s.sortedLocked() }

// ByType returns entries of one type.
func (s *Store) ByType(t Type) []*Entry {
	return slices.DeleteFunc(s.All(), func(e *Entry) bool { return e.Type != t })
}

// Get returns a memory by name, or false.
func (s *Store) Get(name string) (*Entry, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.by[name]
	return e, ok
}

// Save validates e, writes its file owner-only and rewrites the index.
func (s *Store) Save(e Entry) error {
	if err := validate(&e); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e.Path = filepath.Join(s.root, e.Name+".md")
	if err := fileperm.WriteOwnerOnly(e.Path, []byte(serialize(&e))); err != nil {
		return err
	}
	s.by[e.Name] = &e
	return s.writeIndexLocked()
}

// Delete removes a memory's file and index line; an unknown name is a no-op.
func (s *Store) Delete(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.by[name]
	if !ok {
		return nil
	}
	_ = os.Remove(e.Path)
	delete(s.by, name)
	return s.writeIndexLocked()
}

// Relevant returns up to n entries ranked by keyword overlap with query, name and description hits first.
func (s *Store) Relevant(query string, n int) []*Entry {
	if query == "" || n <= 0 {
		return nil
	}
	toks := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool { return strings.ContainsRune(" \t\n.,;:", r) })
	s.mu.RLock()
	defer s.mu.RUnlock()
	type scored struct {
		e     *Entry
		score int
	}
	var out []scored
	for _, e := range s.by {
		if sc := scoreEntry(e, toks); sc > 0 {
			out = append(out, scored{e, sc})
		}
	}
	slices.SortFunc(out, func(a, b scored) int { return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.e.Name, b.e.Name)) })
	picked := make([]*Entry, min(n, len(out)))
	for i := range picked {
		picked[i] = out[i].e
	}
	return picked
}

func scoreEntry(e *Entry, toks []string) int {
	head, body, score := strings.ToLower(e.Name+" "+e.Description), strings.ToLower(e.Body), 0
	for _, tok := range toks {
		if strings.Contains(head, tok) {
			score += 3
		} else if strings.Contains(body, tok) {
			score++
		}
	}
	return score
}

func (s *Store) reload() error {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return err
	}
	for _, de := range entries {
		if name := de.Name(); de.IsDir() || name == "MEMORY.md" || !strings.HasSuffix(name, ".md") {
			continue
		}
		p := filepath.Join(s.root, de.Name())
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		e, err := parse(string(raw))
		if err != nil {
			return fmt.Errorf("memory: %s: %w", p, err)
		}
		e.Path, s.by[e.Name] = p, e
	}
	return nil
}

func (s *Store) writeIndexLocked() error {
	var b strings.Builder
	for _, e := range s.sortedLocked() {
		fmt.Fprintf(&b, "- [%s](%s.md): %s\n", e.Name, e.Name, e.Description)
	}
	return fileperm.WriteOwnerOnly(filepath.Join(s.root, "MEMORY.md"), []byte(b.String()))
}

func validate(e *Entry) error {
	if e.Name == "" || e.Description == "" {
		return errors.New("memory: name and description required")
	}
	if strings.IndexFunc(e.Name, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	}) >= 0 {
		return fmt.Errorf("memory: unsafe name %q (use letters, digits, - and _)", e.Name)
	}
	if !slices.Contains([]Type{TypeUser, TypeFeedback, TypeProject, TypeReference}, e.Type) {
		return fmt.Errorf("memory: invalid type %q", e.Type)
	}
	return nil
}

func serialize(e *Entry) string {
	return fmt.Sprintf("---\nname: %s\ndescription: %s\nmetadata:\n  type: %s\n---\n\n%s\n", e.Name, e.Description, e.Type, strings.TrimSuffix(e.Body, "\n"))
}

func parse(raw string) (*Entry, error) {
	rest, ok := strings.CutPrefix(raw, "---")
	if !ok {
		return nil, errors.New("missing frontmatter")
	}
	front, after, ok := strings.Cut(strings.TrimPrefix(rest, "\n"), "\n---")
	if !ok {
		return nil, errors.New("unterminated frontmatter")
	}
	e := &Entry{Body: strings.TrimPrefix(after, "\n")}
	parseFrontmatter(front, e)
	return e, validate(e)
}

func parseFrontmatter(front string, e *Entry) {
	inMeta := false
	for line := range strings.SplitSeq(front, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		before, after, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key, val := strings.TrimSpace(before), strings.Trim(strings.TrimSpace(after), `"'`)
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			if inMeta && key == "type" {
				e.Type = Type(val)
			}
			continue
		}
		inMeta = key == "metadata"
		switch key {
		case "name":
			e.Name = val
		case "description":
			e.Description = val
		}
	}
}
