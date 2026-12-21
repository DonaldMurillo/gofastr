package doctorcmd

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

const schemaVersion = 1

type report struct {
	Schema    int             `json:"schema"`
	Project   string          `json:"project"` // module path, or the directory name without a go.mod
	Framework string          `json:"framework,omitempty"`
	Usage     analyzers.Usage `json:"usage"`
	// Open counts the places in Questions.
	Open      int        `json:"open"`
	Questions []asked    `json:"questions"`
	Answered  []answered `json:"answered"`
	// Settings are the rules gofastr.settings.yml relaxes.
	Settings []string `json:"settings"`
	// Other counts the findings doctor has no question for.
	Other int `json:"other"`
	// Errors are the files and analyzers that could not be read or run.
	Errors []string `json:"errors"`
}

type asked struct {
	Topic   string  `json:"topic"`
	Rule    string  `json:"rule"`
	Ask     string  `json:"ask"`
	Instead string  `json:"instead"`
	Places  []place `json:"places"`
}

type place struct {
	File     string             `json:"file"`
	Line     int                `json:"line"`
	Severity contracts.Severity `json:"severity"`
	Message  string             `json:"message"`
	Evidence map[string]string  `json:"evidence,omitempty"`
}

type answered struct {
	Topic string `json:"topic"`
	Ask   string `json:"ask"`
	contracts.Waiver
}

type options struct {
	root   string
	topics []string
	json   bool
	all    bool
	strict bool
	help   bool
}

// RunDoctor runs `gofastr doctor` on args. It exits 0 with questions open,
// 1 when part of the project could not be read or --strict is set and a
// question is open, and 2 on bad usage or an unreadable settings file.
func RunDoctor(args []string) {
	opts, err := parseArgs(args)
	if err != nil {
		usageFail(slices.Contains(args, "--json"), "%v", err)
		return
	}
	if opts.help {
		printUsage()
		return
	}
	r, err := examine(opts.root, opts.topics)
	if err != nil {
		usageFail(opts.json, "%v", err)
		return
	}
	if opts.json {
		if err := cli.EmitJSON(r); err != nil {
			cli.Fail("write JSON: %v", err)
			cli.OsExit(2)
			return
		}
	} else {
		render(r, opts.all)
	}
	if len(r.Errors) > 0 || (opts.strict && r.Open > 0) {
		cli.OsExit(1)
	}
}

func usageFail(jsonMode bool, format string, args ...any) {
	if jsonMode {
		if err := cli.EmitJSON(map[string]string{"error": fmt.Sprintf(format, args...)}); err != nil {
			cli.Fail("write JSON: %v", err)
		}
	}
	cli.Fail(format, args...)
	cli.OsExit(2)
}

func parseArgs(args []string) (options, error) {
	opts := options{root: "."}
	sawRoot := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--topic" {
			if i+1 >= len(args) || cli.IsFlagToken(args[i+1]) {
				return opts, cli.NeedsValue("--topic")
			}
			i++
			arg = "--topic=" + args[i]
		}
		value, isTopic := strings.CutPrefix(arg, "--topic=")
		switch {
		case arg == "--help" || arg == "-h":
			opts.help = true
		case arg == "--json":
			opts.json = true
		case arg == "--all":
			opts.all = true
		case arg == "--strict":
			opts.strict = true
		case isTopic:
			for name := range strings.SplitSeq(value, ",") {
				if !slices.Contains(topicIDs(), name) {
					return opts, fmt.Errorf("unknown topic %q: the topics are %s", name, strings.Join(topicIDs(), ", "))
				}
				opts.topics = append(opts.topics, name)
			}
		case cli.IsFlagToken(arg):
			return opts, fmt.Errorf("unknown flag %s: run `gofastr doctor --help`", arg)
		case sawRoot:
			return opts, fmt.Errorf("gofastr doctor reads one directory, got %q as well as %q", arg, opts.root)
		default:
			info, err := os.Stat(arg)
			if err != nil || !info.IsDir() {
				return opts, fmt.Errorf("%q is not a directory", arg)
			}
			opts.root, sawRoot = arg, true
		}
	}
	return opts, nil
}

func topicIDs() []string {
	ids := make([]string, len(topics))
	for i, t := range topics {
		ids[i] = t.id
	}
	return ids
}

func examine(root string, only []string) (*report, error) {
	cfg, err := contracts.LoadConfig(root, "")
	if err != nil {
		return nil, err
	}
	pass, err := contracts.NewPass(root, cfg)
	if err != nil {
		return nil, err
	}
	found, err := contracts.Run(pass, contracts.RunOptions{})
	if err != nil {
		return nil, err
	}
	name := pass.ModulePath
	if name == "" {
		name = filepath.Base(pass.Root)
	}
	r := &report{
		Schema: schemaVersion, Project: name, Usage: analyzers.ReadUsage(pass),
		Questions: []asked{}, Answered: []answered{},
		Settings: append([]string{}, found.Relaxations...), Errors: append([]string{}, found.Errors...),
	}
	if version, _, err := project.GoModGofastrVersion(root); err == nil {
		r.Framework = version
	}
	unread := pass.Unparsed()
	files := make([]string, 0, len(unread))
	for file := range unread {
		files = append(files, file)
	}
	slices.Sort(files)
	for _, file := range files {
		r.Errors = append(r.Errors, fmt.Sprintf("%s: %s", file, unread[file]))
	}

	slices.SortStableFunc(found.Waivers, func(a, b contracts.Waiver) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line))
	})
	byRule := map[string][]place{}
	for _, d := range found.Diagnostics {
		byRule[d.RuleID] = append(byRule[d.RuleID], place{File: d.File, Line: d.Line, Severity: d.Severity, Message: d.Message, Evidence: d.Evidence})
	}
	known := map[string]bool{}
	for _, t := range topics {
		for _, q := range t.questions {
			known[q.rule] = true
			if len(only) > 0 && !slices.Contains(only, t.id) {
				continue
			}
			for _, w := range found.Waivers {
				if w.Rule == q.rule {
					r.Answered = append(r.Answered, answered{Topic: t.id, Ask: q.ask, Waiver: w})
				}
			}
			if places := byRule[q.rule]; len(places) > 0 {
				r.Open += len(places)
				r.Questions = append(r.Questions, asked{Topic: t.id, Rule: q.rule, Ask: q.ask, Instead: q.instead, Places: places})
			}
		}
	}
	for rule, places := range byRule {
		if !known[rule] {
			r.Other += len(places)
		}
	}
	return r, nil
}
