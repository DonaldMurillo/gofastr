package doctorcmd

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func TestMain(m *testing.M) { clitest.Main(m) }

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

func projectDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module example.com/shop\n\ngo 1.26\n\nrequire github.com/DonaldMurillo/gofastr v0.97.0\n")
	for name, body := range files {
		clitest.WriteFileAll(t, filepath.Join(dir, name), body)
	}
	return dir
}

func doctor(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	stderr = clitest.CovT_capStderr(t, func() {
		stdout = clitest.CovT_capStdout(t, func() {
			code = clitest.CovT_capExit(t, func() { RunDoctor(args) })
		})
	})
	return stdout, stderr, max(code, 0)
}

func TestDoctorAsksAndShowsAnswers(t *testing.T) {
	out, _, code := doctor(t, projectDir(t, map[string]string{"main.go": shop}))
	if code != 0 {
		t.Fatalf("exit = %d, want 0: open questions do not fail a report\n%s", code, out)
	}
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
}

func TestDoctorStrictFailsOnlyWithOpenQuestions(t *testing.T) {
	if _, _, code := doctor(t, projectDir(t, map[string]string{"main.go": shop}), "--strict"); code != 1 {
		t.Errorf("open question under --strict: exit %d, want 1", code)
	}
	out, _, code := doctor(t, projectDir(t, map[string]string{"main.go": clean}), "--strict")
	if code != 0 || !strings.Contains(out, "No open questions") {
		t.Errorf("clean project under --strict: exit %d\n%s", code, out)
	}
}

func TestDoctorUnreadableSourceFails(t *testing.T) {
	out, _, code := doctor(t, projectDir(t, map[string]string{"main.go": clean, "broken.go": "package main\n\nfunc {\n"}))
	if code != 1 || !strings.Contains(out, "broken.go") || strings.Contains(out, "No open questions") {
		t.Errorf("exit = %d, want 1 naming broken.go and no all-clear\n%s", code, out)
	}
}

func TestDoctorTopicNarrows(t *testing.T) {
	dir := projectDir(t, map[string]string{"main.go": shop})
	out, _, _ := doctor(t, dir, "--topic", "entities")
	if !strings.Contains(out, "GOFASTR2004") || strings.Contains(out, "Who may call this?") {
		t.Errorf("--topic entities:\n%s", out)
	}
	out, _, _ = doctor(t, dir, "--topic=access,styles")
	if strings.Contains(out, "GOFASTR2004") || !strings.Contains(out, "Who may call this?") {
		t.Errorf("--topic access,styles:\n%s", out)
	}
}

func TestDoctorAllPrintsEveryPlace(t *testing.T) {
	routes := strings.Repeat("\tr.Post(\"/x\", http.HandlerFunc(create))\n", placesShown+2)
	dir := projectDir(t, map[string]string{"main.go": strings.Replace(shop, "\tr.Post(\"/posts\", http.HandlerFunc(create))\n", routes, 1)})
	out, _, _ := doctor(t, dir, "--topic", "access")
	if !strings.Contains(out, "and 2 more: gofastr doctor --topic access --all") {
		t.Errorf("short report does not say what it left out:\n%s", out)
	}
	out, _, _ = doctor(t, dir, "--topic", "access", "--all")
	if n := strings.Count(out, "POST /x"); n != placesShown+2 {
		t.Errorf("--all printed %d places, want %d\n%s", n, placesShown+2, out)
	}
}

func TestDoctorJSON(t *testing.T) {
	out, _, code := doctorJSON(t, projectDir(t, map[string]string{"main.go": shop}), "--json")
	if code != 0 {
		t.Fatalf("exit = %d", code)
	}
	var doc report
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if doc.Schema != schemaVersion || doc.Project != "example.com/shop" || doc.Usage.Entities.CRUDOff != 1 {
		t.Errorf("document = %+v", doc)
	}
	if len(doc.Answered) != 1 || doc.Answered[0].Reason != "the vendor SDK needs the default mux" {
		t.Errorf("answered = %+v", doc.Answered)
	}
	open := 0
	for _, q := range doc.Questions {
		open += len(q.Places)
	}
	if open == 0 || open != doc.Open {
		t.Errorf("open = %d, places = %d", doc.Open, open)
	}
	out, _, code = doctorJSON(t, projectDir(t, map[string]string{"main.go": clean}), "--json")
	if code != 0 || strings.Contains(out, "null") {
		t.Errorf("exit %d; an empty list must be [] and not null: %s", code, out)
	}
}

func doctorJSON(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	stderr = clitest.CovT_capStderr(t, func() {
		stdout = clitest.CovT_capStdout(t, func() {
			code = clitest.CovT_capExit(t, func() {
				defer cli.BeginJSON()()
				RunDoctor(args)
			})
		})
	})
	return stdout, stderr, max(code, 0)
}

func TestDoctorUsageErrorsExitTwo(t *testing.T) {
	dir := projectDir(t, map[string]string{"main.go": clean})
	bad := projectDir(t, map[string]string{"main.go": clean, "gofastr.settings.yml": "contracts:\n  rules:\n    NOPE1: off\n"})
	for _, args := range [][]string{
		{"--nope"}, {"--topic"}, {"--topic", "nope"}, {"--topic="}, {dir, dir}, {filepath.Join(dir, "missing")}, {bad},
	} {
		if _, stderr, code := doctor(t, args...); code != 2 || stderr == "" {
			t.Errorf("doctor %q: exit %d, stderr %q; want 2 and a reason", args, code, stderr)
		}
	}
	out, _, code := doctorJSON(t, "--json", "--nope")
	var doc map[string]string
	if err := json.Unmarshal([]byte(out), &doc); code != 2 || err != nil || doc["error"] == "" {
		t.Errorf("--json usage error: exit %d, stdout %q", code, out)
	}
}

func TestDoctorHelp(t *testing.T) {
	out, _, code := doctor(t, "--help")
	if code != 0 {
		t.Errorf("exit = %d", code)
	}
	for _, id := range topicIDs() {
		if !strings.Contains(out, id) {
			t.Errorf("help does not name topic %s", id)
		}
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
