// Package primitives reads a project's north stars, rules and decisions.
// The Go API and gofastr primitives use the same parser and checks.
package primitives

import registry "github.com/DonaldMurillo/gofastr/internal/primitives"

// ErrNoRegistry means no module in this checkout has a registry above the caller.
var ErrNoRegistry = registry.ErrNoRegistry

// FindRoot finds the nearest registry and go.mod pair in this checkout.
func FindRoot() (string, error) { return registry.FindRoot() }

// EnforcerKinds names the checks a registry can declare under enforced_by.
func EnforcerKinds() []string { return registry.EnforcerKinds() }

// Load opens the registry in root/primitives. Check both the returned parse
// findings and reg.Lint() or reg.LintStrict(). On success defer reg.Close().
func Load(root string) (*Registry, []Finding, error) {
	return registry.Load(root)
}

type (
	Registry        = registry.Registry
	Finding         = registry.Finding
	NorthStar       = registry.NorthStar
	Primitive       = registry.Primitive
	Ref             = registry.Ref
	Decision        = registry.Decision
	Rejected        = registry.Rejected
	Invariant       = registry.Invariant
	Enforcer        = registry.Enforcer
	ImportRule      = registry.ImportRule
	Twin            = registry.Twin
	Site            = registry.Site
	Applied         = registry.Applied
	Check           = registry.Check
	AboutResult     = registry.AboutResult
	AboutNorthStar  = registry.AboutNorthStar
	AboutPrimitive  = registry.AboutPrimitive
	AboutDecision   = registry.AboutDecision
	AssuranceReport = registry.AssuranceReport
)

const (
	Dir                           = registry.Dir
	ConfigFile                    = registry.ConfigFile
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
)
