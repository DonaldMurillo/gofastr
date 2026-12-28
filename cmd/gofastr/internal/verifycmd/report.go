package verifycmd

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

// choiceReport is what --report prints in place of the findings, and the
// "report" field it adds to --json.
type choiceReport struct {
	Project   string          `json:"project"` // module path, or the directory name without a go.mod
	Framework string          `json:"framework,omitempty"`
	Usage     analyzers.Usage `json:"usage"`
	// Open counts the places in Questions.
	Open      int        `json:"open"`
	Questions []asked    `json:"questions"`
	Answered  []answered `json:"answered"`
	// Other counts the findings the report has no question for.
	Other int `json:"other"`
	// Unread are the files that could not be read or parsed.
	Unread []string `json:"unread"`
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

// newChoiceReport sorts found's findings and the waivers into questions and
// answers. The usage counts are the whole project's, however found is narrowed.
func newChoiceReport(pass *contracts.Pass, found *contracts.Report, waivers []contracts.Waiver) *choiceReport {
	r := &choiceReport{
		Project: pass.ModulePath, Usage: analyzers.ReadUsage(pass),
		Questions: []asked{}, Answered: []answered{}, Unread: unreadFiles(pass),
	}
	if r.Project == "" {
		r.Project = filepath.Base(pass.Root)
	}
	if version, _, err := project.GoModGofastrVersion(pass.Root); err == nil {
		r.Framework = version
	}
	r.ask(found.Diagnostics, waivers)
	return r
}

func unreadFiles(pass *contracts.Pass) []string {
	unread := pass.Unparsed()
	out := []string{}
	for _, file := range slices.Sorted(maps.Keys(unread)) {
		out = append(out, fmt.Sprintf("%s: %s", file, unread[file]))
	}
	return out
}

func (r *choiceReport) ask(found []contracts.Diagnostic, waivers []contracts.Waiver) {
	waivers = slices.SortedStableFunc(slices.Values(waivers), func(a, b contracts.Waiver) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line))
	})
	byRule := map[string][]place{}
	for _, d := range found {
		byRule[d.RuleID] = append(byRule[d.RuleID], place{File: d.File, Line: d.Line, Severity: d.Severity, Message: d.Message, Evidence: d.Evidence})
	}
	for _, t := range topics {
		for _, q := range t.questions {
			r.askOne(t.id, q, byRule[q.rule], waivers)
		}
	}
	r.Other = len(found) - r.Open
}

func (r *choiceReport) askOne(topic string, q question, places []place, waivers []contracts.Waiver) {
	for _, w := range waivers {
		if w.Rule == q.rule {
			r.Answered = append(r.Answered, answered{Topic: topic, Ask: q.ask, Waiver: w})
		}
	}
	if len(places) > 0 {
		r.Open += len(places)
		r.Questions = append(r.Questions, asked{Topic: topic, Rule: q.rule, Ask: q.ask, Instead: q.instead, Places: places})
	}
}

// withJSONField appends a marshaled field to a verify JSON document.
func withJSONField(doc []byte, name string, v any) ([]byte, error) {
	field, err := json.MarshalIndent(v, "  ", "  ")
	if err != nil {
		return nil, err
	}
	head := bytes.TrimSuffix(bytes.TrimSpace(doc), []byte("\n}"))
	return slices.Concat(head, []byte(",\n  \""+name+"\": "), field, []byte("\n}")), nil
}

// withReport adds r to a verify JSON document as its last field.
func withReport(doc []byte, r *choiceReport) ([]byte, error) {
	return withJSONField(doc, "report", r)
}
