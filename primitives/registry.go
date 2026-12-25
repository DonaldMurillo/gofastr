// Package primitives reads a project's north stars, rules and decisions.
// The Go API and gofastr primitives use the same parser and checks.
package primitives

import (
	"io/fs"

	registry "github.com/DonaldMurillo/gofastr/internal/primitives"
)

// ErrNoRegistry means no module in this checkout has a registry above the caller.
var ErrNoRegistry = registry.ErrNoRegistry

// FindRoot finds the nearest registry and go.mod pair in this checkout.
func FindRoot() (string, error) { return registry.FindRoot() }

// EnforcerKinds names the checks a registry can declare under enforced_by.
func EnforcerKinds() []string { return registry.EnforcerKinds() }

// ParseCheckSpec parses one canonical `check:` expression into a CheckSpec.
func ParseCheckSpec(raw string) (CheckSpec, error) { return registry.ParseCheckSpec(raw) }

// EvaluateCheck runs a parsed CheckSpec against files in fsys.
func EvaluateCheck(fsys fs.FS, spec CheckSpec, defaultScope []string) []string {
	return registry.EvaluateCheck(fsys, spec, defaultScope)
}

// EvaluateCheckWithLanguages runs a parsed CheckSpec against files in fsys using
// custom language adapters for polyglot checks.
func EvaluateCheckWithLanguages(fsys fs.FS, spec CheckSpec, defaultScope []string, langs []LanguageAdapter) []string {
	return registry.EvaluateCheckWithLanguages(fsys, spec, defaultScope, langs)
}

// BuildSymbolIndex indexes files, declarations, and tests in fsys using the
// default language adapters.
func BuildSymbolIndex(fsys fs.FS) *SymbolIndex { return registry.BuildSymbolIndex(fsys) }

// BuildSymbolIndexWithLanguages indexes files, declarations, and tests in fsys
// using the supplied language adapters.
func BuildSymbolIndexWithLanguages(fsys fs.FS, langs []LanguageAdapter) *SymbolIndex {
	return registry.BuildSymbolIndexWithLanguages(fsys, langs)
}

// DefaultLanguages returns the built-in language adapters (Go, JS/TS, Python, Rust).
func DefaultLanguages() []LanguageAdapter { return registry.DefaultLanguages() }

// GoAdapter returns the built-in Go LanguageAdapter.
func GoAdapter() LanguageAdapter { return registry.GoAdapter() }

// JSAdapter returns the built-in JavaScript/TypeScript LanguageAdapter.
func JSAdapter() LanguageAdapter { return registry.JSAdapter() }

// PythonAdapter returns the built-in Python LanguageAdapter.
func PythonAdapter() LanguageAdapter { return registry.PythonAdapter() }

// RustAdapter returns the built-in Rust LanguageAdapter.
func RustAdapter() LanguageAdapter { return registry.RustAdapter() }

// Load opens the registry in root/primitives. Check both the returned parse
// findings and reg.Lint() or reg.LintStrict(). On success defer reg.Close().
func Load(root string) (*Registry, []Finding, error) {
	return registry.Load(root)
}

// LoadWithOptions opens the registry in root/primitives with custom options
// and language adapters.
func LoadWithOptions(root string, opts Options) (*Registry, []Finding, error) {
	return registry.LoadWithOptions(root, opts)
}

type (
	Registry            = registry.Registry
	Options             = registry.Options
	ConceptRule         = registry.ConceptRule
	PathAlias           = registry.PathAlias
	LanguageAdapter     = registry.LanguageAdapter
	FuncSpan            = registry.FuncSpan
	IndexedSymbol       = registry.IndexedSymbol
	Finding             = registry.Finding
	NorthStar           = registry.NorthStar
	Primitive           = registry.Primitive
	Ref                 = registry.Ref
	Decision            = registry.Decision
	Rejected            = registry.Rejected
	Invariant           = registry.Invariant
	Enforcer            = registry.Enforcer
	ImportRule          = registry.ImportRule
	Obligation          = registry.Obligation
	ObligationViolation = registry.ObligationViolation
	ManualGateNotice    = registry.ManualGateNotice
	Twin                = registry.Twin
	Site                = registry.Site
	Applied             = registry.Applied
	Check               = registry.Check
	MatchedSite         = registry.MatchedSite
	CheckSpec           = registry.CheckSpec
	AboutResult         = registry.AboutResult
	AboutNorthStar      = registry.AboutNorthStar
	AboutPrimitive      = registry.AboutPrimitive
	AboutDecision       = registry.AboutDecision
	AssuranceReport     = registry.AssuranceReport
	IntentGraph         = registry.IntentGraph
	GraphNode           = registry.GraphNode
	GraphEdge           = registry.GraphEdge
	NodeKind            = registry.NodeKind
	NodeStatus          = registry.NodeStatus
	EdgeKind            = registry.EdgeKind
	EnvelopeTraits      = registry.EnvelopeTraits
	SymbolIndex         = registry.SymbolIndex
	WorkPlan            = registry.WorkPlan
	WorkConflict        = registry.WorkConflict
	DecisionHint        = registry.DecisionHint
	SiblingHint         = registry.SiblingHint
	SplitNudge          = registry.SplitNudge
	PlanQuestion        = registry.PlanQuestion
	CompiledRule        = registry.CompiledRule
)

