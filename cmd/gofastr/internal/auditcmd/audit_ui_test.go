package auditcmd

import (
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func TestParseUIArgsSpaceAndEqualsForms(t *testing.T) {
	opts := parseUIArgs([]string{
		"--url", "http://127.0.0.1:8080",
		"--pages=/,/dashboard",
		"--viewports", "desktop,mobile",
		"--schemes=light,dark",
		"--a11y",
		"--json",
		"--model=local",
		"--rules", "ui-rules.yml",
		"--llm-url", "http://127.0.0.1:11434/v1/chat/completions",
		"--llm-model=qwen2.5",
	})
	if opts.badFlag != "" || opts.missingValue != "" {
		t.Fatalf("unexpected arg error: bad=%q missing=%q", opts.badFlag, opts.missingValue)
	}
	if opts.baseURL != "http://127.0.0.1:8080" || len(opts.pages) != 2 || len(opts.viewports) != 2 || len(opts.schemes) != 2 {
		t.Fatalf("unexpected parsed opts: %+v", opts)
	}
	if !opts.a11y || !opts.jsonOut || opts.model != "local" || opts.rules != "ui-rules.yml" || opts.llmModel != "qwen2.5" {
		t.Fatalf("unexpected flags: %+v", opts)
	}
}

func TestUIArgsRefusesMissingValueAndBadFlag(t *testing.T) {
	opts := parseUIArgs([]string{"--url", "--json"})
	if opts.missingValue != "--url" {
		t.Fatalf("expected missingValue --url, got %+v", opts)
	}
	opts2 := parseUIArgs([]string{"--nope"})
	if opts2.badFlag != "--nope" {
		t.Fatalf("expected badFlag --nope, got %+v", opts2)
	}
}

func TestRunAuditUIHelpAndValidationExits(t *testing.T) {
	if code := clitest.CovT_capExit(t, func() { RunAudit([]string{"ui", "--help"}) }); code != 0 {
		t.Fatalf("audit ui --help exit = %d, want 0", code)
	}
	if code := clitest.CovT_capExit(t, func() { RunAudit([]string{"ui"}) }); code != 2 {
		t.Fatalf("bare audit ui exit = %d, want 2", code)
	}
	if code := clitest.CovT_capExit(t, func() { RunAudit([]string{"ui", "--url", "ftp://bad"}) }); code != 2 {
		t.Fatalf("non-http audit ui --url exit = %d, want 2", code)
	}
	if code := clitest.CovT_capExit(t, func() { RunAudit([]string{"ui", "--url", "http://127.0.0.1:8080", "--as", "admin"}) }); code != 2 {
		t.Fatalf("audit ui --as without --dir exit = %d, want 2", code)
	}
	t.Setenv("GOFASTR_AUDIT_VISION_HEAD", "")
	if code := clitest.CovT_capExit(t, func() {
		RunAudit([]string{"ui", "--url", "http://127.0.0.1:8080", "--vision-url", "http://127.0.0.1:9000/embed"})
	}); code != 2 {
		t.Fatalf("audit ui --vision-url without --vision-head exit = %d, want 2", code)
	}
	optsHead := parseUIArgs([]string{"--vision-url", "http://127.0.0.1:9000/embed", "--vision-head", "head.json"})
	if optsHead.visionHead != "head.json" || optsHead.badFlag != "" || optsHead.missingValue != "" {
		t.Fatalf("unexpected --vision-head parse: %+v", optsHead)
	}
	if code := clitest.CovT_capExit(t, func() { RunAudit([]string{"model", "--help"}) }); code != 0 {
		t.Fatalf("audit model --help exit = %d, want 0", code)
	}
	if code := clitest.CovT_capExit(t, func() { RunAudit([]string{"model"}) }); code != 2 {
		t.Fatalf("bare audit model exit = %d, want 2", code)
	}
	missingModel := filepath.Join(t.TempDir(), "missing.gguf")
	if code := clitest.CovT_capExit(t, func() {
		RunAudit([]string{"ui", "--url", "http://127.0.0.1:8080", "--model", missingModel})
	}); code != 2 {
		t.Fatalf("audit ui with nonexistent explicit --model exit = %d, want 2", code)
	}
}

func TestBuildUIRunConfigDisablesS1ForAllDisableAliases(t *testing.T) {
	for _, alias := range []string{"off", "none", "false", "0", "NONE"} {
		cfg := buildUIRunConfig(uiArgs{baseURL: "http://127.0.0.1:8080", model: alias})
		if !cfg.DisableS1 {
			t.Errorf("buildUIRunConfig(--model %q): DisableS1 = false, want true", alias)
		}
	}
	cfgAuto := buildUIRunConfig(uiArgs{baseURL: "http://127.0.0.1:8080", model: "auto"})
	if cfgAuto.DisableS1 {
		t.Error("buildUIRunConfig(--model auto): DisableS1 = true, want false")
	}
}
