package main

import (
	"encoding/json"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// merge is one pull request a tool call would merge. An empty number or
// repo means the call did not spell it out.
type merge struct {
	repo, number string
	stack        bool // lands the pull requests below it too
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
		case float64:
			b, _ := json.Marshal(v)
			return string(b)
		}
	}
	return ""
}

// script is the shell text a tool runs. A harness that passes an argument
// list has its script in the element after -c.
func (in input) script() string {
	for _, name := range []string{"command", "cmd", "CommandLine"} {
		list, ok := in[name].([]any)
		if !ok {
			continue
		}
		var words []string
		for _, v := range list {
			s, _ := v.(string)
			words = append(words, "'"+strings.ReplaceAll(s, "'", `'\''`)+"'")
		}
		return strings.Join(words, " ")
	}
	return in.text("command", "cmd", "CommandLine")
}

var (
	mergeTool  = regexp.MustCompile(`(?i)merge_pull_request|enable_(?:pr_)?auto_merge`)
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
		repo := in.text("repository_full_name")
		if repo == "" {
			repo = in.text("owner") + "/" + in.text("repo")
		}
		return []merge{{
			repo:   cleanRepo(repo),
			number: cleanNumber(in.text("pullNumber", "pull_number", "pr_number", "number")),
		}}
	}
	s := shell{dir: ev.CWD, origin: origin}
	if s.dir == "" {
		s.dir = "."
	}
	for _, c := range parseShell(in.script()) {
		s.read(c)
	}
	return s.found
}

// shell follows a script far enough to know which repository a command
// without one is about.
type shell struct {
	dir    string // "" once it cannot be known
	ghRepo string // GH_REPO, when the script sets it
	setsGH bool
	origin func(dir string) string
	found  []merge
}

func (s *shell) here(env map[string]string) string {
	if v, ok := env["GH_REPO"]; ok {
		return cleanRepo(v)
	}
	if s.setsGH {
		return cleanRepo(s.ghRepo)
	}
	if s.dir == "" {
		return ""
	}
	return s.origin(s.dir)
}

func (s *shell) read(c command) {
	env := map[string]string{}
	bare := true
	for _, w := range c {
		if assignment.MatchString(w) {
			name, value, _ := strings.Cut(w, "=")
			env[name] = value
		} else if w != "export" {
			bare = false
		}
	}
	if v, ok := env["GH_REPO"]; ok && bare {
		s.ghRepo, s.setsGH = v, true
	}
	// It has to hold words: no flag such as 1, no variable, and not the
	// placeholder from the refusal.
	permission := env["MERGE_PERMISSION"]
	permitted := !strings.ContainsAny(permission, "$`<>") && strings.IndexFunc(permission, unicode.IsLetter) >= 0
	add := func(m merge) {
		m.permitted = permitted
		s.found = append(s.found, m)
	}
	for i, w := range c {
		args := c[i+1:]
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
			if len(args) > 0 && args[0] == "merge" {
				repo, ok := env["GOFASTR_REPO"]
				if !ok {
					repo = "DonaldMurillo/gofastr"
				}
				add(merge{repo: cleanRepo(repo), number: firstNumber(args[1:]), stack: true})
			}
			return
		}
	}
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

// withValue are the flags of gh and gh pr merge that take the next word.
var withValue = []string{
	"-R", "--repo", "-b", "--body", "-F", "--body-file", "-t", "--subject",
	"-A", "--author-email", "--match-head-commit",
}

func (s *shell) gh(args []string, env map[string]string, add func(merge)) {
	var names []string
	repo, repoSet, harmless := "", false, false
	if len(args) > 0 && args[0] == "api" {
		api(args[1:], s.here(env), add)
		return
	}
	for i := 0; i < len(args); i++ {
		w := args[i]
		flag, value, attached := strings.Cut(w, "=")
		switch {
		case !strings.HasPrefix(w, "-"):
			names = append(names, w)
		case w == "--help" || w == "-h" || w == "--disable-auto":
			harmless = true
		case strings.HasPrefix(w, "-R") && len(w) > 2:
			repo, repoSet = strings.TrimPrefix(w[2:], "="), true
		case slices.Contains(withValue, flag):
			if !attached && i+1 < len(args) {
				i++
				value = args[i]
			}
			if flag == "-R" || flag == "--repo" {
				repo, repoSet = value, true
			}
		}
	}
	if harmless || len(names) < 2 || names[1] != "merge" || names[0] != "pr" && names[0] != "stack" {
		return
	}
	m := merge{stack: names[0] == "stack", number: firstNumber(names[2:])}
	if repoSet {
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

// api finds merges among the arguments of gh api or curl.
func api(args []string, here string, add func(merge)) {
	put := false
	for i, w := range args {
		put = put || putFlag.MatchString(w) ||
			i > 0 && slices.Contains([]string{"-X", "--method", "--request"}, args[i-1]) && strings.EqualFold(w, "PUT")
		if graphMerge.MatchString(w) {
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
