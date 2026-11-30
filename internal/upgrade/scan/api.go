// Package scan runs the migration registry's matchers against an app.
package scan

import (
	"go/types"

	"github.com/DonaldMurillo/gofastr/internal/upgrade"
)

// ShapeString is the string a shapes regex is matched against for an
// object of type t: packages by name, aliases resolved.
func ShapeString(t types.Type) string { return shapeString(t) }

// Hit is one place a note's Find matched.
type Hit struct {
	File string // root-relative, slash-separated
	Line int    // 1-based
	Col  int    // 1-based; 0 when the matcher has no column (gomod, config)
	Why  string // what matched: a symbol, "import <path>", "class ui-button", ...
	Err  string // the compile error the hit was read from; "" for a typed match
}

// Result is one scan of an app.
type Result struct {
	Hits        map[*upgrade.Note][]Hit // each note's matches, sorted and deduped
	TypeChecked bool                    // every scanned package type-checked
	Broken      []string                // import paths of packages that did not, sorted
	Unexplained []Hit                   // compile errors no note matched; Why is the error
	Unscanned   []string                // files not read or loaded, as "file (reason)", sorted
}
