package verifycmd

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

const shop = `package main

import (
	"net/http"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func wire(app *framework.App) {
	app.Entity("posts", framework.EntityConfig{Exposure: &entity.ExposureConfig{CRUD: boolPtr(false)}})
	r := app.Router()
	r.Post("/posts", http.HandlerFunc(create))
	//gofastr:allow(GOFASTR1007) the vendor SDK needs the default mux
	http.HandleFunc("/vendor", create)
}
`

const clean = "package main\n\nfunc main() {}\n"

func reportProject(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module example.com/shop\n\ngo 1.26\n\nrequire github.com/DonaldMurillo/gofastr v0.97.0\n")
	for name, body := range files {
		clitest.WriteFileAll(t, filepath.Join(dir, name), body)
	}
	return dir
}

// choiceOnly has one question, at info severity.
const choiceOnly = `package main

import (
	"net/http"

	_ "github.com/DonaldMurillo/gofastr/framework"
)

func wire() { http.HandleFunc("/vendor", nil) }
`

func TestReportAsksAndShowsAnswers(t *testing.T) {
	out, _ := captureVerify(t, []string{reportProject(t, map[string]string{"main.go": shop}), "--report", "--no-vet"})
	for _, want := range []string{
		"example.com/shop on gofastr v0.97.0",
		"1 declared · 1 with CRUD off",
		"Why not use the entity's own endpoints?",
		"main.go:13  POST on /posts is written by hand",
		"Answered in the code",
		"the vendor SDK needs the default mux",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	if open, _, _ := strings.Cut(out, "Answered in the code"); strings.Contains(open, "Why a second router?") {
		t.Errorf("an answered question is still open:\n%s", out)
	}
}

func TestReportExitsAsVerifyDoes(t *testing.T) {
	const asks, allClear, verified = "1 open question, 1 place", "No open questions", "Contracts verified."
	for name, c := range map[string]struct {
		files     map[string]string
		args      []string
		want      int
		says, not []string
	}{
		"clean":       {files: map[string]string{"main.go": clean}, says: []string{allClear, verified}},
		"choice":      {files: map[string]string{"main.go": choiceOnly}, says: []string{asks, verified}, not: []string{allClear}},
		"error":       {files: map[string]string{"main.go": shop}, args: []string{"--strict"}, want: 1, not: []string{verified}},
		"unparsed":    {files: map[string]string{"main.go": clean, "broken.go": "package main\n\nfunc {\n"}, want: 1, says: []string{"broken.go"}, not: []string{allClear, verified}},
		"bad setting": {files: map[string]string{"main.go": clean, "gofastr.settings.yml": "contracts:\n  rules:\n    NOPE1: off\n"}, want: 2, not: []string{verified}},
	} {
		t.Run(name, func(t *testing.T) {
			args := append([]string{reportProject(t, c.files), "--no-vet"}, c.args...)
			_, plain := captureVerifyBoth(t, args)
			out, code := captureVerifyBoth(t, append(args, "--report"))
			if code != c.want || plain != c.want {
				t.Errorf("exit %d with --report and %d without, want %d\n%s", code, plain, c.want, out)
			}
			wantText(t, out, c.says, c.not)
		})
	}
}

func wantText(t *testing.T, out string, says, not []string) {
	t.Helper()
	for _, s := range says {
		if !strings.Contains(out, s) {
			t.Errorf("output lacks %q:\n%s", s, out)
		}
	}
	for _, s := range not {
		if strings.Contains(out, s) {
			t.Errorf("output must not say %q:\n%s", s, out)
		}
	}
}

func TestReportWaitsForVet(t *testing.T) {
	out, code := captureVerifyBoth(t, []string{reportProject(t, map[string]string{"main.go": "package main\n\nfunc main() { missing() }\n"}), "--report"})
	if code != 1 || strings.Contains(out, "What the project uses") {
		t.Errorf("exit = %d, want 1 and no report after a failed vet\n%s", code, out)
	}
}

func TestReportNarrowsQuestionsAndAnswers(t *testing.T) {
	dir := reportProject(t, map[string]string{"main.go": shop})
	const router, entityRoute = "Why a second router?", "Why not use the entity's own endpoints?"
	for _, c := range []struct {
		args           []string
		router, byHand bool
	}{
		{[]string{"--rule", contracts.RuleForeignRouter}, true, false},
		{[]string{"--rule", "ai/entity-route-by-hand"}, false, true},
		{[]string{"routing"}, true, false},
	} {
		out, _ := captureVerify(t, append([]string{dir, "--report", "--no-vet"}, c.args...))
		if strings.Contains(out, router) != c.router || strings.Contains(out, entityRoute) != c.byHand {
			t.Errorf("%v: router answer shown want %v, entity question shown want %v\n%s", c.args, c.router, c.byHand, out)
		}
	}
}

func TestReportChangedNarrowsAnswers(t *testing.T) {
	dir := initGitFixture(t)
	waived := "package fixture\n\nimport (\n\t\"net/http\"\n\n\t_ \"github.com/DonaldMurillo/gofastr/framework\"\n)\n\nfunc %s() {\n\t//gofastr:allow(GOFASTR1007) reason of %s\n\thttp.HandleFunc(\"/x\", nil)\n}\n"
	committed := strings.ReplaceAll(waived, "%s", "committed")
	clitest.WriteFileAll(t, filepath.Join(dir, "committed.go"), committed)
	for _, args := range [][]string{{"add", "committed.go"}, {"-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qm", "waived"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	clitest.WriteFileAll(t, filepath.Join(dir, "fresh.go"), strings.ReplaceAll(waived, "%s", "fresh"))
	out, _ := captureVerify(t, []string{"--root", dir, "--report", "--no-vet", "--changed"})
	if !strings.Contains(out, "reason of fresh") || strings.Contains(out, "reason of committed") {
		t.Errorf("--changed must keep only the changed file's answers\n%s", out)
	}
	if !strings.Contains(out, "not shown: outside the change") {
		t.Errorf("the report does not count what --changed left out\n%s", out)
	}
}

func TestReportSaysWhatItLeftOut(t *testing.T) {
	routes := strings.Repeat("\tr.Post(\"/x\", http.HandlerFunc(create))\n", placesShown+2)
	dir := reportProject(t, map[string]string{
		"main.go": strings.Replace(shop, "\tr.Post(\"/posts\", http.HandlerFunc(create))\n", routes, 1),
		"sql.go":  "package main\n\nimport \"database/sql\"\n\nfunc f(db *sql.DB, id string) { _, _ = db.Query(\"SELECT 1 WHERE id = \" + id) }\n",
	})
	args := []string{dir, "--report", "--no-vet"}
	out, _ := captureVerifyBoth(t, args)
	if !strings.Contains(out, "and 2 more: add --verbose") {
		t.Errorf("a short report does not say what it left out:\n%s", out)
	}
	if !strings.Contains(out, "with no question here") {
		t.Errorf("findings no question covers are not counted:\n%s", out)
	}
	out, _ = captureVerifyBoth(t, append(args, "--verbose"))
	if n := strings.Count(out, "POST /x"); n != placesShown+2 {
		t.Errorf("--verbose printed %d places, want %d\n%s", n, placesShown+2, out)
	}
	captureVerify(t, []string{dir, "--no-vet", "--strict", "--baseline-write"})
	out, _ = captureVerifyBoth(t, args)
	if !strings.Contains(out, "not shown: the baseline accepts") {
		t.Errorf("baselined findings are not counted:\n%s", out)
	}
}

func TestReportAnswersAreScrubbed(t *testing.T) {
	body := strings.Replace(choiceOnly, "func wire() {", "//gofastr:allow(GOFASTR1007) fi\x1b[2Jrst\nfunc wire() {", 1)
	out, _ := captureVerify(t, []string{reportProject(t, map[string]string{"a.go": body}), "--report", "--no-vet"})
	if !strings.Contains(out, "a.go:") || strings.Contains(out, "\x1b[2J") {
		t.Errorf("a reason must be shown without its control characters: %q", out)
	}
}

func TestReportAnswersAreInFileOrder(t *testing.T) {
	var r choiceReport
	at := func(file string, line int) contracts.Waiver {
		return contracts.Waiver{Rule: contracts.RuleForeignRouter, File: file, Line: line}
	}
	r.ask(nil, []contracts.Waiver{at("b.go", 1), at("a.go", 9), at("a.go", 2)})
	if len(r.Answered) != 3 || r.Answered[0].Waiver != at("a.go", 2) || r.Answered[2].Waiver != at("b.go", 1) {
		t.Errorf("answers = %+v", r.Answered)
	}
}

func TestReportJSONAddsOneField(t *testing.T) {
	type document struct {
		Schema int           `json:"schema"`
		Passed *bool         `json:"passed"`
		Report *choiceReport `json:"report"`
	}
	read := func(body string, args ...string) (document, string) {
		out, _ := captureVerify(t, append([]string{reportProject(t, map[string]string{"main.go": body}), "--json", "--no-vet"}, args...))
		var doc document
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return doc, out
	}
	doc, out := read(shop, "--report")
	if doc.Schema != contracts.JSONSchemaVersion || doc.Passed == nil || doc.Report == nil {
		t.Fatalf("not verify's document with a report field:\n%s", out)
	}
	r := doc.Report
	if r.Project != "example.com/shop" || r.Usage.Entities.CRUDOff != 1 {
		t.Errorf("report = %+v", r)
	}
	if len(r.Answered) != 1 || r.Answered[0].Reason != "the vendor SDK needs the default mux" {
		t.Errorf("answered = %+v", r.Answered)
	}
	open := 0
	for _, q := range r.Questions {
		open += len(q.Places)
	}
	if open == 0 || open != r.Open {
		t.Errorf("open = %d, places = %d", r.Open, open)
	}
	_, out = read(clean, "--report")
	if _, field, ok := strings.Cut(out, `"report"`); !ok || strings.Contains(field, "null") {
		t.Errorf("an empty list must be [] and not null: %s", out)
	}
	if doc, out = read(shop); doc.Report != nil {
		t.Errorf("a run without --report carries one:\n%s", out)
	}
}

func TestReportRefusesBaselineWrite(t *testing.T) {
	dir := reportProject(t, map[string]string{"main.go": clean})
	out, code := captureVerifyBoth(t, []string{dir, "--no-vet", "--report", "--baseline-write"})
	if code != 2 || !strings.Contains(out, "--report") {
		t.Errorf("exit = %d, want 2 naming --report\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, contracts.BaselineFileName)); err == nil {
		t.Error("a refused run wrote a baseline")
	}
}

func TestEveryQuestionNamesACatalogRuleOnce(t *testing.T) {
	seen := map[string]bool{}
	for _, topic := range topics {
		for _, q := range topic.questions {
			if _, ok := contracts.LookupRule(q.rule); !ok || seen[q.rule] || !strings.HasSuffix(q.ask, "?") || q.instead == "" {
				t.Errorf("%s: question %+v is unknown, repeated or incomplete", topic.id, q)
			}
			seen[q.rule] = true
		}
	}
	for _, rule := range []string{
		contracts.RuleForeignRouter, contracts.RuleSafeDefaultOff, contracts.RuleEntityRouteByHand,
		contracts.RuleHandrolledComponent, contracts.RuleHandrolledScript,
	} {
		if !seen[rule] {
			t.Errorf("no question asks about %s", rule)
		}
	}
}
