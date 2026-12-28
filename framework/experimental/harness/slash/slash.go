package slash

import (
	"errors"
	"fmt"
	"strings"
)

// Cmd is a parsed command: "/skills:foo a b" has Namespace "skills", Name "foo", Args [a b]; "/help" is a built-in.
type Cmd struct {
	IsBuiltin            bool
	Namespace, Name, Raw string
	Args                 []string
}

// Parse parses "/[namespace:]name args..." with double-quoted args and \\, \", \n, \t escapes; ErrNotSlashCommand without a leading "/".
func Parse(input string) (Cmd, error) {
	body, ok := strings.CutPrefix(input, "/")
	if !ok {
		return Cmd{}, ErrNotSlashCommand
	}
	if body == "" {
		return Cmd{}, errors.New("slash: empty command")
	}
	head, rest := body, ""
	if i := strings.IndexAny(body, " \t"); i >= 0 {
		head, rest = body[:i], strings.TrimLeft(body[i:], " \t")
	}
	c := Cmd{Raw: input, Args: splitArgs(rest)}
	if ns, name, hasColon := strings.Cut(head, ":"); hasColon {
		if name == "" {
			return Cmd{}, fmt.Errorf("slash: missing name after %q:", ns)
		}
		c.Namespace, c.Name = ns, name
	} else {
		c.Name, c.IsBuiltin = head, true
	}
	return c, nil
}

var slashEsc = map[byte]byte{'n': '\n', 't': '\t'}

func splitArgs(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && i+1 < len(s):
			i++
			ch := s[i]
			if repl, ok := slashEsc[ch]; ok {
				ch = repl
			}
			cur.WriteByte(ch)
		case c == '"':
			inQuote = !inQuote
		case !inQuote && (c == ' ' || c == '\t'):
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return out
}

// Builtin describes one built-in command.
type Builtin struct{ Name, Description, ArgsHelp string }

// AllBuiltins returns the built-in command catalog clients list; the handlers live elsewhere.
func AllBuiltins() []Builtin {
	return []Builtin{
		{"help", "List all commands grouped by namespace.", ""},
		{"clear", "Clear scrollback (does not affect log).", ""},
		{"compact", "Trigger history compaction now.", ""},
		{"cost", "Detailed cost breakdown for the current session.", ""},
		{"model", "Set the active model.", "<model-id>"},
		{"profile", "Show the active profile + skills/MCP/tools loaded.", ""},
		{"quit", "Exit the harness (two-step confirm).", ""},
		{"web", "Show the --web URL (and copy to clipboard).", ""},
		{"health", "Status of every subsystem.", ""},
		{"tasks", "Show the agent's current TaskList plan in a modal.", ""},
	}
}

// AllNamespaces returns the namespaces reserved by the harness.
func AllNamespaces() []string {
	return []string{"skills", "agents", "profiles", "sessions", "mcp", "permissions"}
}

var (
	// ErrNotSlashCommand is returned by Parse for input without a leading "/".
	ErrNotSlashCommand = errors.New("slash: not a slash command")
	// ErrUnknownNamespace reports a namespace nothing has claimed.
	ErrUnknownNamespace = errors.New("slash: unknown namespace")
)
