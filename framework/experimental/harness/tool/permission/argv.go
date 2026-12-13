package permission

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

const (
	globRootFlag = "--root"
	grepPathFlag = "--path"
	grepGlobFlag = "--glob"
)

// ArgvSummary spells a tool call as the string permission rules match, prompts show and quiet mode parses.
func ArgvSummary(toolName string, args []byte) string {
	switch toolName {
	case "Bash":
		var bashLike struct {
			Cmd string            `json:"cmd"`
			Cwd string            `json:"cwd"`
			Env map[string]string `json:"env"`
		}
		if decodeArgs(args, &bashLike) && bashLike.Cmd != "" {
			return bashSummary(bashLike.Cmd, bashLike.Cwd, bashLike.Env)
		}
	case "Read", "Write", "Edit", "Ls":
		var pathLike struct {
			Path string `json:"path"`
		}
		if decodeArgs(args, &pathLike) && pathLike.Path != "" {
			return toolName + ":" + pathLike.Path
		}
	case "Glob":
		var glob struct {
			Pattern string `json:"pattern"`
			Root    string `json:"root"`
		}
		if decodeArgs(args, &glob) && glob.Pattern != "" {
			return "Glob:" + searchSummary(glob.Pattern, globRootFlag, glob.Root)
		}
	case "Grep":
		var grep struct {
			Pattern string `json:"pattern"`
			Path    string `json:"path"`
			Glob    string `json:"glob"`
		}
		if decodeArgs(args, &grep) && grep.Pattern != "" {
			return "Grep:" + searchSummary(grep.Pattern, grepPathFlag, grep.Path, grepGlobFlag, grep.Glob)
		}
	case "WebFetch":
		var w struct {
			URL string `json:"url"`
		}
		if decodeArgs(args, &w) && w.URL != "" {
			return "WebFetch:" + w.URL
		}
	}
	return toolName
}

func decodeArgs(data []byte, dst any) bool {
	return len(data) > 0 && json.Unmarshal(data, dst) == nil
}

func bashSummary(cmd, cwd string, env map[string]string) string {
	var b strings.Builder
	if cwd != "" {
		b.WriteString("cd " + quoteWord(cwd, shellSafe) + " && ")
	}
	if len(env) > 0 {
		b.WriteString("env ")
		for _, k := range slices.Sorted(maps.Keys(env)) {
			b.WriteString(quoteWord(k+"="+env[k], shellSafe) + " ")
		}
	}
	b.WriteString(cmd)
	return b.String()
}

func searchSummary(pattern string, flagValues ...string) string {
	var b strings.Builder
	b.WriteString(quoteWord(pattern, searchPlain))
	for i := 0; i+1 < len(flagValues); i += 2 {
		if v := flagValues[i+1]; v != "" {
			b.WriteString(" " + flagValues[i] + " " + quoteWord(v, searchPlain))
		}
	}
	return b.String()
}

func quoteWord(s string, plain func(string) bool) string {
	if plain(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func shellSafe(s string) bool {
	return strings.Trim(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-./:=@%+,") == ""
}

func searchPlain(s string) bool { return !strings.ContainsAny(s, " \t\n\r\v\f'\"\\") }
