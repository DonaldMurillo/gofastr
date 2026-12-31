package contracts

import (
	"fmt"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Analyzer is one detector: a name, the rules it may emit, and a Run.
type Analyzer struct {
	// Name is the stable identifier used by `--analyzer` and in timings.
	Name string
	// Doc is one line describing what the analyzer looks at.
	Doc string
	// Rules are the IDs this analyzer may emit. [Run] drops a diagnostic
	// naming any other rule and reports it as an analyzer error.
	Rules []string
	// Run inspects the pass. Returning an error aborts only this
	// analyzer; the rest of the run continues and the error is reported.
	Run func(*Pass) ([]Diagnostic, error)
}

// Capabilities are the distinct capabilities this analyzer's rules cover.
func (a *Analyzer) Capabilities() []Capability {
	seen := map[Capability]bool{}
	var out []Capability
	for _, id := range a.Rules {
		if r, ok := LookupRule(id); ok && !seen[r.Capability] {
			seen[r.Capability] = true
			out = append(out, r.Capability)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Order() < out[j].Order() })
	return out
}

var (
	analyzerMu sync.RWMutex
	analyzers  = map[string]*Analyzer{}
)

// Register adds analyzers to the process-wide set. It panics on a missing
// name or Run, no rules, a duplicate name, or a rule the catalog lacks,
// without partially registering earlier entries in the same call.
func Register(as ...*Analyzer) {
	analyzerMu.Lock()
	defer analyzerMu.Unlock()
	seen := make(map[string]bool, len(as))
	for _, a := range as {
		validateAnalyzer(a)
		if _, dup := analyzers[a.Name]; dup || seen[a.Name] {
			panic("contracts: duplicate analyzer " + a.Name)
		}
		seen[a.Name] = true
	}
	for _, a := range as {
		analyzers[a.Name] = a
	}
}

// Replace registers each analyzer, replacing any existing analyzer with the
// same Name. Callers embedding framework/contracts can use this to plug in
// their own implementation for a built-in analyzer such as "complexity" or
// "duplication" while keeping config, waivers, baselines, and output formats.
// Like Register, it panics on a missing name or Run, no rules, or an unknown
// or non-canonical rule ID, without mutating earlier entries in the batch.
func Replace(as ...*Analyzer) {
	analyzerMu.Lock()
	defer analyzerMu.Unlock()
	for _, a := range as {
		validateAnalyzer(a)
	}
	for _, a := range as {
		analyzers[a.Name] = a
	}
}

func validateAnalyzer(a *Analyzer) {
	if a == nil || a.Name == "" {
		panic("contracts: analyzer needs a name")
	}
	if a.Run == nil {
		panic("contracts: analyzer " + a.Name + " has no Run")
	}
	if len(a.Rules) == 0 {
		panic("contracts: analyzer " + a.Name + " declares no rules")
	}
	for _, id := range a.Rules {
		rule, ok := LookupRule(id)
		if !ok || rule.ID != id {
			panic(fmt.Sprintf("contracts: analyzer %s declares unknown rule %s", a.Name, id))
		}
	}
}

// Analyzers returns every registered analyzer, name-sorted.
func Analyzers() []*Analyzer {
	analyzerMu.RLock()
	out := make([]*Analyzer, 0, len(analyzers))
	for _, a := range analyzers {
		out = append(out, a)
	}
	analyzerMu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// HasAnalyzerRuleMatching reports whether any registered analyzer declares a rule
// matching pred, without allocating or reflecting on *Analyzer slices.
func HasAnalyzerRuleMatching(pred func(string) bool) bool {
	analyzerMu.RLock()
	defer analyzerMu.RUnlock()
	for _, a := range analyzers {
		for _, id := range a.Rules {
			if pred(id) {
				return true
			}
		}
	}
	return false
}

// RunOptions narrows a run. An empty filter means everything.
type RunOptions struct {
	// Capabilities restricts rule findings to these capabilities and meta.
	// Empty includes all capabilities.
	Capabilities []Capability
	// Analyzers restricts the run by analyzer name. Empty runs them all.
	Analyzers []string
	// Parallel caps concurrent analyzers. Zero uses GOMAXPROCS.
	Parallel int
}

func (o RunOptions) wants(a *Analyzer) bool {
	if len(o.Analyzers) > 0 && !slices.Contains(o.Analyzers, a.Name) {
		return false
	}
	return len(o.Capabilities) == 0 || slices.ContainsFunc(a.Capabilities(), o.includesCapability)
}

func (o RunOptions) includesCapability(cap Capability) bool {
	return cap == CapMeta || len(o.Capabilities) == 0 || slices.Contains(o.Capabilities, cap)
}

// AnalyzerTiming records how long one analyzer took and what it found.
type AnalyzerTiming struct {
	Name        string        `json:"name"`
	Duration    time.Duration `json:"-"`
	Millis      float64       `json:"ms"`
	Diagnostics int           `json:"diagnostics"`
	Error       string        `json:"error,omitempty"`
}

// Run executes the selected analyzers against the pass and assembles a
// [Report]: diagnostics normalized against the catalog, relaxed by config,
// filtered by suppression, deduplicated, and sorted. It errors when no
// analyzer is registered, the pass found no files or could not read some,
// or an unknown analyzer name is requested.
func Run(p *Pass, opts RunOptions) (*Report, error) {
	if err := runnable(p); err != nil {
		return nil, err
	}
	selected, err := selectAnalyzers(opts)
	if err != nil {
		return nil, err
	}

	// Coverage evidence is specific to this run. A reused Pass must not
	// carry a prior manifest's successes across a missing or changed file.
	if len(p.Config.Deferrals) > 0 {
		run := *p
		run.covered = make(map[deferKey]bool)
		p = &run
	}
	start := time.Now()
	raw, timings := runAll(p, selected, opts.Parallel)
	sup := collectSuppressions(p)

	report := &Report{
		Root: p.Root, ConfigPath: p.Config.Path, Unparsed: len(p.Unparsed()),
		Capabilities: opts.Capabilities, Timings: timings, FailOn: p.Config.FailOn, Relaxations: p.Config.Relaxations(),
	}
	for _, t := range timings {
		if t.Error != "" {
			report.Errors = append(report.Errors, fmt.Sprintf("%s: %s", t.Name, t.Error))
		}
	}

	settle := settlement{pass: p, opts: opts, sup: sup, report: report}
	kept := make([]Diagnostic, 0, len(raw))
	for _, d := range append(raw, sup.issues...) {
		if d, ok := settle.keep(d); ok {
			kept = append(kept, d)
		}
	}
	kept = dedupe(append(kept, settle.stale(selected)...))
	sortDiagnostics(kept)
	report.Diagnostics = kept
	report.evaluateDeferrals(p, settle.activeRules(selected), raw, len(opts.Analyzers) == 0 && len(opts.Capabilities) == 0)
	report.Duration = time.Since(start)
	report.summarize()
	return report, nil
}

func runnable(p *Pass) error {
	if p == nil {
		return fmt.Errorf("contracts: nil pass")
	}
	if len(Analyzers()) == 0 {
		return fmt.Errorf(`contracts: no analyzers registered: import _ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers" in the binary that calls Run`)
	}
	if len(p.files) == 0 {
		return fmt.Errorf("contracts: no analysable source files discovered under %q", p.Root)
	}
	return p.discoveryError()
}

func selectAnalyzers(opts RunOptions) ([]*Analyzer, error) {
	selected := make([]*Analyzer, 0)
	known := map[string]bool{}
	for _, a := range Analyzers() {
		known[a.Name] = true
		if opts.wants(a) {
			selected = append(selected, a)
		}
	}
	for _, name := range opts.Analyzers {
		if !known[name] {
			return nil, fmt.Errorf("unknown analyzer %q: run `gofastr verify --list` to see the catalog", name)
		}
	}
	return selected, nil
}

// settlement decides which raw findings a report keeps.
type settlement struct {
	pass   *Pass
	opts   RunOptions
	sup    *suppressionSet
	report *Report
}

// keep fills d from the catalog and reports whether the filters, the config
// and the waivers leave it in the report.
func (s settlement) keep(d Diagnostic) (Diagnostic, bool) {
	rule, ok := LookupRule(d.RuleID)
	if !ok {
		s.report.Errors = append(s.report.Errors,
			fmt.Sprintf("diagnostic references unknown rule %q at %s", d.RuleID, d.Location()))
		return d, false
	}
	if !s.opts.includesCapability(rule.Capability) {
		return d, false
	}
	sev := rule.Severity
	if !d.Unwaivable {
		sev = s.pass.Config.SeverityFor(rule)
		if sev == SeverityOff || s.pass.Config.ExemptFor(rule, d.File) || s.waived(d, rule) {
			return d, false
		}
	}
	d.Slug, d.Capability, d.Severity, d.Rule = rule.Slug, rule.Capability, sev, &rule
	if d.Suggestion == "" {
		d.Suggestion = rule.Fix
	}
	if d.Snippet == "" && d.Line > 0 && !d.RedactSnippet {
		d.Snippet = s.pass.Line(d.File, d.Line)
	}
	return d, true
}

func (s settlement) waived(d Diagnostic, rule Rule) bool {
	reason, ok := s.sup.waive(d, rule)
	if !ok {
		reason, ok = s.pass.Config.AllowFor(s.pass, d, rule)
	}
	if ok {
		s.report.noteSuppressed(d, reason, s.pass.Config.Deferrals)
	}
	return ok
}

func (s settlement) stale(selected []*Analyzer) []Diagnostic {
	config := s.pass.Config
	rule, _ := LookupRule(RuleSuppressionStale)
	if !config.Enabled(rule) {
		return nil
	}
	stale := slices.DeleteFunc(s.sup.stale(s.activeRules(selected)), func(sup *suppression) bool {
		return config.ExemptFor(rule, sup.File)
	})
	// Consume GOFASTR0002 waivers before reporting the survivors.
	for _, sup := range stale {
		s.sup.suppressed(Diagnostic{File: sup.File, Line: sup.Comment.Line}, rule)
	}
	var out []Diagnostic
	for _, sup := range stale {
		if sup.used {
			continue
		}
		d := sup.staleDiagnostic(s.pass)
		if s.waived(d, rule) {
			continue
		}
		d.Slug, d.Capability, d.Severity, d.Rule = rule.Slug, rule.Capability, config.SeverityFor(rule), &rule
		d.Fix = sup.deletion(s.pass)
		out = append(out, d)
	}
	return out
}

func (s settlement) activeRules(selected []*Analyzer) func(Rule) bool {
	return func(r Rule) bool {
		if !s.opts.includesCapability(r.Capability) || !s.pass.Config.Enabled(r) {
			return false
		}
		return r.Capability == CapMeta || slices.ContainsFunc(selected, func(a *Analyzer) bool {
			return slices.Contains(a.Rules, r.ID)
		})
	}
}

type analyzerResult struct {
	diags  []Diagnostic
	timing AnalyzerTiming
}

func runOneAnalyzer(p *Pass, a *Analyzer) (res analyzerResult) {
	defer func() {
		if rec := recover(); rec != nil {
			res = analyzerResult{timing: AnalyzerTiming{Name: a.Name, Error: fmt.Sprintf("panic: %v", rec)}}
		}
	}()
	started := time.Now()
	diags, err := a.Run(p)
	dur := time.Since(started)
	t := AnalyzerTiming{Name: a.Name, Duration: dur, Millis: float64(dur.Microseconds()) / 1000, Diagnostics: len(diags)}
	if err != nil {
		t.Error = err.Error()
	}
	declared := make(map[string]bool, len(a.Rules))
	for _, id := range a.Rules {
		declared[id] = true
	}
	filtered := diags[:0]
	for _, d := range diags {
		if !declared[d.RuleID] {
			t.Error = strings.TrimSpace(t.Error + fmt.Sprintf(" emitted undeclared rule %s at %s;", d.RuleID, d.Location()))
			continue
		}
		filtered = append(filtered, d)
	}
	return analyzerResult{diags: filtered, timing: t}
}

func runAll(p *Pass, selected []*Analyzer, parallel int) ([]Diagnostic, []AnalyzerTiming) {
	if parallel <= 0 {
		parallel = runtime.GOMAXPROCS(0)
	}
	parallel = max(1, min(parallel, len(selected)))
	results := make([]analyzerResult, len(selected))
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, a := range selected {
		wg.Add(1)
		go func(i int, a *Analyzer) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = runOneAnalyzer(p, a)
		}(i, a)
	}
	wg.Wait()

	var all []Diagnostic
	timings := make([]AnalyzerTiming, 0, len(selected))
	for _, r := range results {
		all = append(all, r.diags...)
		if r.timing.Name != "" {
			timings = append(timings, r.timing)
		}
	}
	sort.Slice(timings, func(i, j int) bool { return timings[i].Duration > timings[j].Duration })
	return all, timings
}
