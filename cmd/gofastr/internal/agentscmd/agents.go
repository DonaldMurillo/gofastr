package agentscmd

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	_ "github.com/DonaldMurillo/gofastr/battery/admin"
	_ "github.com/DonaldMurillo/gofastr/battery/ai"
	_ "github.com/DonaldMurillo/gofastr/battery/auth"
	_ "github.com/DonaldMurillo/gofastr/battery/cache"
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
)

const (
	agentsAutoStart = "<!-- gofastr-batteries:start -->"
	agentsAutoEnd   = "<!-- gofastr-batteries:end -->"
)

//go:embed embedded/agents-template.md
var agentsTemplate string

var agentsPreamble, batteriesTable, agentsTail = splitAgentsTemplate(agentsTemplate)

func splitAgentsTemplate(s string) (preamble, table, tail string) {
	i, j := strings.Index(s, agentsAutoStart), strings.Index(s, agentsAutoEnd)
	return s[:i], s[i+len(agentsAutoStart)+1 : j], s[j+len(agentsAutoEnd)+1:]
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
	removeDetailDirsOrExit(dir)
	cli.Success("Wrote %s", target)
	warnMissingMarkdown()
}

func removeDetailDirsOrExit(dir string) {
	removed, err := RemoveGeneratedDetailFiles(dir)
	if err != nil {
		cli.Fail("Failed to remove generated detail files: %v", err)
		cli.OsExit(1)
		return
	}
	if removed > 0 {
		cli.Info("Removed %d generated detail file(s) an older release wrote under %s/ or %s/.", removed, AgentsDetailDir, LegacyAgentsDetailDir)
	}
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
	if _, err := f.Write(BuildAgentsMD()); err != nil {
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
	removeDetailDirsOrExit(dir)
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

// BuildAgentsMD assembles a fresh AGENTS.md.
func BuildAgentsMD() []byte { return []byte(agentsTemplate) }

// RefreshAgentsMD rewrites the table and older stock text; see cli.agents/sync-rewrites-only-between-markers.
func RefreshAgentsMD(existing []byte) ([]byte, bool, error) {
	startIdx, endIdx, err := agentsMarkerSpan(existing)
	if err != nil {
		return nil, false, err
	}
	head, tail := existing[:startIdx], existing[endIdx+len(agentsAutoEnd):]
	if IsLegacyStock(head, legacyPreambleHashes...) {
		head = []byte(agentsPreamble)
	}
	if IsLegacyStock(tail, legacyTailHashes...) {
		tail = []byte("\n" + agentsTail)
	}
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

// IsLegacyStock reports whether NormalizeMD(b) has one of the hex SHA-256 hashes.
func IsLegacyStock(b []byte, hashes ...string) bool {
	sum := sha256.Sum256(NormalizeMD(b))
	return slices.Contains(hashes, hex.EncodeToString(sum[:]))
}

var (
	legacyPreambleHashes = []string{
		"d4088314aadc76802db47bd070147bfd815e91da9c46ed55e6f5386b5c3f6788",
		"b5b98f0bbfd073c582435ca97b9c199b838cd1c463c5f6328f8d5a090ebc5e68",
	}
	legacyTailHashes = []string{
		"54162619e7efca8133e7745c58a6f8969c6fc0eeedd858916fad42300f8e0f98",
	}
)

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

// CheckOnboardingFiles errors when dir's host skill is unreadable or linked out.
func CheckOnboardingFiles(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if _, err := readInRoot(root, hostSkillDir+"/SKILL.md"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("refusing to overwrite host skill: %w", err)
	}
	return nil
}

const autoGenSentinel = "<!-- AUTO-GENERATED by `gofastr agents sync`"

const (
	AgentsDetailDir       = ".agents"
	LegacyAgentsDetailDir = "agents"
)

// RemoveGeneratedDetailFiles follows cli.agents/generated-details-removed and reports the count.
func RemoveGeneratedDetailFiles(dir string) (int, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	total := 0
	for _, d := range []string{AgentsDetailDir, LegacyAgentsDetailDir} {
		n, err := removeGeneratedIn(root, d)
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func removeGeneratedIn(root *os.Root, dir string) (int, error) {
	fi, err := root.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("stat %s: %w", dir, err)
	}
	if !fi.IsDir() {
		return 0, nil
	}
	entries, err := readDirInRoot(root, dir)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, ent := range entries {
		ok, err := removeIfGenerated(root, dir, ent)
		if err != nil {
			return removed, err
		}
		if ok {
			removed++
		}
	}
	if removed > 0 && removed == len(entries) {
		if err := root.Remove(dir); err != nil {
			return removed, fmt.Errorf("remove %s: %w", dir, err)
		}
	}
	return removed, nil
}

func readDirInRoot(root *os.Root, dir string) ([]fs.DirEntry, error) {
	d, err := root.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", dir, err)
	}
	defer d.Close()
	entries, err := d.ReadDir(-1)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	return entries, nil
}

func removeIfGenerated(root *os.Root, dir string, ent fs.DirEntry) (bool, error) {
	if !ent.Type().IsRegular() || !strings.HasSuffix(ent.Name(), ".md") {
		return false, nil
	}
	name := path.Join(dir, ent.Name())
	body, err := root.ReadFile(name)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", name, err)
	}
	if !bytes.HasPrefix(body, []byte(autoGenSentinel)) {
		return false, nil
	}
	if err := root.Remove(name); err != nil {
		return false, fmt.Errorf("remove %s: %w", name, err)
	}
	return true, nil
}
