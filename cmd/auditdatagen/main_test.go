package main

import (
	"bytes"
	"encoding/json"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

//gofastr:test-reads /ml/audit/benchmark.jsonl
func TestGoldBenchmarkRegeneration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "benchmark.jsonl")
	if err := generateGoldBenchmark(path); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("..", "..", "ml", "audit", "benchmark.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("regeneration changed the gold benchmark; check prompt identity before reusing case IDs")
	}
	rows := bytes.Split(bytes.TrimSpace(got), []byte("\n"))
	if len(rows) != 80 {
		t.Fatalf("got %d gold cases, want 80", len(rows))
	}
	for _, row := range rows {
		var c goldCase
		if err := json.Unmarshal(row, &c); err != nil || c.Snapshot == nil {
			t.Fatalf("invalid gold case %q: %v", c.ID, err)
		}
		w, o := float64(c.Snapshot.Viewport.Width), c.Snapshot.Overflow
		if o.DocClientWidth != w || o.DocScrollWidth != w+o.OverflowPx {
			t.Errorf("%s: document widths %g/%g disagree with viewport %g and overflow %g", c.ID, o.DocClientWidth, o.DocScrollWidth, w, o.OverflowPx)
		}
	}
}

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

func TestRecordRowPromptHashesPreventsTrainValOverlap(t *testing.T) {
	blocked := map[string]bool{}
	rng := rand.New(rand.NewSource(42))
	trainRows, err := generateDataset(rng, 40, blocked)
	if err != nil {
		t.Fatalf("generate train: %v", err)
	}
	recordRowPromptHashes(blocked, trainRows)
	valRows, err := generateDataset(rand.New(rand.NewSource(42)), 40, blocked)
	if err != nil {
		t.Fatalf("generate val: %v", err)
	}
	trainPrompts := map[string]bool{}
	for _, r := range trainRows {
		trainPrompts[r.Messages[1].Content] = true
	}
	for _, r := range valRows {
		if trainPrompts[r.Messages[1].Content] {
			t.Fatalf("validation row duplicated a training prompt")
		}
	}
}
