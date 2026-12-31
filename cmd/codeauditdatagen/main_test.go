package main

import (
	"encoding/json"
	"flag"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/outputtest"
)

func TestUIKitTargetsUseRealFrameworkUIComponents(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	checked := 0
	for range 80 {
		_, single, _ := sampleUIKitUnderUse(rng)
		_, combo, _ := sampleMultiSlotCombo(rng)
		for _, line := range append(single, combo...) {
			if strings.Contains(line, "recipe=ui-components") {
				assertUIKitTargetLine(t, line)
				checked++
			}
		}
	}
	if checked == 0 {
		t.Fatal("expected at least one ui-components training target")
	}
}

func assertUIKitTargetLine(t *testing.T, line string) {
	t.Helper()
	if strings.Contains(line, "ui.Layout") {
		t.Fatalf("ui-components training target recommends nonexistent ui.Layout: %s", line)
	}
	for _, want := range []string{"ui.Stack", "ui.PageHeader", "ui.Card", "ui.DataTable", "ui.FilterToolbar", "ui.Form"} {
		if !strings.Contains(line, want) {
			t.Fatalf("ui-components training target missing %s: %s", want, line)
		}
	}
}

func TestGenerateSplitsHasZeroPromptLeakage(t *testing.T) {
	if _, _, _, err := generateSplits(rand.New(rand.NewSource(1)), -1, 0, 0); err == nil {
		t.Fatal("expected error for negative split size")
	}
	train, val, evals, err := generateSplits(rand.New(rand.NewSource(42)), 160, 40, 24)
	if err != nil {
		t.Fatalf("generateSplits: %v", err)
	}
	if len(train) != 160 || len(val) != 40 || len(evals) != 24 {
		t.Fatalf("unexpected split sizes: train=%d val=%d eval=%d", len(train), len(val), len(evals))
	}
	seen := map[string]string{}
	for _, r := range train {
		p := r.Messages[1].Content
		if prev, dup := seen[p]; dup {
			t.Fatalf("duplicate prompt in train (already in %s)", prev)
		}
		seen[p] = "train"
	}
	for _, r := range val {
		p := r.Messages[1].Content
		if prev, dup := seen[p]; dup {
			t.Fatalf("val prompt leaked from %s", prev)
		}
		seen[p] = "val"
	}
	for _, e := range evals {
		if prev, dup := seen[e.Prompt]; dup {
			t.Fatalf("eval prompt %s leaked from %s", e.ID, prev)
		}
		seen[e.Prompt] = "eval"
	}
}

func TestMainWritesTheRequestedSplitsDeterministically(t *testing.T) {
	oldArgs, oldFlags := os.Args, flag.CommandLine
	t.Cleanup(func() { os.Args, flag.CommandLine = oldArgs, oldFlags })
	generate := func() map[string]string {
		dir := filepath.Join(t.TempDir(), "nested", "out")
		os.Args = []string{"codeauditdatagen", "-out", dir, "-train", "6", "-val", "2", "-eval", "3", "-seed", "11"}
		flag.CommandLine = flag.NewFlagSet("codeauditdatagen", flag.ExitOnError)
		if out := outputtest.Stdout(t, main); out != "Generated train=6 val=2 eval=3 in "+dir+"\n" {
			t.Fatalf("stdout = %q", out)
		}
		files := map[string]string{}
		for name, rows := range map[string]int{"train.jsonl": 6, "val.jsonl": 2, "eval_prompts.jsonl": 3} {
			body, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
			if len(lines) != rows || !json.Valid([]byte(lines[0])) {
				t.Errorf("%s holds %d rows, want %d JSON rows", name, len(lines), rows)
			}
			files[name] = string(body)
		}
		return files
	}
	if first, second := generate(), generate(); !maps.Equal(first, second) {
		t.Error("the same seed wrote different files")
	}
	if err := writeJSONLFile(filepath.Join(t.TempDir(), "absent", "x.jsonl"), []int{1}); !os.IsNotExist(err) {
		t.Errorf("writing under a missing directory: %v", err)
	}
	if err := writeJSONLFile(filepath.Join(t.TempDir(), "x.jsonl"), []chan int{nil}); err == nil {
		t.Error("an unencodable row was written without an error")
	}
}
