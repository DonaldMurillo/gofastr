package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// merge has an empty number or repo when the call did not spell it out.
type merge struct {
	repo, number string
	stack        bool // lands the pull requests below it too
	layered      bool // finds those layers itself, so GitHub has to list them
	permitted    bool // quotes the user's permission
}

type event struct {
	CWD       string `json:"cwd"`
	ToolName  string `json:"tool_name"`
	ToolInput input  `json:"tool_input"`
	ToolCall  struct {
		Name string `json:"name"`
		Args input  `json:"args"`
	} `json:"toolCall"`
}

type input map[string]any

func (in input) text(names ...string) string {
	for _, name := range names {
		switch v := in[name].(type) {
		case string:
			return v
		case float64, json.Number:
			return fmt.Sprint(v)
		}
	}
	return ""
}

// script is the shell text a tool runs, quoted when it is an argument list.
func (in input) script() string {
	for _, name := range []string{"command", "cmd", "CommandLine"} {
		switch v := in[name].(type) {
		case string:
			return v
		case []any:
			words := make([]string, len(v))
			for i, w := range v {
				words[i] = "'" + strings.ReplaceAll(fmt.Sprint(w), "'", `'\''`) + "'"
			}
			return strings.Join(words, " ")
		}
	}
	return ""
}

var (
	mergeTool  = regexp.MustCompile(`(?i)merge_pull_request|pull_request_merge$|enable_(?:pr_)?auto_merge`)
	apiMerge   = regexp.MustCompile(`^(.*?)pulls/([^/]+)/(merge-async|merge|ccr/auto_merge)(?:[?#].*)?$`)
	graphMerge = regexp.MustCompile(`\b(?:mergePullRequest|enablePullRequestAutoMerge|enqueuePullRequest)\b`)
	putFlag    = regexp.MustCompile(`(?i)^(?:-X|--method=|--request=)["']?PUT$`)
	repoPath   = regexp.MustCompile(`repos/([^/]+/[^/]+)/$`)
	pullURL    = regexp.MustCompile(`^(?:https?://)?github\.com/([^/]+/[^/]+)/pull/(\d+)`)
	repoName   = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)
	number     = regexp.MustCompile(`^#?(\d+)$`)
	remoteURL  = regexp.MustCompile(`[/:]([\w.-]+/[\w.-]+?)(?:\.git)?/?$`)
	assignment = regexp.MustCompile(`^[A-Za-z_]\w*=`)
)

func repoFromURL(url string) string {
	if m := remoteURL.FindStringSubmatch(url); m != nil {
		return m[1]
	}
	return ""
}

// cleanRepo returns owner/name, or "" when s does not spell one out.
func cleanRepo(s string) string {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	s = strings.TrimSuffix(strings.TrimPrefix(s, "github.com/"), ".git")
	if !repoName.MatchString(s) {
		return ""
	}
	return s
}

