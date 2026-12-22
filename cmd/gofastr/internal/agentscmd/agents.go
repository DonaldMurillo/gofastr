package agentscmd

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	_ "github.com/DonaldMurillo/gofastr/battery/admin"
	_ "github.com/DonaldMurillo/gofastr/battery/ai"
	_ "github.com/DonaldMurillo/gofastr/battery/auth"
	_ "github.com/DonaldMurillo/gofastr/battery/cache"
	_ "github.com/DonaldMurillo/gofastr/battery/consent"
	_ "github.com/DonaldMurillo/gofastr/battery/desktop"
	_ "github.com/DonaldMurillo/gofastr/battery/email"
	_ "github.com/DonaldMurillo/gofastr/battery/log"
	_ "github.com/DonaldMurillo/gofastr/battery/mdns"
	_ "github.com/DonaldMurillo/gofastr/battery/notify"
	_ "github.com/DonaldMurillo/gofastr/battery/print"
	_ "github.com/DonaldMurillo/gofastr/battery/queue"
	_ "github.com/DonaldMurillo/gofastr/battery/relay"
	_ "github.com/DonaldMurillo/gofastr/battery/rtc"
	_ "github.com/DonaldMurillo/gofastr/battery/search"
	_ "github.com/DonaldMurillo/gofastr/battery/semantic"
	_ "github.com/DonaldMurillo/gofastr/battery/service"
	_ "github.com/DonaldMurillo/gofastr/battery/setup"
	_ "github.com/DonaldMurillo/gofastr/battery/sitesearch"
	_ "github.com/DonaldMurillo/gofastr/battery/storage"
	_ "github.com/DonaldMurillo/gofastr/battery/telemetry"
	_ "github.com/DonaldMurillo/gofastr/battery/webhook"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	_ "github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/agentsinv"
	_ "github.com/DonaldMurillo/gofastr/framework/headless"
	_ "github.com/DonaldMurillo/gofastr/framework/localentity"
	_ "github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/primitives"
)

const (
	agentsAutoStart = "<!-- gofastr-batteries:start -->"
	agentsAutoEnd   = "<!-- gofastr-batteries:end -->"
)

//go:embed embedded/agents-template.md
var agentsTemplate string

var batteriesTable = templateTable(agentsTemplate)

func templateTable(s string) string {
	i, j := strings.Index(s, agentsAutoStart), strings.Index(s, agentsAutoEnd)
	return s[i+len(agentsAutoStart)+1 : j]
}

// BarebonesAgentsMarker heads the barebones AGENTS.md, which has no table.
const BarebonesAgentsMarker = "<!-- gofastr-template: barebones -->"

// RunAgents dispatches the `gofastr agents <subcommand>` family.
func RunAgents(args []string) {
	if cli.HasHelpFlag(args) {
		printAgentsUsage()
		return
	}
	if len(args) == 0 {
		cli.UsageFail("Subcommand required. Usage: gofastr agents [init|sync|skill] [dir]")
	}
	switch args[0] {
	case "init":
		runAgentsInit(args[1:])
	case "sync":
		runAgentsSync(args[1:])
	case "skill":
		runAgentsSkill(args[1:])
	default:
		cli.UsageFail("Unknown subcommand %q. Try `gofastr agents init`, `gofastr agents sync`, or `gofastr agents skill`.", args[0])
	}
}

func agentsDirArg(args []string) string {
	switch {
	case len(args) == 0:
		return "."
	case len(args) > 1:
		cli.Fail("Unexpected argument %q: an agents verb takes at most one directory.", args[1])
	case strings.HasPrefix(args[0], "-"):
		cli.Fail("Unknown flag %q.", args[0])
	default:
		return args[0]
	}
	printAgentsUsage()
	cli.OsExit(2)
	return ""
}

