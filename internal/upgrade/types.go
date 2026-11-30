// Package upgrade holds the migration registry `gofastr upgrade` reads:
// per release, the notes an app crossing it needs, each with a Find
// naming the code the change affects.
package upgrade

import "regexp"

// ModulePath is what the registry's "gofastr/" shorthand expands to.
const ModulePath = "github.com/DonaldMurillo/gofastr"

// Registry is the parsed migration registry.
type Registry struct {
	// Through is the release the registry is complete up to.
	Through  string
	Releases []Release
	// MarkerSinks are where a kept `ui-*` name is an identifier, not a
	// class.
	MarkerSinks MarkerSinks
}

// Release groups the notes for one tagged release.
type Release struct {
	Version string // vX.Y.Z
	Title   string
	Notes   []*Note
}

// Note is one migration-relevant change.
type Note struct {
	Change   string // one-line summary
	Breaking bool
	Guidance string // one-line, actionable
	// Find says which code the change affects; the zero Find matches
	// nothing.
	Find Find
	// Nodetect is why the note has no Find.
	Nodetect string
	// Review is true when a hit may still be right and needs a look,
	// false when every hit must be edited.
	Review bool
	// Version, File and Line say where the note was read.
	Version string
	File    string
	Line    int
}

// Find is the set of matchers for one note; its hits are the union of
// every matcher's hits.
type Find struct {
	Uses    []Symbol     // a reference in the app's Go code to one of these
	Shapes  []ShapeMatch // a use of a symbol whose type matches a regex
	Imports []string     // an import of one of these paths; "/..." takes the subtree
	Fields  []FieldMatch // a struct field written in a literal or assigned
	Strings StringMatch  // Go constant string values
	CSS     CSSMatch     // tokens in .css files
	Config  []ConfigMatch
	GoMod   *GoModMatch
	Text    []TextMatch // a regex per line, for files no other matcher reads
}

// Empty reports whether f has no matcher at all.
func (f Find) Empty() bool {
	return len(f.Uses) == 0 && len(f.Shapes) == 0 && len(f.Imports) == 0 &&
		len(f.Fields) == 0 && f.Strings.Empty() && f.CSS.Empty() &&
		len(f.Config) == 0 && f.GoMod == nil && len(f.Text) == 0
}

// Symbol names a Go object: a package-level Name, or a Member (method
// or field) of the named type Name. Pkg is the full import path.
type Symbol struct {
	Pkg    string
	Name   string
	Member string // "" for a package-level object
}

// ShapeMatch matches a use of Symbol whose type, spelled the way
// scan.ShapeString spells it ("func(name string) *app.Layout"), matches
// Type.
type ShapeMatch struct {
	Symbol Symbol
	Type   *regexp.Regexp
}

// String is the registry spelling with the full import path:
// "pkg.Name" or "pkg.Name.Member".
func (s Symbol) String() string {
	if s.Member == "" {
		return s.Pkg + "." + s.Name
	}
	return s.Pkg + "." + s.Name + "." + s.Member
}

// FieldMatch matches a struct field. With Key, the field's map holds
// that constant key; with Value, the field is a constant string
// matching it; with Refused, a constant string that urlsafe policy
// refuses; with none, any explicit use of the field. At most one is
// set.
type FieldMatch struct {
	Field   Symbol // Name is the struct type, Member the field
	Key     string
	Value   *regexp.Regexp
	Refused string
}

// Conditioned reports whether the match carries a key, value or
// refused condition, rather than matching any use of the field.
func (m FieldMatch) Conditioned() bool {
	return m.Key != "" || m.Value != nil || m.Refused != ""
}

// StringMatch matches Go constant string values.
type StringMatch struct {
	Classes    []string       // a class token, BEM forms included
	Attrs      []string       // an HTML attribute name; one ending in "-" is a prefix
	Properties []string       // a CSS custom property name (--x)
	Match      *regexp.Regexp // a regex over the whole value
}

// Empty reports whether m has no matcher.
func (m StringMatch) Empty() bool {
	return len(m.Classes) == 0 && len(m.Attrs) == 0 && len(m.Properties) == 0 && m.Match == nil
}

// CSSMatch matches tokens in .css files.
type CSSMatch struct {
	Classes      []string // a .name class selector, BEM forms included
	Properties   []string // a --x custom property, declared or read via var()
	Selectors    []string // a compound selector (".a > .b") in a rule prelude
	Declarations []CSSDeclaration
}

// CSSDeclaration matches a declaration of one of Properties whose value
// matches Value, in the stylesheets Glob matches when it is set.
type CSSDeclaration struct {
	Properties []string
	Value      *regexp.Regexp
	Glob       string
}

// Empty reports whether m has no matcher.
func (m CSSMatch) Empty() bool {
	return len(m.Classes) == 0 && len(m.Properties) == 0 && len(m.Selectors) == 0 && len(m.Declarations) == 0
}

// ConfigMatch matches gofastr.yml. Key is a dotted path, "*" for any
// one key or item. With Value the scalar there must match it, with
// Refused that urlsafe policy must refuse it, and with neither the key
// existing is a hit.
type ConfigMatch struct {
	Key     string
	Value   *regexp.Regexp
	Refused string
}

// GoModMatch matches go.mod's go directive.
type GoModMatch struct {
	GoBelow string // a go directive older than this ("1.27") is a hit
}

// TextMatch is a per-line regex over the files whose root-relative
// slash path matches Glob.
type TextMatch struct {
	Glob  string
	Match *regexp.Regexp
}

// MarkerSinks lists where a kept `ui-*` name is an identifier.
type MarkerSinks struct {
	Calls    []ParamSink // a call argument (0-based Arg) of Func
	Fields   []Symbol    // a struct field (Name the type, Member the field)
	AttrKeys []string    // a map-literal value under one of these keys
}

// ParamSink is one call argument position.
type ParamSink struct {
	Func Symbol // a function, or a method (Name the type, Member the method)
	Arg  int
}
