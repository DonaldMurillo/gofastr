package profile

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// Profile is a parsed schema_version 1 profile.
type Profile struct {
	SchemaVersion                                       int
	Name, DefaultModel, PromptHeader, PermissionsPreset string
	ContextSources, SkillPacks, ToolPacks               []string
	MCPServers                                          []MCPServerSpec
	AllowProjectHooks                                   bool
}

// MCPServerSpec describes one MCP server the profile auto-starts.
type MCPServerSpec struct {
	Name, Cmd, SHA256, Discovery string
	Args                         []string
}

// Validate requires schema_version 1, a name, a default_model, and a name, cmd and eager or lazy discovery on every MCP server.
func (p *Profile) Validate() error {
	if p.SchemaVersion != 1 {
		return fmt.Errorf("profile: schema_version %d unsupported (this binary supports 1)", p.SchemaVersion)
	}
	if p.Name == "" || p.DefaultModel == "" {
		return errors.New("profile: name and default_model are required")
	}
	for _, s := range p.MCPServers {
		if s.Name == "" || s.Cmd == "" {
			return errors.New("profile: mcp_server entry needs name and cmd")
		}
		if s.Discovery != "" && s.Discovery != "eager" && s.Discovery != "lazy" {
			return fmt.Errorf("profile: mcp_server %q discovery=%q (want eager or lazy)", s.Name, s.Discovery)
		}
	}
	return nil
}

// Load parses and validates the profile file at path.
func Load(path string) (*Profile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("profile: open %s: %w", path, err)
	}
	defer f.Close()
	return Parse(f)
}

// Parse parses and validates a profile, rejecting unknown keys and TOML outside the supported subset.
func Parse(r io.Reader) (*Profile, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	p := &Profile{}
	if err := (&tomlParser{s: string(data)}).parse(p); err != nil {
		return nil, err
	}
	return p, p.Validate()
}

type tomlParser struct {
	s    string
	line int
}

func (p *tomlParser) consume(prefix string) bool {
	if rest, ok := strings.CutPrefix(p.s, prefix); ok {
		p.s = rest
		return true
	}
	return false
}

func (p *tomlParser) skipHS() { p.s = strings.TrimLeft(p.s, " \t\r") }

func (p *tomlParser) skipToEOL() {
	if _, rest, ok := strings.Cut(p.s, "\n"); ok {
		p.s, p.line = rest, p.line+1
	} else {
		p.s = ""
	}
}

func (p *tomlParser) skipSpace() {
	for p.skipHS(); len(p.s) > 0 && (p.s[0] == '\n' || p.s[0] == '#'); p.skipHS() {
		p.skipToEOL()
	}
}

func (p *tomlParser) readKeyEq(skip func()) (string, error) {
	key, err := p.readKey()
	if err != nil {
		return "", err
	}
	skip()
	if !p.consume("=") {
		return "", fmt.Errorf("expected '=' after key %q", key)
	}
	skip()
	if len(p.s) == 0 {
		return "", fmt.Errorf("missing value for %q", key)
	}
	return key, nil
}

func (p *tomlParser) parse(prof *Profile) error {
	for {
		p.skipSpace()
		if len(p.s) == 0 {
			return nil
		}
		lineNo := p.line + 1
		key, err := p.readKeyEq(p.skipHS)
		if err != nil {
			return fmt.Errorf("line %d: %w", lineNo, err)
		}
		if err := p.parseField(prof, key); err != nil {
			return fmt.Errorf("line %d: %w", lineNo, err)
		}
		p.skipHS()
		if len(p.s) > 0 && p.s[0] != '\n' && p.s[0] != '#' {
			return fmt.Errorf("line %d: unexpected %q after the value of %q", lineNo, p.s[0], key)
		}
		p.skipToEOL()
	}
}

func (p *tomlParser) parseField(prof *Profile, key string) (err error) {
	switch dst := map[string]any{
		"name": &prof.Name, "default_model": &prof.DefaultModel, "prompt_header": &prof.PromptHeader, "permissions": &prof.PermissionsPreset,
		"context_sources": &prof.ContextSources, "skill_packs": &prof.SkillPacks, "tool_packs": &prof.ToolPacks,
		"schema_version": &prof.SchemaVersion, "allow_project_hooks": &prof.AllowProjectHooks, "mcp_servers": &prof.MCPServers,
	}[key].(type) {
	case *string:
		*dst, err = p.readString()
	case *[]string:
		*dst, err = readList(p, "[", "]", p.readString)
	case *int:
		*dst, err = p.readInt()
	case *bool:
		*dst, err = p.readBool()
	case *[]MCPServerSpec:
		*dst, err = readList(p, "[", "]", p.readMCPServer)
	default:
		return fmt.Errorf("profile: unknown key %q", key)
	}
	return err
}

