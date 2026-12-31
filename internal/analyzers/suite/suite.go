// Package suite is the set of go/analysis analyzers GoFastr runs under go
// vet -vettool: the repo's own type-aware analyzers, each wrapped in
// allow.Guard, then stock x/tools passes. cmd/vettool runs it over this
// repo through make analyze, the pre-push hook and CI; the gofastr CLI
// carries the same set so gofastr verify runs it over an app.
package suite

import (
	"slices"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/atomicalign"
	"golang.org/x/tools/go/analysis/passes/deepequalerrors"
	"golang.org/x/tools/go/analysis/passes/hostport"
	"golang.org/x/tools/go/analysis/passes/nilness"
	"golang.org/x/tools/go/analysis/passes/reflectvaluecompare"
	"golang.org/x/tools/go/analysis/passes/scannererr"
	"golang.org/x/tools/go/analysis/passes/sortslice"
	"golang.org/x/tools/go/analysis/passes/sqlrowserr"
	"golang.org/x/tools/go/analysis/passes/unusedwrite"
	"golang.org/x/tools/go/analysis/passes/waitgroup"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/allow"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/asciifold"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/callbackunderlock"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/compositekey"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/controlbytes"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/credfetch"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/discardeddecode"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/discardederr"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/discardmutator"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/divlimit"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/embedskip"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/emitident"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/errleak"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/fieldtypeswitch"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/fixedtmp"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/floatnum"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/fmtformat"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/hygiene"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/intwrap"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/keytrim"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/laxcoerce"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/laxenvelope"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/layoutfunc"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/mapwriter"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/negdur"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/nonfinite"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/nostore"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/nowaitdelay"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/quoteident"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/rawtext"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/recovercallback"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/recoverlog"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/reflectset"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/reqparamlimit"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/resolvedial"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/retainwrite"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/rootread"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/rootwrite"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/secretcompare"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/settlectx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/setupexit"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/tightenshared"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/timestampid"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/unboundedbody"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/unboundedresp"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/unseated"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/worldreadable"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/wrapwriter"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/bareduration"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/deferreset"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/doublewrite"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/iounderlock"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/listheader"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/optzero"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/poisonedconn"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/recoverwrite"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/statusrange"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/authpresence"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/fanoutreq"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/multipartparse"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/ratelimitkey"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/rsakeysize"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/appguard"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/combinedparse"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/growmap"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/guardbypass"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/hookedread"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/nilmapwrite"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/nullarray"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/readscopebuilder"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/sanitizefix"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/siblingresult"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/silentskip"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/textbind"
)

var repoAnalyzers = []*analysis.Analyzer{
	allow.Guard(mapwriter.Analyzer),
	allow.Guard(unboundedbody.Analyzer),
	allow.Guard(errleak.Analyzer),
	allow.Guard(fieldtypeswitch.Analyzer),

	allow.Guard(controlbytes.Analyzer),
	allow.Guard(callbackunderlock.Analyzer),
	allow.Guard(recovercallback.Analyzer),
	allow.Guard(laxcoerce.Analyzer),
	allow.Guard(rootwrite.Analyzer),
	allow.Guard(divlimit.Analyzer),
	allow.Guard(intwrap.Analyzer),
	allow.Guard(reflectset.Analyzer),
	allow.Guard(discardederr.Analyzer),
	allow.Guard(compositekey.Analyzer),
	allow.Guard(emitident.Analyzer),
	allow.Guard(asciifold.Analyzer),
	allow.Guard(worldreadable.Analyzer),
	allow.Guard(fixedtmp.Analyzer),
	allow.Guard(secretcompare.Analyzer),
	allow.Guard(timestampid.Analyzer),
	allow.Guard(discardeddecode.Analyzer),
	allow.Guard(rootread.Analyzer),
	allow.Guard(negdur.Analyzer),
	allow.Guard(credfetch.Analyzer),

	allow.Guard(laxenvelope.Analyzer),
	allow.Guard(nonfinite.Analyzer),

	allow.Guard(layoutfunc.Analyzer),

	allow.Guard(recoverlog.Analyzer),
	allow.Guard(nowaitdelay.Analyzer),
	allow.Guard(setupexit.Analyzer),
	allow.Guard(unboundedresp.Analyzer),
	allow.Guard(nostore.Analyzer),
	allow.Guard(unseated.Analyzer),

	allow.Guard(rawtext.Analyzer),

	allow.Guard(embedskip.Analyzer),
	allow.Guard(floatnum.Analyzer),
	allow.Guard(fmtformat.Analyzer),
	allow.Guard(quoteident.Analyzer),

	allow.Guard(keytrim.Analyzer),
	allow.Guard(resolvedial.Analyzer),
	allow.Guard(retainwrite.Analyzer),
	allow.Guard(settlectx.Analyzer),
	allow.Guard(tightenshared.Analyzer),
	allow.Guard(wrapwriter.Analyzer),
	allow.Guard(unseated.RecheckAnalyzer),
	allow.Guard(unseated.WriteDeadlineAnalyzer),

	allow.Guard(bareduration.Analyzer),
	allow.Guard(optzero.Analyzer),
	allow.Guard(iounderlock.Analyzer),
	allow.Guard(poisonedconn.Analyzer),
	allow.Guard(deferreset.Analyzer),
	allow.Guard(recoverwrite.Analyzer),
	allow.Guard(statusrange.Analyzer),
	allow.Guard(doublewrite.Analyzer),
	allow.Guard(listheader.Analyzer),
	allow.Guard(hookedread.Analyzer),

	allow.Guard(authpresence.Analyzer),
	allow.Guard(fanoutreq.Analyzer),
	allow.Guard(multipartparse.Analyzer),
	allow.Guard(ratelimitkey.Analyzer),
	allow.Guard(rsakeysize.Analyzer),

	allow.Guard(siblingresult.Analyzer),
	allow.Guard(silentskip.Analyzer),
	allow.Guard(growmap.Analyzer),
	allow.Guard(nullarray.Analyzer),
	allow.Guard(textbind.Analyzer),
	allow.Guard(sanitizefix.Analyzer),

	allow.Guard(combinedparse.Analyzer),
	allow.Guard(guardbypass.Analyzer),
	allow.Guard(nilmapwrite.Analyzer),

	allow.Guard(hygiene.EmptyErrBranchAnalyzer),
	allow.Guard(hygiene.ClientTimeoutAnalyzer),
	allow.Guard(reqparamlimit.Analyzer),
	allow.Guard(discardmutator.Analyzer),
	allow.Guard(readscopebuilder.Analyzer),
	allow.Guard(appguard.TxMultiWriteAnalyzer),
	allow.Guard(appguard.AtomicWriteAnalyzer),
	allow.Guard(appguard.WireOmitEmptyAnalyzer),
	allow.Guard(appguard.WallClockDateAnalyzer),
	allow.Guard(appguard.GlobalStateAnalyzer),

	// Held back: fixture-tested and not registered, for the reason after
	// each name.
	//
	//   testgap — 40 findings; a test-quality heuristic, not an invariant.
}

// Analyzers returns every registered analyzer: the repo's own, each
// behind allow.Guard, then the stock passes.
func Analyzers() []*analysis.Analyzer {
	return append(slices.Clone(repoAnalyzers),
		atomicalign.Analyzer,
		deepequalerrors.Analyzer,
		hostport.Analyzer,
		nilness.Analyzer,
		reflectvaluecompare.Analyzer,
		scannererr.Analyzer,
		sortslice.Analyzer,
		sqlrowserr.Analyzer,
		unusedwrite.Analyzer,
		waitgroup.Analyzer,
	)
}