func runAgentsInit(args []string) {
	dir := agentsDirArg(args)
	target := filepath.Join(dir, "AGENTS.md")
	if err := createAgentsMD(dir); err != nil {
		if errors.Is(err, fs.ErrExist) {
			cli.Fail("%s already exists. Use `gofastr agents sync` to refresh.", target)
		} else {
			cli.Fail("Failed to write %s: %v", target, err)
		}
		cli.OsExit(1)
		return
	}
	cli.Success("Wrote %s", target)
	warnMissingMarkdown()
}

func createAgentsMD(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.OpenFile("AGENTS.md", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(BuildAgentsMD(dir)); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func runAgentsSkill(args []string) {
	force := false
	var dirArgs []string
	for _, a := range args {
		if a == "--force" {
			force = true
			continue
		}
		dirArgs = append(dirArgs, a)
	}
	dir := agentsDirArg(dirArgs)
	if err := WriteHostSkill(dir, force); err != nil {
		cli.Fail("Failed to write skill: %v", err)
		cli.OsExit(1)
	}
	cli.Success("Wrote %s/.claude/skills/gofastr-host/SKILL.md", dir)
}

func runAgentsSync(args []string) {
	dir := agentsDirArg(args)
	target := filepath.Join(dir, "AGENTS.md")
	root, err := os.OpenRoot(dir)
	if err != nil {
		cli.Fail("Cannot read %s: %v", target, err)
		cli.Info("Run `gofastr agents init` first.")
		cli.OsExit(1)
		return
	}
	defer root.Close()
	existing, err := readInRoot(root, "AGENTS.md")
	if err != nil {
		cli.Fail("Cannot read %s: %v", target, err)
		cli.Info("Run `gofastr agents init` first.")
		cli.OsExit(1)
		return
	}
	refreshed, changed, err := RefreshAgentsMD(existing)
	if err != nil {
		cli.Fail("Refresh failed: %v", err)
		if bytes.Contains(existing, []byte(BarebonesAgentsMarker)) {
			cli.Info("This is the barebones AGENTS.md, which has no primitive table to sync.")
			cli.Info("Once the app imports framework/ or battery/, delete it and run `gofastr agents init`.")
		}
		cli.OsExit(1)
	}
	if !changed {
		cli.Info("%s already up to date.", target)
		warnMissingMarkdown()
		return
	}
	if err := replaceInRoot(root, "AGENTS.md", refreshed, 0o644); err != nil {
		cli.Fail("Failed to write %s: %v", target, err)
		cli.OsExit(1)
	}
	cli.Success("Refreshed %s", target)
	warnMissingMarkdown()
}

func warnMissingMarkdown() {
	miss := agentsinv.MissingMarkdown()
	if len(miss) == 0 {
		return
	}
	fmt.Println()
	cli.Info("Warning: %d entr%s registered without agents.md content:", len(miss), pluralY(len(miss)))
	for _, e := range miss {
		cli.Info("  - %s:%s (%s): check //go:embed agents.md", e.Kind, e.Name, e.ImportPath)
	}
}

func pluralY(n int) string {
	if n == 1 {
		return "y"
	}
	return "ies"
}

const projectRules = "## Project rules\n\n" +
	"If the project has a `primitives/` registry, use this workflow.\n\n" +
	"- Before starting, run `gofastr primitives about <work>`.\n" +
	"- Before each edit, run `gofastr primitives for <path>`. Read the owning\n" +
	"  primitive and its north stars.\n" +
	"- Before committing, run `gofastr test` and `gofastr primitives check`.\n" +
	"  Answer the review questions.\n" +
	"- After cloning, run `gofastr primitives install-hooks` once. The pre-commit\n" +
	"  hook checks staged files. Checks are strict by default. Project overrides\n" +
	"  live under `primitives` in `gofastr.settings.yml`.\n\n" +
	"Keep comments short and local. Reuse docs and skip Markdown work logs.\n" +
	"Put lasting rules and design decisions in `primitives/`. Link rules to tests\n" +
	"or review questions. Never weaken a rule or accepted decision to pass a\n" +
	"check. Ask first. See `gofastr docs building-with-agents`."

// ProjectRules builds the shared section of the core and framework guides.
func ProjectRules(dir string) string {
	c, findings, err := primitives.Load(dir)
	if err != nil {
		return projectRules
	}
	defer c.Close()
	if len(findings) != 0 {
		return projectRules
	}
	if ref := exampleRule(c); ref != "" {
		return projectRules + "\n\n1. For an example of a project rule and its check, see `" + ref + "`."
	}
	return projectRules
}

func exampleRule(c *primitives.Registry) string {
	const starter = "app/rules-have-one-home"
	if c.Invariant(nil, starter) != nil {
		return starter
	}
	for _, p := range append(c.Chain("AGENTS.md"), c.Primitives...) {
		if len(p.Invariants) != 0 {
			return p.ID + "/" + p.Invariants[0].ID
		}
	}
	for _, ns := range c.NorthStars {
		if len(ns.Invariants) != 0 {
			return ns.ID + "/" + ns.Invariants[0].ID
		}
	}
	return ""
}

// BuildAgentsMD assembles a fresh guide and cites an existing project rule.
func BuildAgentsMD(dir string) []byte {
	return []byte(strings.Replace(agentsTemplate, "{{projectRules}}", ProjectRules(dir), 1))
}

// RefreshAgentsMD rewrites only the battery table; see cli.agents/sync-rewrites-only-between-markers.
func RefreshAgentsMD(existing []byte) ([]byte, bool, error) {
	startIdx, endIdx, err := agentsMarkerSpan(existing)
	if err != nil {
		return nil, false, err
	}
	head, tail := existing[:startIdx], existing[endIdx+len(agentsAutoEnd):]
	var b bytes.Buffer
	b.Write(head)
	b.WriteString(agentsAutoStart)
	writeAutoSection(&b)
	b.WriteString(agentsAutoEnd)
	b.Write(tail)
	out := b.Bytes()
	return out, !bytes.Equal(NormalizeMD(out), NormalizeMD(existing)), nil
}

func agentsMarkerSpan(existing []byte) (int, int, error) {
	startCount := bytes.Count(existing, []byte(agentsAutoStart))
	endCount := bytes.Count(existing, []byte(agentsAutoEnd))
	if startCount == 0 || endCount == 0 {
		return 0, 0, fmt.Errorf("missing %q / %q marker(s): was the file edited by hand without preserving them?", agentsAutoStart, agentsAutoEnd)
	}
	if startCount != 1 || endCount != 1 {
		return 0, 0, fmt.Errorf("expected exactly one occurrence of each marker (saw %d %q / %d %q); refusing to refresh", startCount, agentsAutoStart, endCount, agentsAutoEnd)
	}
	startIdx := bytes.Index(existing, []byte(agentsAutoStart))
	endIdx := bytes.Index(existing, []byte(agentsAutoEnd))
	if endIdx < startIdx {
		return 0, 0, fmt.Errorf("end marker %q appears before start marker %q; refusing to refresh", agentsAutoEnd, agentsAutoStart)
	}
	return startIdx, endIdx, nil
}

var wsRun = regexp.MustCompile(`[ \t]+\n`)

// NormalizeMD folds CRLF to LF and drops trailing blanks on each line.
func NormalizeMD(b []byte) []byte {
	b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	return wsRun.ReplaceAll(b, []byte("\n"))
}

func writeAutoSection(b *bytes.Buffer) {
	b.WriteString("\n")
	b.WriteString(batteriesTable)
}

// CheckOnboardingFiles errors when dir's AGENTS.md or CLAUDE.md, or with
// hostSkill its host skill, is unreadable or linked out.
func CheckOnboardingFiles(dir string, hostSkill bool) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	names := []string{"AGENTS.md", "CLAUDE.md"}
	if hostSkill {
		names = append(names, hostSkillDir+"/SKILL.md")
	}
	for _, name := range names {
		if _, err := readInRoot(root, name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("refusing to overwrite %s: %w", name, err)
		}
	}
	return nil
}
