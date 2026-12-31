package verifycmd

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/core/settings"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
	"github.com/DonaldMurillo/gofastr/internal/settingslock"
)

// RunDefer records one decision or inspects the existing production checklist.
func RunDefer(args []string) {
	if cli.HasHelpFlag(args) {
		fmt.Println(`Usage: gofastr defer <rule> --route "GET /path" --reason "why"
       gofastr defer --list [--json]
       gofastr defer --clean

Choose one exact target for the rule. Use --route, --entity, --permission,
--role, --event or --hook "entity hookType". A page target uses --route /path.
Use --root <dir> to select a project. See gofastr docs contracts.`)
		return
	}
	if err := runDefer(args); err != nil {
		failRun(cli.HasFlagBeforeTerminator(args, "--json"), "%v", err)
		cli.OsExit(2)
	}
}

func runDefer(args []string) error {
	fs := flag.NewFlagSet("defer", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	root := fs.String("root", ".", "project directory")
	list := fs.Bool("list", false, "list deferred requirements")
	clean := fs.Bool("clean", false, "remove resolved entries")
	machine := fs.Bool("json", false, "JSON listing")
	var selector, target, rule, reason string
	fs.Func("reason", "reason for deferral", func(value string) error {
		if reason != "" || strings.TrimSpace(value) == "" || strings.HasPrefix(value, "--") {
			return fmt.Errorf("provide one non-empty reason")
		}
		reason = value
		return nil
	})
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		rule, args = args[0], args[1:]
	}
	registerSelectors(fs, &selector, &target)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *root == "" || invalidDeferMode(*machine, *list, *clean, rule, selector, reason) {
		return fmt.Errorf("invalid combination of arguments. See gofastr defer --help")
	}
	if *list {
		return listDeferred(*root, "", *machine, false)
	}
	if *clean {
		return editDeferrals(*root, nil)
	}
	if rule == "" || selector == "" || reason == "" {
		return fmt.Errorf("provide a rule, one target and --reason. See gofastr defer --help")
	}
	return editDeferrals(*root, &contracts.Deferral{RuleID: rule, Selector: selector, Target: target, Reason: reason})
}

func scanDeferred(root string, cfg *contracts.Config) (*contracts.Report, error) {
	if len(cfg.Deferrals) == 0 {
		return &contracts.Report{}, nil
	}
	p, err := contracts.NewPass(root, cfg)
	if err != nil {
		return nil, err
	}
	r, err := contracts.Run(p, contracts.RunOptions{})
	if err != nil {
		return nil, err
	}
	if len(r.Errors) > 0 {
		return nil, fmt.Errorf("incomplete analysis: %s", strings.Join(r.Errors, ", "))
	}
	return r, nil
}

// listDeferred prints the deferred requirements. takesConfig reports whether
// the running command has a --config flag to name in a refusal.
func listDeferred(root, path string, machine, takesConfig bool) error {
	cfg, err := contracts.LoadConfig(root, path)
	if err != nil {
		return err
	}
	if takesConfig {
		cfg.CommandFlags = []string{"--config " + cli.ShellWord(cfg.Path)}
	}
	if path == "" && cfg.Path != "" {
		root = filepath.Dir(cfg.Path)
	}
	r, err := scanDeferred(root, cfg)
	if err != nil {
		return err
	}
	if machine {
		if r.Deferred == nil {
			r.Deferred = []contracts.DeferredRequirement{}
		}
		return cli.EmitJSON(map[string]any{"config": cfg.Path, "pending": r.PendingDeferrals(), "deferred": r.Deferred})
	}
	cli.Print(r.FormatDeferred())
	return nil
}