const (
	Dir                           = registry.Dir
	ConfigFile                    = registry.ConfigFile
	NeutralConfigFile             = registry.NeutralConfigFile
	PrimitiveFile                 = registry.PrimitiveFile
	NorthStarsDir                 = registry.NorthStarsDir
	ImportsTestFile               = registry.ImportsTestFile
	StatusAccepted                = registry.StatusAccepted
	StatusSuperseded              = registry.StatusSuperseded
	TwinApart                     = registry.TwinApart
	KindTest                      = registry.KindTest
	KindProperty                  = registry.KindProperty
	KindExhaustive                = registry.KindExhaustive
	KindModel                     = registry.KindModel
	KindAnalyzer                  = registry.KindAnalyzer
	KindContract                  = registry.KindContract
	KindCheck                     = registry.KindCheck
	KindMaxMarkdownFiles          = registry.KindMaxMarkdownFiles
	KindMaxGoCommentPercent       = registry.KindMaxGoCommentPercent
	KindMaxAgentsLines            = registry.KindMaxAgentsLines
	KindMaxGoCommentLines         = registry.KindMaxGoCommentLines
	KindMaxGoInternalCommentLines = registry.KindMaxGoInternalCommentLines
	KindMaxGoDocCommentLines      = registry.KindMaxGoDocCommentLines
	TierJudged                    = registry.TierJudged
	TierExample                   = registry.TierExample
	TierProperty                  = registry.TierProperty
	TierFormal                    = registry.TierFormal
	ObligExtraTests               = registry.ObligExtraTests
	ObligCoChange                 = registry.ObligCoChange
	ObligRunGen                   = registry.ObligRunGen
	ObligManualGate               = registry.ObligManualGate
	TriggerAnyCode                = registry.TriggerAnyCode
	TriggerExportedAPI            = registry.TriggerExportedAPI
	TriggerStructField            = registry.TriggerStructField
	SurfaceVisualBrowser          = registry.SurfaceVisualBrowser
	SurfaceCrossOS                = registry.SurfaceCrossOS
	SurfaceHardware               = registry.SurfaceHardware
	GraphVersion                  = registry.GraphVersion
	NodeTask                      = registry.NodeTask
	NodePath                      = registry.NodePath
	NodeSymbol                    = registry.NodeSymbol
	NodePrimitive                 = registry.NodePrimitive
	NodeNorthStar                 = registry.NodeNorthStar
	NodeRule                      = registry.NodeRule
	NodeDecision                  = registry.NodeDecision
	NodeObligation                = registry.NodeObligation
	NodeTwin                      = registry.NodeTwin
	NodeConflict                  = registry.NodeConflict
	NodeGap                       = registry.NodeGap
	StatusSettled                 = registry.StatusSettled
	StatusBlocked                 = registry.StatusBlocked
	StatusGuarded                 = registry.StatusGuarded
	StatusNeedsInfo               = registry.StatusNeedsInfo
	StatusAmbiguous               = registry.StatusAmbiguous
	StatusSubjective              = registry.StatusSubjective
	EdgeContains                  = registry.EdgeContains
	EdgeOwns                      = registry.EdgeOwns
	EdgeAppliesTo                 = registry.EdgeAppliesTo
	EdgeDecidedBy                 = registry.EdgeDecidedBy
	EdgeBlocks                    = registry.EdgeBlocks
	EdgeGuards                    = registry.EdgeGuards
	EdgeFlowsTo                   = registry.EdgeFlowsTo
	EdgeSiblingSymbol             = registry.EdgeSiblingSymbol
	EdgeParityWith                = registry.EdgeParityWith
)
