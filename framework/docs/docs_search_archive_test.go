package docs

//gofastr:test-reads framework/docs/content/*.md

import (
	"bytes"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/dotenv"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

const MinExpectedTopics = 127

func mustGetDoc(t *testing.T, topic string) string {
	t.Helper()
	b, err := Get(topic)
	if err != nil {
		t.Fatalf("Get(%q): %v", topic, err)
	}
	return string(b)
}

func TestContentArchiveMatchesDisk(t *testing.T) {
	diskEntries, err := os.ReadDir("content")
	if err != nil {
		t.Fatalf("read disk content/: %v", err)
	}
	wantFiles := map[string]bool{}
	for _, e := range diskEntries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".md" {
			continue
		}
		wantFiles[e.Name()] = true
		want, err := os.ReadFile(filepath.Join("content", e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		got, err := fs.ReadFile(contentFS, "content/"+e.Name())
		if err != nil {
			t.Fatalf("contentFS missing %s: %v", e.Name(), err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("content/%s differs from content.tar.gz (got %d B, want %d B)", e.Name(), len(got), len(want))
		}
	}
	arcEntries, err := fs.ReadDir(contentFS, "content")
	if err != nil {
		t.Fatalf("read archive content/: %v", err)
	}
	for _, e := range arcEntries {
		if !wantFiles[e.Name()] {
			t.Errorf("content.tar.gz has extra file content/%s", e.Name())
		}
	}
}

func TestDotenvExamplesLoad(t *testing.T) {
	body := mustGetDoc(t, "dotenv")
	fences := regexp.MustCompile("(?ms)^```([^\\n]*)\\n(.*?)^```[ \\t]*$")
	var examples []string
	for _, block := range fences.FindAllStringSubmatch(body, -1) {
		if block[1] == "" || block[1] == "dotenv" {
			examples = append(examples, block[2])
		}
	}
	want := []map[string]string{
		{"FOO": "bar", "QUOTED": "hello world", "LITERAL": `hello\nworld`, "PORT": "8080", "PATH_TPL": "/home/example/bin", "ESCAPED": "${not expanded}"},
		{"PW": "a${b}c", "DSN": "postgres://u:a${b}c@h/db"},
	}
	if len(examples) != len(want) {
		t.Fatalf("found %d dotenv example blocks, want %d", len(examples), len(want))
	}
	t.Setenv("HOME", "/home/example")
	t.Setenv("PW", "")
	_ = os.Unsetenv("PW")
	for i, example := range examples {
		t.Run("example", func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ".env")
			if err := os.WriteFile(path, []byte(example), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := dotenv.Load(path)
			if err != nil || !maps.Equal(got, want[i]) {
				t.Errorf("loaded = %q (%v), want %q", got, err, want[i])
			}
		})
	}
}

func TestTwoFASecretCompatibilityGuidance(t *testing.T) {
	body := mustGetDoc(t, "auth")
	for _, required := range []string{"uppercase base32", "Lowercase-base32", "fail closed", "re-enrollment"} {
		if !strings.Contains(body, required) {
			t.Errorf("2FA compatibility guidance omits %q", required)
		}
	}
}

func TestEmbedManifestFloor(t *testing.T) {
	topics, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(topics) < MinExpectedTopics {
		t.Errorf("docs count regressed: %d < %d", len(topics), MinExpectedTopics)
	}
}

func TestListNonEmpty(t *testing.T) {
	topics, err := List()
	if err != nil || len(topics) == 0 {
		t.Fatalf("List() failed or empty: %d, %v", len(topics), err)
	}
	for _, top := range topics {
		if top.Name == "" || top.Title == "" {
			t.Errorf("topic missing name or title: %+v", top)
		}
	}
}

func TestGetKnownTopic(t *testing.T) {
	topics, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(topics) == 0 {
		t.Skip("no topics in embed")
	}
	if len(mustGetDoc(t, topics[0].Name)) == 0 {
		t.Error("Get returned empty body")
	}
}

func TestGetUnknownTopic(t *testing.T) {
	if _, err := Get("definitely-not-a-real-topic-xyzzy"); err == nil {
		t.Error("Get should error for unknown topic")
	}
}

func TestGetRejectsPathTraversal(t *testing.T) {
	for _, bad := range []string{"../../../etc/passwd", "some/sub/path", "with.dot", `win\\path`} {
		if _, err := Get(bad); err == nil {
			t.Errorf("Get(%q) should error", bad)
		}
	}
}

func TestSearchFindsKnownTerm(t *testing.T) {
	hits, err := Search("entity")
	if err != nil || len(hits) == 0 {
		t.Fatalf("Search(entity): %d hits, %v", len(hits), err)
	}
	for _, h := range hits {
		if !strings.Contains(strings.ToLower(h.Excerpt), "entity") {
			t.Errorf("hit excerpt missing term: %+v", h)
		}
	}
}

var commonMistakesExempt = map[string]string{
	"README":               "docs index page",
	"overview":             "docs map",
	"philosophy":           "essay",
	"get-started":          "step-by-step tutorial",
	"perf-results":         "benchmark data artifact",
	"harness-architecture": "architecture contract",
}

func hasHeading(body, heading string) bool {
	for ln := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(strings.TrimSpace(ln), heading) {
			return true
		}
	}
	return false
}

func TestGuideDocsEndWithCommonMistakes(t *testing.T) {
	topics, err := List()
	if err != nil {
		t.Fatal(err)
	}
	byName := make(map[string]bool, len(topics))
	for _, top := range topics {
		byName[top.Name] = true
		if _, ok := commonMistakesExempt[top.Name]; ok {
			continue
		}
		if !hasHeading(mustGetDoc(t, top.Name), "## Common mistakes") {
			t.Errorf("content/%s.md lacks ## Common mistakes", top.Name)
		}
	}
	for name := range commonMistakesExempt {
		if !byName[name] {
			t.Errorf("commonMistakesExempt names non-existent doc %q", name)
		}
	}
}

func TestUICapabilityMapSearchVocabulary(t *testing.T) {
	for _, term := range []string{
		"optimistic", "realtime", "live dashboard", "reactive state",
		"rollback", "reconciliation", "client state", "live updates",
		"event stream", "mutation", "derived state", "cache invalidation",
		"server-driven UI",
	} {
		hits, err := Search(term)
		if err != nil {
			t.Fatalf("Search(%q): %v", term, err)
		}
		if !slices.ContainsFunc(hits, func(h SearchHit) bool {
			return h.Topic == "ui-capability-map" || h.Topic == "optimistic-ui"
		}) {
			t.Errorf("Search(%q) did not route to ui-capability-map or optimistic-ui: %+v", term, hits)
		}
	}
}

func TestUICapabilityMapLinksResolve(t *testing.T) {
	body := mustGetDoc(t, "ui-capability-map")
	for _, required := range []string{
		"CRUD/admin", "Optimistic mutations", "Live dashboards", "Master/detail",
		"Sortable lists and Kanban", "Notifications, progress, and activity feeds",
		"Server-authoritative reactive SaaS", "Static/exportable UI",
		"SPA integration", "canvas/media editors", "offline-first CRDT",
	} {
		if !strings.Contains(body, required) {
			t.Errorf("ui-capability-map missing %q", required)
		}
	}
	linkRE := regexp.MustCompile(`\[[^\]]+\]\(([^)]+)\)`)
	for _, match := range linkRE.FindAllStringSubmatch(body, -1) {
		target, _, _ := strings.Cut(strings.Split(match[1], "#")[0], "?")
		switch {
		case strings.HasSuffix(target, ".md") && !strings.HasPrefix(target, "../../../examples/"):
			if _, err := Get(strings.TrimSuffix(filepath.Base(target), ".md")); err != nil {
				t.Errorf("mapped primary doc %q does not resolve: %v", target, err)
			}
		case strings.HasPrefix(target, "../../../examples/"):
			if _, err := os.Stat(filepath.Clean(filepath.Join("content", filepath.FromSlash(target)))); err != nil {
				t.Errorf("mapped example %q does not resolve: %v", target, err)
			}
		}
	}
}

func TestUICompositionRecipeGalleryProofsResolve(t *testing.T) {
	body := mustGetDoc(t, "ui-composition-recipes")
	if got := strings.Count(body, "**Live proof:**"); got != 5 {
		t.Fatalf("composition recipes have %d live proofs, want 5", got)
	}
	components, err := os.ReadFile(filepath.Join("..", "gallery", "catalog.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, match := range regexp.MustCompile(`\]\(/components/([a-z0-9-]+)\)`).FindAllStringSubmatch(body, -1) {
		if !strings.Contains(string(components), `{"`+match[1]+`",`) {
			t.Errorf("recipe gallery route /components/%s has no catalog entry", match[1])
		}
	}
	mainBody, err := os.ReadFile(filepath.Join("..", "..", "examples", "site", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, match := range regexp.MustCompile(`\]\((/examples/[a-z0-9-]+)\)`).FindAllStringSubmatch(body, -1) {
		if !strings.Contains(string(mainBody), `"`+match[1]+`"`) {
			t.Errorf("recipe example route %s is not registered", match[1])
		}
	}
}

func TestSearchWithLimit(t *testing.T) {
	if hits, _ := SearchWithLimit("entity", 5); len(hits) > 5 {
		t.Errorf("SearchWithLimit returned %d hits, want <= 5", len(hits))
	}
}

func TestDevLoopDocsLeadWithGofastrDev(t *testing.T) {
	for _, topic := range []string{"ui-getting-started", "tutorial-app-spec", "project-structure"} {
		body := mustGetDoc(t, topic)
		dev, run := strings.Index(body, "gofastr dev"), strings.Index(body, "go run ")
		if dev < 0 || (run >= 0 && run < dev) {
			t.Errorf("%s: dev=%d run=%d; gofastr dev must lead", topic, dev, run)
		}
	}
}

func TestExcerptAround(t *testing.T) {
	long := strings.Repeat("a", 40) + "NEEDLE" + strings.Repeat("b", 40)
	for _, c := range []struct {
		name, line, needle string
		cap                int
		want               string
	}{
		{"short line", "a needle here", "needle", 80, "a needle here"},
		{"middle cut", long, "needle", 16, "…aaaaaaaaNEEDLEbbbbbbbb…"},
		{"start shift", "NEEDLE" + strings.Repeat("c", 30), "needle", 10, "NEEDLEcccccccccc…"},
		{"end shift", strings.Repeat("d", 30) + "NEEDLE", "needle", 10, "…ddddddddddNEEDLE"},
		{"wide cap", "xNEEDLEy", "needle", 7, "xNEEDLEy"},
	} {
		if got := excerptAround(c.line, strings.ToLower(c.line), c.needle, c.cap); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestExcerptAroundCutsWholeRunesAroundTheMatch(t *testing.T) {
	for _, c := range []struct{ name, line string }{
		{"two-byte runes", "a" + strings.Repeat("é", 150) + "NEEDLE" + strings.Repeat("é", 150)},
		{"three-byte runes", strings.Repeat("—", 101) + "x NEEDLE y" + strings.Repeat("→", 99)},
		{"lowering lengthens", strings.Repeat("İ", 200) + "NEEDLE" + strings.Repeat("b", 300)},
	} {
		for cut := 20; cut <= 240; cut += 37 {
			got := excerptAround(c.line, strings.ToLower(c.line), "needle", cut)
			if !utf8.ValidString(got) || !strings.Contains(got, "NEEDLE") {
				t.Errorf("%s cap %d: invalid or missing match: %q", c.name, cut, got)
			}
		}
	}
}

func TestSearchRanksRelevantTopicsFirst(t *testing.T) {
	for _, term := range []string{"sidebar", "outlet", "breadcrumbs", "table of contents", "header and footer"} {
		hits, err := Search(term)
		if err != nil || len(hits) == 0 {
			t.Fatalf("Search(%q): %d hits, %v", term, len(hits), err)
		}
		if first := hits[0].Topic; first != "layouts" && first != "ui-composition-recipes" {
			t.Errorf("Search(%q) ranks %q first, want layouts or ui-composition-recipes", term, first)
		}
	}
}

func TestSearchKeepsLineOrderWithinTopic(t *testing.T) {
	hits, err := Search("outlet")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	lastTopic, lastLine := "", 0
	for _, h := range hits {
		if h.Topic == lastTopic && h.Line <= lastLine {
			t.Fatalf("hits out of line order inside %q: L%d after L%d", h.Topic, h.Line, lastLine)
		}
		lastTopic, lastLine = h.Topic, h.Line
	}
}

func TestScanTopicSkipsFencedHashLines(t *testing.T) {
	body := "# Title\n\n## Setup\n\n```yaml\n# needle comment\nkey: needle\n```\n\n~~~sh\n# needle again\n~~~\n\nneedle after\n"
	score, hits := scanTopic("t", []byte(body), "needle")
	if score.headings != 0 {
		t.Errorf("fenced comments counted as %d heading matches", score.headings)
	}
	wantLines := []int{6, 7, 11, 14}
	if len(hits) != len(wantLines) {
		t.Fatalf("got %d hits, want %d", len(hits), len(wantLines))
	}
	for i, h := range hits {
		if h.Line != wantLines[i] || h.Heading != "Setup" {
			t.Errorf("hit %d = L%d under %q, want L%d under Setup", i, h.Line, h.Heading, wantLines[i])
		}
	}
}

func TestExtractTitleSkipsFences(t *testing.T) {
	if got := extractTitle([]byte("```sh\n# not a title\n```\n# Real title\n"), "fallback"); got != "Real title" {
		t.Errorf("extractTitle = %q, want Real title", got)
	}
}

func TestSearchShortTermIsAnError(t *testing.T) {
	for _, term := range []string{"", "a", "ab"} {
		if _, err := Search(term); err == nil {
			t.Errorf("Search(%q) returned no error", term)
		}
	}
	if _, err := Search("abc"); err != nil {
		t.Errorf("three-character term refused: %v", err)
	}
}

func TestExtractSummaryIsTheFirstParagraph(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"wrapped paragraph":     {"# Title\n\nGoFastr is SSR-first: every page is rendered\non first paint, and interactivity is server-driven.\n\nSecond paragraph.\n", "GoFastr is SSR-first: every page is rendered on first paint, and interactivity is server-driven."},
		"leading fence":         {"# CLI\n\n```bash\ngo install example@latest\n```\n\nWithout a Go toolchain, use\nthe install script.\n", "Without a Go toolchain, use the install script."},
		"leading comment block": {"# Contract\n\n<!--\n  SYNC NOTE: internal.\n  more\n-->\n\nThe runtime contract.\n", "The runtime contract."},
		"one-line comment":      {"# T\n<!-- gofastr:compile -->\nProse here.\n", "Prose here."},
		"blockquote":            {"# T\n\n> **Careful.** Per-user data\n> needs an owner field.\n\nBody.\n", "**Careful.** Per-user data needs an owner field."},
		"paragraph ends fence":  {"# T\n\nInstall it:\n```sh\nx\n```\n", "Install it:"},
		"no prose":              {"# T\n\n```go\nx\n```\n", ""},
	} {
		if got := extractSummary([]byte(tc.body)); got != tc.want {
			t.Errorf("%s: summary %q, want %q", name, got, tc.want)
		}
	}
}

func TestExtractSummaryCutsOnARune(t *testing.T) {
	got := extractSummary([]byte("# T\n\n" + strings.Repeat("a", 199) + "é and more text\n"))
	if !utf8.ValidString(got) || got != strings.Repeat("a", 199)+"…" {
		t.Fatalf("summary = %q", got)
	}
}

func TestShippedSummariesAreProse(t *testing.T) {
	topics, err := List()
	if err != nil {
		t.Fatal(err)
	}
	for _, tp := range topics {
		for _, bad := range []string{"```", "~~~", "<!--", "SYNC NOTE", ">"} {
			if strings.HasPrefix(tp.Summary, bad) {
				t.Errorf("topic %s summarizes as %q", tp.Name, tp.Summary)
			}
		}
	}
}

func TestSweepRelevanceTiers(t *testing.T) {
	for _, c := range []struct {
		name          string
		better, worse topicScore
	}{
		{"title beats lede", topicScore{name: "z", title: true}, topicScore{name: "a", lede: 9, headings: 9, body: 9}},
		{"lede beats headings", topicScore{name: "z", lede: 1}, topicScore{name: "a", headings: 9, body: 9}},
		{"headings beat body", topicScore{name: "z", headings: 1}, topicScore{name: "a", body: 9}},
		{"more body wins", topicScore{name: "z", body: 2}, topicScore{name: "a", body: 1}},
		{"name breaks tie", topicScore{name: "a", body: 1}, topicScore{name: "b", body: 1}},
	} {
		if !c.better.moreRelevant(c.worse) || c.worse.moreRelevant(c.better) {
			t.Errorf("%s: ranking is not strict", c.name)
		}
	}
}

func TestSweepListIsSortedByName(t *testing.T) {
	topics, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.IsSortedFunc(topics, func(a, b Topic) int { return strings.Compare(a.Name, b.Name) }) {
		t.Fatal("List is not sorted by Name")
	}
}

func TestSweepDefaultHitCapIsFifty(t *testing.T) {
	for _, limit := range []int{0, -1} {
		if hits, err := SearchWithLimit("the", limit); err != nil || len(hits) != 50 {
			t.Errorf("SearchWithLimit(the, %d) = %d hits, %v; want 50", limit, len(hits), err)
		}
	}
	if hits, _ := Search("the"); len(hits) != 50 {
		t.Errorf("Search(the) = %d hits, want 50", len(hits))
	}
}

func TestSweepGetRefusesMalformedNamesBeforeReading(t *testing.T) {
	for name, want := range map[string]string{
		"": "name required", "overview.md": "invalid topic name", "sub/x": "invalid topic name", `sub\x`: "invalid topic name",
	} {
		if _, err := Get(name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Get(%q) = %v, want %q", name, err, want)
		}
	}
}

func TestEveryRuleDocTopicExists(t *testing.T) {
	topics, err := List()
	if err != nil {
		t.Fatal(err)
	}
	known := make(map[string]bool, len(topics))
	for _, top := range topics {
		known[top.Name] = true
	}
	for _, r := range contracts.AllRules() {
		if r.Doc == "" || !known[r.Doc] {
			t.Errorf("%s points at missing doc topic %q", r.ID, r.Doc)
		}
	}
}
