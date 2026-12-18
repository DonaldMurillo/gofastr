package agentscmd

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/agentsinv"
	"github.com/DonaldMurillo/gofastr/framework/docs"
)

// AGENTS.md is the whole guide an agent reads first: the dev loop, where
// to look things up, the rules, and one table naming a battery for each
// need. It carries no links to generated detail files and no DESIGN.md.
func TestBuildAgentsMDIsCompact(t *testing.T) {
	body := string(BuildAgentsMD())
	for _, want := range []string{
		"# AGENTS.md", "## Run it", "## Look it up", "## Rules you will break",
		"## Don't reinvent", "## Project conventions",
		agentsAutoStart, agentsAutoEnd, "| Need | Use | Docs |",
		"`go mod tidy`", "`gofastr.settings.yml`", "`gofastr docs --grep <term>`",
		"<pkg>/agents.md", "`gofastr new component", "`/mcp`",
		"10. Done means `gofastr verify`",
	} {
		mustContain(t, body, want)
	}
	for _, banned := range []string{"DESIGN.md", ".agents/", "11. "} {
		if strings.Contains(body, banned) {
			t.Errorf("AGENTS.md names %q, which init no longer writes or numbers", banned)
		}
	}
	if n := len(body); n > 6*1024 {
		t.Errorf("AGENTS.md is %d bytes; the onboarding budget gives it 6 KiB", n)
	}
}

// The dev loop is the first section: an agent that reads only the top of
// AGENTS.md still starts gofastr dev rather than go run.
func TestBuildAgentsMDLeadsWithDevLoop(t *testing.T) {
	body := string(BuildAgentsMD())
	dev, run := strings.Index(body, "`gofastr dev`"), strings.Index(body, "go run")
	look := strings.Index(body, "## Look it up")
	if dev < 0 || dev > look || (run >= 0 && run < dev) {
		t.Fatalf("`gofastr dev` (byte %d) must come before `go run` (%d) and ## Look it up (%d)", dev, run, look)
	}
	mustContain(t, body, "GOFASTR_DEV=1")
}

var tableRow = regexp.MustCompile(`(?m)^\| ([^|]+) \| ([^|]+) \| ([^|]+) \|$`)

// Every topic in the table's Docs column is a page `gofastr docs <topic>`
// opens, so a renamed or removed doc fails here rather than in an agent's
// session.
func TestBatteryTableDocsTopicsExist(t *testing.T) {
	rows := tableRow.FindAllStringSubmatch(batteriesTable, -1)
	if len(rows) < 20 {
		t.Fatalf("parsed %d table rows; the table format changed under this test", len(rows))
	}
	for _, r := range rows[2:] {
		for _, topic := range strings.Split(r[3], ",") {
			topic = strings.TrimSpace(topic)
			if _, err := docs.Get(topic); err != nil {
				t.Errorf("row %q names docs topic %q, which gofastr docs does not have: %v", r[1], topic, err)
			}
		}
	}
}

// Walks battery/ on disk: every battery that ships an agents.md is named
// as battery/<name> in the generated table, so a new battery cannot ship
// without a row.
//
//gofastr:test-reads battery/*/agents.md
func TestEveryBatteryDirHasAgentsSection(t *testing.T) {
	table := string(BuildAgentsMD())
	entries, err := os.ReadDir("../../../../battery")
	if err != nil {
		t.Fatalf("read battery/: %v", err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join("../../../../battery", e.Name(), "agents.md")); err != nil {
			continue
		}
		if !strings.Contains(table, "`battery/"+e.Name()+"`") {
			t.Errorf("battery/%s ships an agents.md but has no row in the AGENTS.md table: add one to cmd/gofastr/internal/agentscmd/embedded/agents-template.md", e.Name())
		}
	}
}

// Each battery agents.go imports registers the agents.md it embeds, so the
// file an agent reads from the module cache is the one the package ships.
//
//gofastr:test-reads battery/*/agents.md
func TestBatteryAgentsMDIsRegistered(t *testing.T) {
	for _, e := range agentsinv.All() {
		if e.Kind != agentsinv.KindBattery {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("../../../../battery", e.Name, "agents.md"))
		if err != nil {
			t.Errorf("battery/%s is registered but has no agents.md on disk: %v", e.Name, err)
			continue
		}
		if head := strings.SplitN(string(raw), "\n", 2)[0]; !strings.Contains(e.Markdown, head) {
			t.Errorf("battery/%s registered Markdown lacks its agents.md heading %q: is the embed path stale?", e.Name, head)
		}
	}
}