func (p *tomlParser) readKey() (string, error) {
	end := strings.IndexAny(p.s, "= \t\n")
	if end < 0 {
		end = len(p.s)
	}
	key := p.s[:end]
	if key == "" {
		return "", errors.New("empty key")
	}
	if bad := strings.IndexFunc(key, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	}); bad >= 0 {
		return "", fmt.Errorf("invalid key character %q", key[bad])
	}
	p.s = p.s[end:]
	return key, nil
}

var escChars = map[byte]byte{'n': '\n', 't': '\t'}

func (p *tomlParser) readString() (string, error) {
	if p.consume(`"""`) {
		if p.consume("\n") {
			p.line++
		}
		body, rest, ok := strings.Cut(p.s, `"""`)
		if !ok {
			return "", errors.New("unterminated triple-quoted string")
		}
		p.line, p.s = p.line+strings.Count(body, "\n"), rest
		return body, nil
	}
	if !p.consume(`"`) {
		return "", errors.New("expected string")
	}
	var b strings.Builder
	for i := 0; i < len(p.s); i++ {
		switch c := p.s[i]; {
		case c == '"':
			p.s = p.s[i+1:]
			return b.String(), nil
		case c == '\\' && i+1 < len(p.s):
			i++
			ch := p.s[i]
			if repl, ok := escChars[ch]; ok {
				ch = repl
			}
			b.WriteByte(ch)
		case c == '\n':
			return "", errors.New("unterminated string")
		default:
			b.WriteByte(c)
		}
	}
	return "", errors.New("unterminated string")
}

func (p *tomlParser) readBool() (bool, error) {
	if p.consume("true") {
		return true, nil
	}
	if p.consume("false") {
		return false, nil
	}
	return false, errors.New("expected true or false")
}

func (p *tomlParser) readInt() (int, error) {
	end := strings.IndexFunc(p.s, func(r rune) bool { return r < '0' || r > '9' })
	if end < 0 {
		end = len(p.s)
	}
	if end == 0 {
		return 0, errors.New("expected integer")
	}
	n, err := strconv.Atoi(p.s[:end])
	p.s = p.s[end:]
	return n, err
}

func readList[T any](p *tomlParser, openTok, closeTok string, elem func() (T, error)) ([]T, error) {
	if !p.consume(openTok) {
		return nil, fmt.Errorf("expected '%s'", openTok)
	}
	var out []T
	for {
		p.skipSpace()
		if len(p.s) == 0 {
			return nil, fmt.Errorf("unterminated %s", closeTok)
		}
		if p.consume(closeTok) {
			return out, nil
		}
		v, err := elem()
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		p.skipSpace()
		p.consume(",")
	}
}

func (p *tomlParser) readMCPServer() (MCPServerSpec, error) {
	var spec MCPServerSpec
	strFields := map[string]*string{"name": &spec.Name, "cmd": &spec.Cmd, "sha256": &spec.SHA256, "discovery": &spec.Discovery}
	_, err := readList(p, "{", "}", func() (struct{}, error) {
		key, err := p.readKeyEq(p.skipSpace)
		if err != nil {
			return struct{}{}, err
		}
		if key == "args" {
			if p.s[0] != '[' {
				return struct{}{}, fmt.Errorf("profile: mcp_servers key %q must be an array of strings", key)
			}
			spec.Args, err = readList(p, "[", "]", p.readString)
			return struct{}{}, err
		}
		dst, known := strFields[key]
		if !known {
			return struct{}{}, fmt.Errorf("profile: unknown mcp_servers key %q", key)
		}
		if p.s[0] != '"' {
			return struct{}{}, fmt.Errorf("profile: mcp_servers key %q must be a string", key)
		}
		*dst, err = p.readString()
		return struct{}{}, err
	})
	return spec, err
}
