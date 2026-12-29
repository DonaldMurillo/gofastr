package contracts

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
)

// BaselineFileName is the conventional location for a recorded baseline,
// at the project root.
const BaselineFileName = ".gofastr-contracts-baseline.json"

// BaselineSchemaVersion guards the on-disk shape; a newer file is refused.
const BaselineSchemaVersion = 1

// Baseline is the debt an existing codebase has agreed to carry, counted
// per (rule, file): a finding may move within its file, one more fails.
type Baseline struct {
	Schema int `json:"schema"`
	// Generated is when the baseline was recorded, RFC 3339 UTC.
	Generated string `json:"generated"`
	// Note is free text explaining why this debt is accepted.
	Note string `json:"note,omitempty"`
	// Counts maps rule ID → file → number of accepted findings.
	Counts   map[string]map[string]int `json:"counts"`
	Deferred []BaselineDeferral        `json:"deferred,omitempty"`
}

// BaselineDeferral identifies a finding already excluded when the baseline was recorded.
type BaselineDeferral struct {
	RuleID string `json:"rule"`
	File   string `json:"file"`
	Target string `json:"target"`
}

// NewBaseline accepts waivable diagnostics at or above the report's fail-on severity.
func NewBaseline(r *Report, now time.Time, note string) *Baseline {
	b := &Baseline{
		Schema: BaselineSchemaVersion, Generated: now.UTC().Format(time.RFC3339),
		Note: note, Counts: map[string]map[string]int{},
	}
	for _, d := range r.Diagnostics {
		if d.Unwaivable || d.Severity < r.FailOn {
			continue
		}
		if b.Counts[d.RuleID] == nil {
			b.Counts[d.RuleID] = map[string]int{}
		}
		b.Counts[d.RuleID][d.File]++
	}
	for _, d := range r.deferredSlots {
		if b.Counts[d.RuleID][d.File] > 0 {
			b.Deferred = append(b.Deferred, d)
		}
	}
	return b
}

// Total is the number of accepted findings across every rule and file.
func (b *Baseline) Total() int {
	if b == nil {
		return 0
	}
	n := 0
	for _, files := range b.Counts {
		for _, c := range files {
			n += c
		}
	}
	return n
}

// WriteBaseline saves a baseline atomically as indented JSON with sorted
// keys, creating its directory.
func WriteBaseline(path string, b *Baseline) error {
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return fmt.Errorf("encode baseline: %w", err)
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}
	if err := atomicfile.WriteFile(path, append(data, '\n'), atomicfile.Mode(0o644)); err != nil {
		return fmt.Errorf("write baseline: %w", err)
	}
	return nil
}

// ReadBaseline loads a baseline. A missing file returns (nil, nil); a
// newer schema is an error.
func ReadBaseline(path string) (*Baseline, error) {
	data, err := atomicfile.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read baseline %s: %w", path, err)
	}
	var b Baseline
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("parse baseline %s: %w", path, err)
	}
	if b.Schema > BaselineSchemaVersion {
		return nil, fmt.Errorf("baseline %s is version %d, this build understands %d: re-record it",
			path, b.Schema, BaselineSchemaVersion)
	}
	if b.Counts == nil {
		b.Counts = map[string]map[string]int{}
	}
	return &b, nil
}

// BaselineResult is what applying a baseline did to a report.
type BaselineResult struct {
	// Accepted is how many findings the baseline absorbed.
	Accepted int
	// Fixed lists (rule, file) pairs where fewer findings occur now than
	// the baseline records.
	Fixed []BaselineDelta
}

// BaselineDelta is one (rule, file) whose accepted count is now too high.
type BaselineDelta struct {
	RuleID   string
	File     string
	Baseline int
	Current  int
}

// ApplyBaseline removes baselined findings from the report and returns
// what it absorbed. It drops worst-first within each (rule, file), counts
// a suppressed finding against its slot, and acts only once per report.
func (r *Report) ApplyBaseline(b *Baseline) BaselineResult {
	var res BaselineResult
	if b == nil || len(b.Counts) == 0 || r.baselineApplied {
		return res
	}
	r.baselineApplied = true
	remaining := cloneBaselineCounts(b.Counts)
	prior := map[BaselineDeferral]int{}
	for _, d := range b.Deferred {
		prior[d]++
	}
	for _, d := range r.deferredSlots {
		if prior[d] > 0 {
			prior[d]--
			continue
		}
		r.claimSlot(d.RuleID, d.File)
	}
	claimed := claimSuppressedSlots(r.suppressedAt, remaining)

	kept := r.Diagnostics[:0]
	for _, d := range r.Diagnostics {
		if files := remaining[d.RuleID]; !d.Unwaivable && files[d.File] > 0 {
			files[d.File]--
			res.Accepted++
			continue
		}
		kept = append(kept, d)
	}
	r.Diagnostics, r.Baselined = kept, res.Accepted
	res.Fixed = collectBaselineFixed(b.Counts, remaining, claimed)
	r.BaselineFixed = len(res.Fixed)
	r.summarize()
	return res
}

func cloneBaselineCounts(src map[string]map[string]int) map[string]map[string]int {
	out := make(map[string]map[string]int, len(src))
	for rule, files := range src {
		out[rule] = maps.Clone(files)
	}
	return out
}

func claimSuppressedSlots(suppressed, remaining map[string]map[string]int) map[string]map[string]int {
	claimed := map[string]map[string]int{}
	for rule, files := range suppressed {
		rem := remaining[rule]
		if rem == nil {
			continue
		}
		for file, n := range files {
			if take := min(n, rem[file]); take > 0 {
				rem[file] -= take
				if claimed[rule] == nil {
					claimed[rule] = map[string]int{}
				}
				claimed[rule][file] = take
			}
		}
	}
	return claimed
}

func collectBaselineFixed(orig, remaining, claimed map[string]map[string]int) []BaselineDelta {
	var fixed []BaselineDelta
	for rule, files := range remaining {
		for file, left := range files {
			if left += claimed[rule][file]; left > 0 {
				fixed = append(fixed, BaselineDelta{
					RuleID: rule, File: file, Baseline: orig[rule][file], Current: orig[rule][file] - left,
				})
			}
		}
	}
	sort.Slice(fixed, func(i, j int) bool {
		if fixed[i].File != fixed[j].File {
			return fixed[i].File < fixed[j].File
		}
		return fixed[i].RuleID < fixed[j].RuleID
	})
	return fixed
}