func TestRefreshAgentsMDPreservesTailAndPreamble(t *testing.T) {
	original := BuildAgentsMD()
	// Pretend the user customised the preamble + tail with their own content.
	customised := bytes.Replace(original, []byte("# AGENTS.md"), []byte("# AGENTS.md (Customised header)"), 1)
	customised = bytes.Replace(customised, []byte("## Project conventions"), []byte("## Project conventions\n\nHand-written rule: be careful.\n\n## Project conventions"), 1)

	out, changed, err := RefreshAgentsMD(customised)
	if err != nil {
		t.Fatalf("refreshAgentsMD: %v", err)
	}
	_ = changed
	if !bytes.Contains(out, []byte("Customised header")) {
		t.Fatal("custom preamble lost during sync")
	}
	if !bytes.Contains(out, []byte("Hand-written rule: be careful.")) {
		t.Fatal("custom tail content lost during sync")
	}
}

func TestRefreshAgentsMDFailsWithoutMarkers(t *testing.T) {
	_, _, err := RefreshAgentsMD([]byte("# manually-written AGENTS.md\n\nno markers here"))
	if err == nil {
		t.Fatal("expected error when markers are missing")
	}
	if !strings.Contains(err.Error(), "marker") {
		t.Fatalf("error doesn't mention marker: %v", err)
	}
}

// User-quoted markers in the preamble (e.g. an explanatory paragraph)
// must not corrupt the file. The refresh must refuse to operate when
// there's more than one occurrence of either marker.
func TestRefreshAgentsMDRefusesDuplicateMarkers(t *testing.T) {
	custom := []byte(`# AGENTS.md
## How this file works
The markers ` + agentsAutoStart + ` and ` + agentsAutoEnd + ` bracket auto content.

` + agentsAutoStart + `
auto content here
` + agentsAutoEnd + `

tail
`)
	_, _, err := RefreshAgentsMD(custom)
	if err == nil {
		t.Fatal("expected refresh to refuse when markers occur more than once")
	}
	if !strings.Contains(err.Error(), "exactly one") {
		t.Fatalf("error doesn't mention 'exactly one' (saw: %v)", err)
	}
}

func TestRefreshAgentsMDRefusesEndBeforeStart(t *testing.T) {
	swapped := []byte("# AGENTS.md\n" + agentsAutoEnd + "\nmine\n" + agentsAutoStart + "\n")
	if _, _, err := RefreshAgentsMD(swapped); err == nil || !strings.Contains(err.Error(), "before start") {
		t.Fatalf("RefreshAgentsMD with the end marker first = %v, want a refusal naming the order", err)
	}
}

// CRLF-encoded files (Windows clones with autocrlf=true) must not
// register as "changed" after a refresh that produces the same logical
// content with LF line endings.
func TestRefreshAgentsMDHandlesCRLFWithoutFlapping(t *testing.T) {
	original := BuildAgentsMD()
	crlf := bytes.ReplaceAll(original, []byte("\n"), []byte("\r\n"))

	_, changed, err := RefreshAgentsMD(crlf)
	if err != nil {
		t.Fatalf("refresh on CRLF input: %v", err)
	}
	if changed {
		t.Fatal("CRLF input flagged as changed against LF-emitted regeneration — normalize line endings before comparing")
	}
}

func TestRefreshAgentsMDIsIdempotent(t *testing.T) {
	original := BuildAgentsMD()
	out, changed, err := RefreshAgentsMD(original)
	if err != nil {
		t.Fatalf("refreshAgentsMD: %v", err)
	}
	if changed {
		t.Fatal("refreshing a freshly-generated doc reported a change")
	}
	if !bytes.Equal(NormalizeMD(out), NormalizeMD(original)) {
		t.Fatal("refreshed bytes differ from original")
	}
}