// editDeferrals validates the complete candidate before replacing the original.
// Keep source lines for all unrelated settings, including comments and secrets.
func editDeferrals(root string, add *contracts.Deferral) error {
	f, ok, err := settings.Find(root, "contracts")
	if err != nil {
		return err
	}
	path := filepath.Join(root, settings.FileName)
	if ok {
		path = f.Path
	}
	lock, err := settingslock.Acquire(path)
	if err != nil {
		return err
	}
	defer lock.Close()
	mode, data, f, cfg, err := readSettings(path)
	if err != nil {
		return err
	}
	remove, err := resolvedLines(filepath.Dir(path), cfg, add)
	if err != nil {
		return err
	}
	if add == nil && len(remove) == 0 {
		return nil
	}
	updated, err := spliceDeferrals(string(data), f.Section("contracts"), add, remove)
	if err != nil {
		return err
	}
	want := len(cfg.Deferrals) - len(remove)
	if add != nil {
		want++
	}
	if err := writeSettings(path, mode, data, updated, want); err != nil {
		return err
	}
	if add != nil {
		cli.Success("Deferred %s for %s in %s. Unresolved work blocks gofastr build.", add.RuleID, add.Target, path)
	} else {
		cli.Success("Removed %d resolved deferral(s) from %s.", len(remove), path)
	}
	return nil
}

// The settings parser exposes value positions, not a round-trip encoder.
// Insert block mappings at the existing indentation. Cleanup drops only
// the item and its own scalar lines. Never reserialize unrelated YAML.
func spliceDeferrals(doc string, section *coreyaml.Node, add *contracts.Deferral, remove map[int]bool) (string, error) {
	lines, newline := settingsLines(doc)
	var list *coreyaml.Node
	if section != nil {
		list = section.Map["defer"]
	}
	var err error
	if add != nil {
		lines, err = insertDeferral(lines, newline, section, list, add)
	} else {
		lines, err = dropDeferrals(lines, list, remove)
	}
	if err != nil {
		return "", err
	}
	return strings.Join(lines, ""), nil
}

// Keep each terminator with its source line. Like core/yaml, count CRLF once.
func settingsLines(doc string) ([]string, string) {
	var lines []string
	newline := "\n"
	for doc != "" {
		i := strings.IndexAny(doc, "\r\n")
		if i < 0 {
			lines = append(lines, doc)
			break
		}
		end := i + 1
		if strings.HasPrefix(doc[i:], "\r\n") {
			end++
		}
		if len(lines) == 0 {
			newline = doc[i:end]
		}
		lines = append(lines, doc[:end])
		doc = doc[end:]
	}
	return lines, newline
}

func invalidDeferMode(machine, list, clean bool, rule, selector, reason string) bool {
	return machine && !list || list && clean || (list || clean) && (rule != "" || selector != "" || reason != "")
}

func registerSelectors(fs *flag.FlagSet, selector, target *string) {
	for _, key := range []string{"route", "permission", "entity", "role", "event", "hook"} {
		fs.Func(key, "exact target", func(value string) error {
			if *selector != "" {
				return fmt.Errorf("specify exactly one target")
			}
			*selector, *target = key, value
			return nil
		})
	}
}

func readSettings(path string) (mode os.FileMode, data []byte, f settings.File, cfg *contracts.Config, err error) {
	mode = os.FileMode(0o600)
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return 0, nil, f, nil, fmt.Errorf("%s: refusing to edit a symlink or non-regular file", path)
		}
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return 0, nil, f, nil, err
	}
	data, err = os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return 0, nil, f, nil, err
	}
	f, err = settings.Parse(path, data)
	if err != nil {
		return 0, nil, f, nil, err
	}
	cfg, err = contracts.ConfigFromSettings(f)
	if err != nil {
		return 0, nil, f, nil, err
	}
	return mode, data, f, cfg, nil
}

func resolvedLines(root string, cfg *contracts.Config, add *contracts.Deferral) (map[int]bool, error) {
	remove := map[int]bool{}
	if add == nil {
		report, err := scanDeferred(root, cfg)
		if err != nil {
			return nil, err
		}
		if report.Unparsed != 0 {
			return nil, fmt.Errorf("cannot clean with %d unparsed files", report.Unparsed)
		}
		for _, d := range report.Deferred {
			if d.Status == "resolved" {
				remove[d.Line] = true
			}
		}
		if len(remove) == 0 {
			cli.Info("No resolved deferrals to remove.")
			return nil, nil
		}
	}
	return remove, nil
}

