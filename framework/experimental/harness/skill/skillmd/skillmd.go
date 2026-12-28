// Package skillmd parses and validates SKILL.md frontmatter and body files.
package skillmd

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/markdown"
)

type (
	// Skill is a parsed SKILL.md.
	Skill struct {
		Name, Description, Body, Dir, SHA256 string
		Triggers                             []string
		Extra                                map[string]string
	}
	// Tier1 is a skill's name and description.
	Tier1 struct{ Name, Description string }
)

// Tier1 returns the skill's name and description.
func (s *Skill) Tier1() Tier1 { return Tier1{s.Name, s.Description} }

// Parse reads the SKILL.md at path through an os.Root over its directory and sets Dir and SHA256.
func Parse(path string) (*Skill, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err == nil {
		defer root.Close()
		var data []byte
		if data, err = root.ReadFile(filepath.Base(path)); err == nil {
			var s *Skill
			if s, err = ParseBytes(data); err == nil {
				sum := sha256.Sum256(data)
				s.Dir, s.SHA256 = filepath.Dir(path), hex.EncodeToString(sum[:])
				return s, nil
			}
		}
	}
	return nil, fmt.Errorf("skillmd: %s: %w", path, err)
}

// ParseBytes parses SKILL.md content: "---" frontmatter, then the body.
func ParseBytes(data []byte) (*Skill, error) {
	rest, ok := strings.CutPrefix(string(data), "---")
	if !ok {
		return nil, errors.New("missing frontmatter (file must start with '---')")
	}
	front, body, ok := strings.Cut(strings.TrimPrefix(rest, "\n"), "\n---")
	if !ok {
		return nil, errors.New("unterminated frontmatter")
	}
	s := &Skill{Body: strings.TrimPrefix(body, "\n"), Extra: map[string]string{}}
	if err := parseFrontmatter(front, s); err != nil {
		return nil, err
	}
	return s, s.Validate()
}

// Validate checks name (1-64 of a-z, 0-9, -) and description (1-1024 bytes).
func (s *Skill) Validate() error {
	switch {
	case s.Name == "":
		return errors.New("frontmatter missing required 'name'")
	case len(s.Name) > 64:
		return fmt.Errorf("name length %d exceeds 64 chars", len(s.Name))
	case strings.Trim(s.Name, "abcdefghijklmnopqrstuvwxyz0123456789-") != "":
		return fmt.Errorf("name %q contains invalid characters (allowed: a-z 0-9 -)", s.Name)
	case s.Description == "":
		return errors.New("frontmatter missing required 'description'")
	case len(s.Description) > 1024:
		return fmt.Errorf("description length %d exceeds 1024 chars", len(s.Description))
	}
	return nil
}
func parseFrontmatter(src string, s *Skill) error {
	lines := strings.Split(src, "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimRight(lines[i], " \r")
		if line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '#' {
			continue
		}
		before, after, ok := strings.Cut(line, ":")
		if !ok {
			return fmt.Errorf("frontmatter: line %d missing ':' (%q)", i+1, line)
		}
		key, val := strings.TrimSpace(before), markdown.Unquote(strings.TrimSpace(after))
		if val == "" {
			if items, consumed := readList(lines[i+1:]); items != nil {
				i += consumed
				assignList(s, key, items)
				continue
			}
		}
		assignScalar(s, key, val)
	}
	return nil
}
func readList(rest []string) (items []string, consumed int) {
	for i, line := range rest {
		trim := strings.TrimLeft(line, " \t")
		if !strings.HasPrefix(trim, "- ") {
			break
		}
		items, consumed = append(items, markdown.Unquote(strings.TrimSpace(trim[2:]))), i+1
	}
	return items, consumed
}
func assignList(s *Skill, key string, items []string) {
	if key == "triggers" {
		s.Triggers = items
	} else {
		s.Extra[key] = strings.Join(items, ",")
	}
}
func assignScalar(s *Skill, key, val string) {
	switch key {
	case "name":
		s.Name = val
	case "description":
		s.Description = val
	default:
		s.Extra[key] = val
	}
}
