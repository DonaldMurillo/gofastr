package embedcheck

import (
	"fmt"
	"go/token"
	"io"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// Verdict writes every note to w, then each finding and why the run
// fails, all scrubbed for a terminal, and reports whether the run passes:
// it fails on a finding, or on a blocking note unless allowUnverified.
func Verdict(w io.Writer, findings []Finding, notes []Unresolved, fset *token.FileSet, allowUnverified bool) bool {
	put := func(format string, args ...any) {
		_, _ = io.WriteString(w, textsafe.ScrubTerminal(fmt.Sprintf(format, args...)))
	}
	blocking := 0
	for _, u := range notes {
		put("check-embed: %s: %s\n", fset.Position(u.Pos), u.Format())
		if u.Blocking {
			blocking++
		}
	}
	if blocking > 0 && allowUnverified {
		blocking = 0
	}
	if len(findings) > 0 {
		put("check-embed: %d embed surface(s) register a server action:\n\n", len(findings))
		for _, f := range findings {
			put("%s: %s\n\n", fset.Position(f.Pos), f.Format())
		}
		put("Fix: use an island RPC, a form POST, or polling: all three work in a frame. " +
			"(G.serverAction posts to the app-global action registry, which has no relationship to any surface.)\n")
	}
	if blocking > 0 {
		put("check-embed: %d embed surface path(s) could not be verified; see the notes above.\n"+
			"Hold the child in a field rather than building it in Render, or move its type into the surface's package. "+
			"If the surface genuinely cannot be analysed and you have verified it by hand, gofastr build takes --allow-unverified-embeds.\n\n",
			blocking)
	}
	return len(findings) == 0 && blocking == 0
}
