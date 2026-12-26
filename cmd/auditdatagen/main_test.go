package main

import (
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadGoldPromptHashesErrorsOnInvalidInputs(t *testing.T) {
	dir := t.TempDir()

	if _, err := loadGoldPromptHashes(filepath.Join(dir, "missing.jsonl")); err == nil {
		t.Fatal("expected error for missing gold benchmark file")
	}

	badJSON := filepath.Join(dir, "bad.jsonl")
	if err := os.WriteFile(badJSON, []byte("{not-json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadGoldPromptHashes(badJSON); err == nil {
		t.Fatal("expected error for malformed JSONL gold record")
	}

	noSnap := filepath.Join(dir, "nosnap.jsonl")
	if err := os.WriteFile(noSnap, []byte(`{"id":"g1","category":"clean_form","expected":"PASS: ok"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadGoldPromptHashes(noSnap); err == nil {
		t.Fatal("expected error for gold record with missing snapshot")
	}
}

func TestGenerateDatasetPreservesRequestedSize(t *testing.T) {
	blocked := map[string]bool{}
	if _, err := generateDataset(rand.New(rand.NewSource(1)), -1, blocked); err == nil {
		t.Fatal("expected error for negative dataset size")
	}
	for _, want := range []int{0, 5, 20, 21} {
		rows, err := generateDataset(rand.New(rand.NewSource(42)), want, blocked)
		if err != nil {
			t.Fatalf("generateDataset(%d): %v", want, err)
		}
		if len(rows) != want {
			t.Fatalf("generateDataset(%d) produced %d rows, want %d", want, len(rows), want)
		}
	}
}
