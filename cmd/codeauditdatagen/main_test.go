package main

import (
	"math/rand"
	"strings"
	"testing"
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
