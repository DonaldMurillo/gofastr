package codeaudit

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type stubNeuralAuditor struct {
	name  string
	reply string
	err   error
	calls int
}

func (s *stubNeuralAuditor) Name() string { return s.name }

func (s *stubNeuralAuditor) AuditCode(_ context.Context, _ string) (NeuralCodeResult, error) {
	s.calls++
	if s.err != nil {
		return NeuralCodeResult{}, s.err
	}
	return NeuralCodeResult{
		RawText:    s.reply,
		Confidence: 0.91,
		ModelName:  s.name,
		LatencyMs:  4,
	}, nil
}

func TestPass2NeuralGGUFGateAndFallback(t *testing.T) {
	dir := writeAppTree(t, map[string]string{
		"main.go": `package main

import (
	"net/http"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
)

func wire(app *framework.App, r *router.Router, mgr *auth.Manager) {
	app.Use(auth.SessionMiddleware(mgr))
	r.Get("/reports", func(w http.ResponseWriter, req *http.Request) {})
}
`,
		"main_test.go": "package main\nimport \"testing\"\nfunc TestReports(t *testing.T) {}\n",
	})

	// 1. Valid Pass 2 GGUF response + hallucinated slot -> valid line kept, hallucination rejected, S1 fallback skipped.
	good := &stubNeuralAuditor{
		name: "gguf:test-code-s1",
		reply: strings.Join([]string{
			"ESCALATE: slot=$ROUTE0 reason=Reports route visibility depends on product intent",
			"RECIPE: slot=$ROUTE99 recipe=auth reason=Hallucinated route fix=Ignored",
		}, "\n"),
	}
	g, err := Run(context.Background(), RunConfig{Root: dir, NeuralAuditor: good})
	if err != nil {
		t.Fatalf("Run with good neural auditor: %v", err)
	}
	if good.calls != 1 {
		t.Fatalf("expected 1 neural call, got %d", good.calls)
	}
	if len(g.Escalations) != 1 || g.Escalations[0].Slot != "$ROUTE0" {
		t.Fatalf("expected verified $ROUTE0 escalation from Pass 2 GGUF, got %+v", g.Escalations)
	}

	// 2. Failing/errored Pass 2 GGUF -> automatic fallback to built-in Calibrated Local S1.
	bad := &stubNeuralAuditor{name: "gguf:broken", err: errors.New("corrupt weights")}
	gFallback, err := Run(context.Background(), RunConfig{Root: dir, NeuralAuditor: bad})
	if err != nil {
		t.Fatalf("Run with failing neural auditor: %v", err)
	}
	hasFallbackS1 := false
	for _, tr := range gFallback.Traces {
		if tr.Stage == StageCalibratedS1 {
			hasFallbackS1 = true
		}
	}
	if !hasFallbackS1 || len(gFallback.Escalations) != 1 {
		t.Fatalf("expected seamless fallback to calibrated S1, traces=%+v esc=%+v", gFallback.Traces, gFallback.Escalations)
	}

	// 3. Clean app with 0 candidate slots -> lazy auditor is NEVER called (0ms / 0MB RAM).
	cleanDir := writeAppTree(t, map[string]string{
		"main.go":      "package main\nfunc main() {}\n",
		"main_test.go": "package main\nimport \"testing\"\nfunc TestMain(t *testing.T) {}\n",
	})
	lazy := &stubNeuralAuditor{name: "gguf:lazy", reply: "PASS: clean"}
	if _, err := Run(context.Background(), RunConfig{Root: cleanDir, NeuralAuditor: lazy}); err != nil {
		t.Fatalf("Run on clean dir: %v", err)
	}
	if lazy.calls != 0 {
		t.Fatalf("expected 0 neural calls on clean app (lazy 0ms/0MB), got %d", lazy.calls)
	}
}