func mustContain(t *testing.T, body, needle string) {
	t.Helper()
	if !strings.Contains(body, needle) {
		t.Fatalf("AGENTS.md missing %q:\n%s", needle, body)
	}
}

// An AGENTS.md generated by an older release keeps that release's stock
// preamble and tail outside the markers. Sync recognizes the stock text,
// in its .agents/ and older agents/ spellings, and replaces it, so the
// project stops pointing at detail files and a DESIGN.md that are gone.
//
//gofastr:test-reads cmd/gofastr/internal/agentscmd/testdata/legacy/agents-framework.md
func TestRefreshAgentsMDReplacesLegacyStockText(t *testing.T) {
	old, err := os.ReadFile("testdata/legacy/agents-framework.md")
	if err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string][]byte{
		".agents":      old,
		"agents":       bytes.ReplaceAll(old, []byte(".agents/"), []byte("agents/")),
		"CRLF .agents": bytes.ReplaceAll(old, []byte("\n"), []byte("\r\n")),
	} {
		got, changed, err := RefreshAgentsMD(in)
		if err != nil || !changed {
			t.Fatalf("%s: refresh = changed %v, err %v", name, changed, err)
		}
		if !bytes.Equal(got, BuildAgentsMD()) {
			t.Errorf("%s: a stock legacy AGENTS.md did not refresh to the current one:\n%s", name, got)
		}
	}
	edited := bytes.Replace(old, []byte("# AGENTS.md"), []byte("# AGENTS.md (ours)"), 1)
	got, _, err := RefreshAgentsMD(edited)
	if err != nil || !bytes.Contains(got, []byte("(ours)")) || !bytes.Contains(got, []byte("DESIGN.md")) {
		t.Errorf("an edited legacy preamble must stay as the project wrote it: err %v\n%s", err, got)
	}
}

// The cleanup deletes only generated detail files, in .agents/ and the
// older agents/, removes a folder only once it is empty, and keeps a
// file the project wrote.
func TestRemoveGeneratedDetailFiles(t *testing.T) {
	gen := []byte(autoGenSentinel + ": stale -->\n\nold body\n")
	write := func(t *testing.T, path string, body []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, ".agents", "framework.md"), gen)
	write(t, filepath.Join(dir, ".agents", "battery-auth.md"), gen)
	write(t, filepath.Join(dir, "agents", "framework.md"), gen)
	write(t, filepath.Join(dir, "agents", "notes.md"), []byte("# ours\n"))
	n, err := RemoveGeneratedDetailFiles(dir)
	if err != nil || n != 3 {
		t.Fatalf("RemoveGeneratedDetailFiles = %d, %v; want 3, nil", n, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".agents")); !os.IsNotExist(err) {
		t.Errorf(".agents/ held only generated files and should be gone: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "agents", "notes.md")); err != nil || string(got) != "# ours\n" {
		t.Errorf("hand-written agents/notes.md changed or lost: %q, %v", got, err)
	}
	if n, err := RemoveGeneratedDetailFiles(t.TempDir()); n != 0 || err != nil {
		t.Errorf("a project without detail folders: %d, %v", n, err)
	}
}

// A detail folder that is a symlink is not walked, even to a folder inside
// the project: the files there are not the ones init wrote, and the link
// stays.
func TestRemoveGeneratedDetailFilesLeavesSymlinkedDir(t *testing.T) {
	dir := t.TempDir()
	shared := filepath.Join(dir, "shared")
	if err := os.Mkdir(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(shared, "framework.md")
	body := []byte(autoGenSentinel + ": a copy the project keeps -->\n")
	if err := os.WriteFile(kept, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("shared", filepath.Join(dir, "agents")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if n, err := RemoveGeneratedDetailFiles(dir); err != nil || n != 0 {
		t.Fatalf("RemoveGeneratedDetailFiles = %d, %v; want 0, nil", n, err)
	}
	if got, err := os.ReadFile(kept); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("the cleanup walked the agents symlink and removed %s: %v", kept, err)
	}
	if fi, err := os.Lstat(filepath.Join(dir, "agents")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the agents symlink should be left as it is: %v, %v", fi, err)
	}
}