func cleanNumber(s string) string {
	if m := number.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

// merges lists what the event would merge; origin names a directory's repo.
func merges(ev event, origin func(dir string) string) []merge {
	tool, in := ev.ToolName, ev.ToolInput
	if tool == "" {
		tool, in = ev.ToolCall.Name, ev.ToolCall.Args
	}
	if mergeTool.MatchString(tool) {
		repo := in.text("repository_full_name", "repository")
		if repo == "" {
			repo = in.text("owner") + "/" + in.text("repo")
		}
		stack := in["stack"] != nil && in["stack"] != false
		return []merge{{
			repo:    cleanRepo(repo),
			number:  cleanNumber(in.text("pullNumber", "pull_number", "pr_number", "number")),
			stack:   stack,
			layered: stack,
		}}
	}
	s := shell{place: place{dir: ev.CWD}, origin: origin}
	if s.dir == "" {
		s.dir = "."
	}
	for _, c := range parseShell(in.script()) {
		s.read(c)
	}
	return s.found
}

type place struct {
	dir  string            // "" once it cannot be known
	vars map[string]string // exported so far, "" once it cannot be known
}

// shell tracks which repository a script's commands are about.
type shell struct {
	place
	outer  []place // of the subshells around this command
	origin func(dir string) string
	found  []merge
}

// variable looks a name up the way a program started here would see it.
func (s *shell) variable(name string, env map[string]string) (value string, set bool) {
	for _, vars := range []map[string]string{env, s.vars} {
		if v, ok := vars[name]; ok {
			return v, true
		}
	}
	v := os.Getenv(name)
	return v, v != ""
}

func (s *shell) here(env map[string]string) string {
	if v, ok := s.variable("GH_REPO", env); ok {
		return cleanRepo(v)
	}
	if s.dir == "" {
		return ""
	}
	return s.origin(s.dir)
}

var (
	declares = []string{"export", "declare", "typeset", "readonly", "local", "read", "unset"}
	keywords = []string{"if", "then", "elif", "else", "while", "until", "do", "!", "{"}
)

// declare follows the variables a command leaves set. Only a plain export
// surely reaches the programs after it, so anything else makes them unknown.
func (s *shell) declare(c command) {
	for len(c) > 0 && slices.Contains(keywords, c[0]) {
		c = c[1:]
	}
	if len(c) == 0 {
		return
	}
	plain := c[0] == "export" && !slices.ContainsFunc(c, func(w string) bool { return strings.HasPrefix(w, "-") })
	if !slices.Contains(declares, c[0]) && slices.ContainsFunc(c, func(w string) bool { return !assignment.MatchString(w) }) {
		return
	}
	s.vars = maps.Clone(s.vars)
	for _, w := range c {
		name, value, _ := strings.Cut(w, "=")
		if !plain {
			value = ""
		}
		if s.vars == nil {
			s.vars = map[string]string{}
		}
		s.vars[name] = value
	}
}

// permits rejects a flag such as 1, a variable and the placeholder.
func permits(quote string) bool {
	return !strings.ContainsAny(quote, "$`<>") && strings.IndexFunc(quote, unicode.IsLetter) >= 0
}

func (s *shell) read(c command) {
	switch {
	case c[0] == open:
		s.outer = append(s.outer, s.place)
		return
	case c[0] == end && len(s.outer) > 0:
		last := len(s.outer) - 1
		s.place, s.outer = s.outer[last], s.outer[:last]
		return
	}
	env := map[string]string{}
	add := func(m merge) {
		m.permitted = permits(env["MERGE_PERMISSION"])
		s.found = append(s.found, m)
	}
	for i, w := range c {
		args := c[i+1:]
		if name, value, _ := strings.Cut(w, "="); assignment.MatchString(w) {
			env[name] = value
			continue
		}
		switch path.Base(w) {
		case "cd", "pushd", "popd":
			s.chdir(args)
			return
		case "gh":
			s.gh(args, env, add)
			return
		case "curl":
			api(args, "", add)
			return
		case "stack.sh":
			s.stackScript(args, env, add)
			return
		}
	}
	s.declare(c)
}

// stackScript reads scripts/stack.sh, which has its own default repository.
func (s *shell) stackScript(args []string, env map[string]string, add func(merge)) {
	if len(args) == 0 || args[0] != "merge" {
		return
	}
	repo, ok := s.variable("GOFASTR_REPO", env)
	if !ok {
		repo = "DonaldMurillo/gofastr"
	}
	add(merge{repo: cleanRepo(repo), number: firstNumber(args[1:]), stack: true})
}

func (s *shell) chdir(args []string) {
	if len(args) != 1 || strings.ContainsAny(args[0], "$`~*?") || args[0] == "-" {
		s.dir = ""
		return
	}
	if filepath.IsAbs(args[0]) || strings.HasPrefix(args[0], "/") {
		s.dir = args[0]
	} else if s.dir != "" {
		s.dir = filepath.Join(s.dir, args[0])
	}
}

// withValue are the gh flags that take the next word.
var withValue = []string{
	"-R", "--repo", "-b", "--body", "-F", "--body-file", "-t", "--subject",
	"-A", "--author-email", "--match-head-commit",
}

func ghArgs(args []string) (names []string, flags map[string]string) {
	flags = map[string]string{}
	for i := 0; i < len(args); i++ {
		w := args[i]
		if !strings.HasPrefix(w, "-") {
			names = append(names, w)
			continue
		}
		if strings.HasPrefix(w, "-R") && len(w) > 2 {
			w = "-R=" + strings.TrimPrefix(w[2:], "=")
		}
		flag, value, attached := strings.Cut(w, "=")
		if !attached && slices.Contains(withValue, flag) && i+1 < len(args) {
			i++
			value = args[i]
		}
		if flag == "-R" {
			flag = "--repo"
		}
		flags[flag] = value
	}
	return names, flags
}

func (s *shell) gh(args []string, env map[string]string, add func(merge)) {
	if len(args) > 0 && args[0] == "api" {
		api(args[1:], s.here(env), add)
		return
	}
	names, flags := ghArgs(args)
	for _, harmless := range []string{"--help", "-h", "--disable-auto"} {
		if _, ok := flags[harmless]; ok {
			return
		}
	}
	if len(names) < 2 || names[1] != "merge" || names[0] != "pr" && names[0] != "stack" {
		return
	}
	m := merge{stack: names[0] == "stack", number: firstNumber(names[2:])}
	if repo, ok := flags["--repo"]; ok {
		m.repo = cleanRepo(repo)
	} else {
		m.repo = s.here(env)
	}
	if len(names) > 2 {
		if u := pullURL.FindStringSubmatch(names[2]); u != nil {
			m.repo, m.number = u[1], u[2]
		}
	}
	add(m)
}

func firstNumber(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return cleanNumber(args[0])
}

// api reads the arguments of gh api or curl.
func api(args []string, here string, add func(merge)) {
	put := false
	graph := slices.ContainsFunc(args, func(w string) bool { return strings.HasSuffix(w, "graphql") })
	for i, w := range args {
		put = put || putFlag.MatchString(w) ||
			i > 0 && slices.Contains([]string{"-X", "--method", "--request"}, args[i-1]) && strings.EqualFold(w, "PUT")
		if graph && graphMerge.MatchString(w) {
			add(merge{})
		}
	}
	if !put {
		return
	}
	for _, w := range args {
		m := apiMerge.FindStringSubmatch(w)
		if m == nil {
			continue
		}
		got := merge{number: cleanNumber(m[2]), stack: m[3] == "merge-async"}
		if r := repoPath.FindStringSubmatch(m[1]); r != nil {
			got.repo = cleanRepo(r[1])
			if r[1] == "{owner}/{repo}" {
				got.repo = here
			}
		}
		add(got)
	}
}