func writeSettings(path string, mode os.FileMode, data []byte, updated string, want int) error {
	candidate, err := settings.Parse(path, []byte(updated))
	if err != nil {
		return err
	}
	next, err := contracts.ConfigFromSettings(candidate)
	if err != nil {
		return err
	}

	if len(next.Deferrals) != want {
		return fmt.Errorf("could not safely edit contracts.defer in %s", path)
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular settings file", path)
	}
	current, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if !bytes.Equal(current, data) {
		return fmt.Errorf("%s changed during analysis, retry the edit", path)
	}
	if err := atomicfile.WriteFile(path, []byte(updated), atomicfile.Mode(mode)); err != nil {
		return err
	}
	return nil
}

func insertDeferral(lines []string, newline string, section, list *coreyaml.Node, add *contracts.Deferral) ([]string, error) {
	pos, indent := len(lines), 2
	var insert []string
	switch {
	case section == nil:
		insert = append(insert, "contracts:")
	case len(section.Map) == 0:
		pos = section.Line
		indent = section.Column + 1
	case list == nil:
		pos = section.Line - 1
		indent = section.Column - 1
	case len(list.List) == 0:
		pos = list.Line
		line := lines[pos-1]
		before, after, ok := strings.Cut(line, "[]")
		if !ok {
			return nil, fmt.Errorf("write the empty contracts.defer list as []")
		}
		lines[pos-1] = strings.TrimRight(before, " ") + after
		indent = section.Column - 1
	default:
		last := list.List[len(list.List)-1]
		pos = last.Line
		for _, v := range last.Map {
			pos = max(pos, v.Line)
		}
		indent = list.Column - 3
	}
	if list == nil {
		insert = append(insert, strings.Repeat(" ", indent)+"defer:")
	}
	pad := strings.Repeat(" ", indent+2)
	insert = append(insert, pad+fmt.Sprintf("- rule: %q", add.RuleID), pad+fmt.Sprintf("  %s: %q", add.Selector, add.Target), pad+fmt.Sprintf("  reason: %q", add.Reason))
	if pos > 0 && !strings.HasSuffix(lines[pos-1], "\r") && !strings.HasSuffix(lines[pos-1], "\n") {
		lines[pos-1] += newline
	}
	return slices.Insert(lines, pos, strings.Join(insert, newline)+newline), nil
}

func dropDeferrals(lines []string, list *coreyaml.Node, remove map[int]bool) ([]string, error) {
	drop := map[int]bool{}
	for _, item := range list.List {
		if !remove[item.Line] {
			continue
		}
		// A dash by itself occupies the previous non-comment line.
		first, err := itemStart(lines, item.Line)
		if err != nil {
			return nil, err
		}
		drop[first] = true
		for _, v := range item.Map {
			drop[v.Line] = true
		}
	}
	if len(remove) == len(list.List) {
		if err := emptyList(lines, list.Line); err != nil {
			return nil, err
		}
	}
	kept := lines[:0]
	for i, line := range lines {
		if !drop[i+1] {
			kept = append(kept, line)
		}
	}
	return kept, nil
}

func itemStart(lines []string, line int) (int, error) {
	first := line
	if !strings.HasPrefix(strings.TrimSpace(lines[first-1]), "-") {
		for first--; first > 0; first-- {
			text := strings.TrimSpace(lines[first-1])
			if text != "" && !strings.HasPrefix(text, "#") {
				break
			}
		}
	}
	if first == 0 || !strings.HasPrefix(strings.TrimSpace(lines[first-1]), "-") {
		return 0, fmt.Errorf("cannot safely locate deferral at line %d", line)
	}
	return first, nil
}

func emptyList(lines []string, line int) error {
	key := line - 1
	for key > 0 {
		line := strings.TrimSpace(lines[key-1])
		if line != "" && !strings.HasPrefix(line, "#") {
			break
		}
		key--
	}
	if key == 0 {
		return fmt.Errorf("cannot locate contracts.defer key")
	}
	before, after, ok := strings.Cut(lines[key-1], ":")
	if !ok {
		return fmt.Errorf("cannot locate contracts.defer key")
	}
	lines[key-1] = before + ": []" + after
	return nil
}
