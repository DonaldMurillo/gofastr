// Package a holds the layoutfunc fixtures: the flagged shapes (route
// state read lexically inside a layout build, outside any RouteArea
// closure) and the allowed/silent shapes.
package a

import (
	"context"
	"net/http"

	app "github.com/DonaldMurillo/gofastr/core-ui/app"
	route "github.com/DonaldMurillo/gofastr/core-ui/route"
)

// flaggedLiteral covers every read arm in a build literal passed
// straight to NewLayout.
var flaggedLiteral = app.NewLayout("shell", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) app.HTML {
	m, _ := app.MatchFromContext(ctx)               // want `layout build reads route state outside a RouteArea`
	_ = m.Param("id")                               // want `layout build reads route state outside a RouteArea`
	_ = m.Path()                                    // want `layout build reads route state outside a RouteArea`
	if r := app.RequestFromContext(ctx); r != nil { // want `layout build reads route state outside a RouteArea`
		_ = r.Method
	}
	if s, ok := route.From(ctx); ok { // want `layout build reads route state outside a RouteArea`
		_ = s.Path
	}
	return l.Primary()
})

// areaClosureIsAllowed is the lint's exemption: reads lexically inside
// a RouteArea closure, nested closures included, travel as fills on
// every navigation.
var areaClosureIsAllowed = app.NewLayout("ok", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) app.HTML {
	inner := func(ctx context.Context, m app.Match) app.HTML {
		m2, _ := app.MatchFromContext(ctx)
		_ = m2.Path()
		_ = m2.Param("x")
		if r := app.RequestFromContext(ctx); r != nil {
			_ = r.URL
		}
		if s, ok := route.From(ctx); ok {
			_ = s.Path
		}
		return ""
	}
	return l.RouteArea("crumbs", inner)
})

// namedBuild passed by identifier: its body is a LayoutFunc body too.
func namedBuild(ctx context.Context, l *app.LayoutTree) app.HTML {
	_, _ = app.MatchFromContext(ctx) // want `layout build reads route state outside a RouteArea`
	return l.Primary()
}

var namedLayout = app.NewLayout("named", app.LayoutSpec{}, namedBuild)

// methodBuild: the selector form of the same resolution.
type shellish struct{}

func (shellish) build(ctx context.Context, l *app.LayoutTree) app.HTML {
	_ = app.RequestFromContext(ctx) // want `layout build reads route state outside a RouteArea`
	return l.Primary()
}

var methodLayout = app.NewLayout("m", app.LayoutSpec{}, shellish{}.build)

// typedVar: the explicit app.LayoutFunc variable form.
var typedBuild app.LayoutFunc = func(ctx context.Context, l *app.LayoutTree) app.HTML {
	_, _ = app.MatchFromContext(ctx) // want `layout build reads route state outside a RouteArea`
	return l.Primary()
}

// typedAssign: assignment whose left side is declared LayoutFunc.
var reassignTarget app.LayoutFunc

func init() {
	reassignTarget = func(ctx context.Context, l *app.LayoutTree) app.HTML {
		_, _ = app.MatchFromContext(ctx) // want `layout build reads route state outside a RouteArea`
		return l.Primary()
	}
}

// converted: the conversion form.
var converted = app.NewLayout("conv", app.LayoutSpec{}, app.LayoutFunc(func(ctx context.Context, l *app.LayoutTree) app.HTML {
	_, _ = app.MatchFromContext(ctx) // want `layout build reads route state outside a RouteArea`
	return l.Primary()
}))

// matchThroughHelper: a Match value that never came from the context —
// the receiver's static type is what the lint keys on.
func matchParam(m app.Match) string { return m.Param("id") } // silent: not lexically inside a build

var matchThroughHelper = app.NewLayout("h", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) app.HTML {
	_ = matchParam(helperMatch()) // the helper itself is silent; its call carries no Match read here
	return l.Primary()
})

func helperMatch() app.Match { return app.Match{} }

// resolver is silent: a resolver (or any non-layout function) reading
// the match is the legitimate case the lint must not touch.
func resolver(ctx context.Context) (string, error) {
	m, ok := app.MatchFromContext(ctx)
	if !ok {
		return "", nil
	}
	return m.Path(), nil
}

// screenLoad is silent: screens and fills are per-request renders;
// only the layout build's chrome is static.
func screenLoad(ctx context.Context, req *http.Request) {
	m, _ := app.MatchFromContext(ctx)
	_ = m.Param("id")
	_ = app.RequestFromContext(ctx)
}

// queryInBuild: the URL query read straight in a kept build is the same
// stale chrome as the request it comes from.
var queryInBuild = app.NewLayout("q", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) app.HTML {
	_ = app.QueryFromContext(ctx).Get("filter") // want `layout build reads route state outside a RouteArea`
	return l.Primary()
})

// A resolver that reads the query, read by a layout build outside a
// RouteArea: the tracker's kept project layer drew its issue list from
// such a value, and Reset to the bare project left the list filtered
// (D-37). The same key read inside a RouteArea closure, and a key whose
// resolver reads only the match, are silent.
type issueList struct{ filter string }

var issuesKey = app.NewKey[issueList]("issues")

var projectKey = app.NewKey[string]("project")

func loadIssues(ctx context.Context) (issueList, error) {
	return issueList{filter: app.QueryFromContext(ctx).Get("filter")}, nil
}

var resolvers = []app.Resolver{
	issuesKey.From(loadIssues),
	projectKey.From(func(ctx context.Context) (string, error) {
		m, _ := app.MatchFromContext(ctx)
		return m.Param("project"), nil
	}),
}

var queryResolverInBuild = app.NewLayout("qr", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) app.HTML {
	_, _ = issuesKey.Get(ctx) // want `layout build reads a resolver that reads the URL query outside a RouteArea`
	_, _ = projectKey.Get(ctx)
	_ = l.RouteArea("issues", func(ctx context.Context, m app.Match) app.HTML {
		_, _ = issuesKey.Get(ctx)
		return ""
	})
	return l.Primary()
})

// ---------- named builds in the other arms (AZ16-04, 2026-11) ----------

// conversionNamed: the conversion of a NAMED build, not a literal. The
// arm resolved literals only, so this flagged body was never walked.
func conversionNamed(ctx context.Context, l *app.LayoutTree) app.HTML {
	m, _ := app.MatchFromContext(ctx) // want `layout build reads route state outside a RouteArea`
	_ = m.Param("id")                 // want `layout build reads route state outside a RouteArea`
	return l.Primary()
}

var convertedNamed = app.NewLayout("conv-named", app.LayoutSpec{}, app.LayoutFunc(conversionNamed))

// typedVarNamed: the explicit app.LayoutFunc variable bound to a named
// build.
func typedVarNamed(ctx context.Context, l *app.LayoutTree) app.HTML {
	m, _ := app.MatchFromContext(ctx) // want `layout build reads route state outside a RouteArea`
	_ = m.Path()                      // want `layout build reads route state outside a RouteArea`
	return l.Primary()
}

var typedBuildNamed app.LayoutFunc = typedVarNamed

// typedAssignNamed: assignment to a LayoutFunc-typed left side.
func typedAssignNamed(ctx context.Context, l *app.LayoutTree) app.HTML {
	m, _ := app.MatchFromContext(ctx) // want `layout build reads route state outside a RouteArea`
	_ = m.Param("slug")               // want `layout build reads route state outside a RouteArea`
	return l.Primary()
}

var reassignTargetNamed app.LayoutFunc

func init() {
	reassignTargetNamed = typedAssignNamed
}

// namedBuildClean is a named build that reads nothing: binding it
// through any arm stays silent.
func namedBuildClean(ctx context.Context, l *app.LayoutTree) app.HTML {
	return l.Primary()
}

var typedClean app.LayoutFunc = namedBuildClean

// A parenthesised area closure is still the area; a route read in
// RouteArea's other arguments runs in the build and is reported.
var parenArea = app.NewLayout("paren", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) app.HTML {
	m, _ := app.MatchFromContext(ctx)                                                    // want `layout build reads route state outside a RouteArea`
	return l.RouteArea(m.Param("id"), (func(ctx context.Context, m app.Match) app.HTML { // want `layout build reads route state outside a RouteArea`
		_, _ = app.MatchFromContext(ctx)
		return ""
	}))
})

// ---------- NewNodeLayout & NodeLayoutFunc coverage ----------

var flaggedNodeLiteral = app.NewNodeLayout("node-bad", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) app.Node {
	m, _ := app.MatchFromContext(ctx) // want `layout build reads route state outside a RouteArea`
	_ = m.Path()                      // want `layout build reads route state outside a RouteArea`
	return l.PrimaryNode()
})

var allowedNodeArea = app.NewNodeLayout("node-ok", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) app.Node {
	return l.RouteAreaNode("crumbs", func(ctx context.Context, m app.Match) app.Node {
		m2, _ := app.MatchFromContext(ctx)
		_ = m2.Path()
		return nil
	})
})

func namedNodeBuild(ctx context.Context, l *app.LayoutTree) app.Node {
	_, _ = app.MatchFromContext(ctx) // want `layout build reads route state outside a RouteArea`
	return l.PrimaryNode()
}

var convertedNodeLayout = app.NewNodeLayout("node-conv", app.LayoutSpec{}, app.NodeLayoutFunc(namedNodeBuild))

var typedNodeBuild app.NodeLayoutFunc = func(ctx context.Context, l *app.LayoutTree) app.Node {
	_ = app.QueryFromContext(ctx).Get("q") // want `layout build reads route state outside a RouteArea`
	return l.PrimaryNode()
}

var reassignNodeTarget app.NodeLayoutFunc

func init() {
	reassignNodeTarget = func(ctx context.Context, l *app.LayoutTree) app.Node {
		_, _ = app.MatchFromContext(ctx) // want `layout build reads route state outside a RouteArea`
		return l.PrimaryNode()
	}
}

func namedAreaCallback(ctx context.Context, m app.Match) app.Node {
	_, _ = app.MatchFromContext(ctx)
	return nil
}

// Package-level mixed ValueSpec: the literal belongs to pkgMixedBad, not pkgMixedArea.
var pkgMixedBad, pkgMixedArea = func(ctx context.Context, l *app.LayoutTree) app.Node {
	_ = app.QueryFromContext(ctx).Get("q") // want `layout build reads route state outside a RouteArea`
	return l.PrimaryNode()
}, namedAreaCallback

var pkgMixedLayout = app.NewNodeLayout("pkg-mixed", app.LayoutSpec{}, pkgMixedBad)

var pkgMixedAreaLayout = app.NewNodeLayout("pkg-mixed-area", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) app.Node {
	_ = l.RouteAreaNode("crumbs", pkgMixedArea)
	return l.PrimaryNode()
})

func localInferredNodeLayout() *app.Layout {
	var localBad = func(ctx context.Context, l *app.LayoutTree) app.Node {
		_ = app.QueryFromContext(ctx).Get("q") // want `layout build reads route state outside a RouteArea`
		var localArea = func(ctx context.Context, m app.Match) app.Node {
			_, _ = app.MatchFromContext(ctx)
			_ = m.Path()
			return nil
		}
		_ = l.RouteAreaNode("crumbs", localArea)
		var label, area = func() string {
			return app.QueryFromContext(ctx).Get("q") // want `layout build reads route state outside a RouteArea`
		}, namedAreaCallback
		_ = label()
		_ = l.RouteAreaNode("mixed", area)
		return l.PrimaryNode()
	}
	return app.NewNodeLayout("local-node", app.LayoutSpec{}, localBad)
}

func shortDeclAliasNodeLayout() *app.Layout {
	build := func(ctx context.Context, l *app.LayoutTree) app.Node {
		_ = app.QueryFromContext(ctx).Get("q") // want `layout build reads route state outside a RouteArea`
		area := func(ctx context.Context, m app.Match) app.Node {
			_, _ = app.MatchFromContext(ctx)
			_ = m.Path()
			return nil
		}
		areaAlias := area
		_ = l.RouteAreaNode("crumbs", areaAlias)
		return l.PrimaryNode()
	}
	alias := build
	return app.NewNodeLayout("short-alias", app.LayoutSpec{}, alias)
}

func postDeclAssignNodeLayout(cond bool) *app.Layout {
	var build func(context.Context, *app.LayoutTree) app.Node
	build = func(ctx context.Context, l *app.LayoutTree) app.Node {
		_ = app.QueryFromContext(ctx).Get("q") // want `layout build reads route state outside a RouteArea`
		var area func(context.Context, app.Match) app.Node
		area = func(ctx context.Context, m app.Match) app.Node {
			_, _ = app.MatchFromContext(ctx)
			_ = m.Path()
			return nil
		}
		_ = l.RouteAreaNode("assigned-area", area)
		return l.PrimaryNode()
	}
	if cond {
		build = func(ctx context.Context, l *app.LayoutTree) app.Node {
			_, _ = app.MatchFromContext(ctx) // want `layout build reads route state outside a RouteArea`
			return l.PrimaryNode()
		}
	}
	return app.NewNodeLayout("post-assign", app.LayoutSpec{}, build)
}

func chromeCallbackReassignedToArea(cond bool) *app.Layout {
	return app.NewNodeLayout("chrome-reassigned", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) app.Node {
		var cb func(context.Context, app.Match) app.Node
		cb = func(ctx context.Context, m app.Match) app.Node {
			_ = app.QueryFromContext(ctx).Get("q") // want `layout build reads route state outside a RouteArea`
			return nil
		}
		_ = cb(ctx, app.Match{})
		cb = func(ctx context.Context, m app.Match) app.Node {
			_, _ = app.MatchFromContext(ctx)
			return nil
		}
		_ = l.RouteAreaNode("crumbs", cb)

		condCb := func(ctx context.Context, m app.Match) app.Node {
			_ = app.QueryFromContext(ctx).Get("q") // want `layout build reads route state outside a RouteArea`
			return nil
		}
		_ = condCb(ctx, app.Match{})
		if cond {
			condCb = func(ctx context.Context, m app.Match) app.Node {
				_, _ = app.MatchFromContext(ctx)
				return nil
			}
		}
		_ = l.RouteAreaNode("cond-crumbs", condCb)
		return l.PrimaryNode()
	})
}

// Forward-declared layout method: used before its method declaration appears in source.
type forwardShell struct{}

var forwardMethodLayout = app.NewNodeLayout("fwd-method", app.LayoutSpec{}, forwardShell{}.build)

func (forwardShell) build(ctx context.Context, l *app.LayoutTree) app.Node {
	_ = app.RequestFromContext(ctx) // want `layout build reads route state outside a RouteArea`
	return l.PrimaryNode()
}

// Reassigned alias branches: backtracking cycle detection must still reach the later unsafe definition of a.
func reassignedAliasBranches(cond bool) *app.Layout {
	a := func(_ context.Context, l *app.LayoutTree) app.Node { return l.PrimaryNode() }
	chosen := a
	a = func(ctx context.Context, l *app.LayoutTree) app.Node {
		_ = app.QueryFromContext(ctx).Get("q") // want `layout build reads route state outside a RouteArea`
		return l.PrimaryNode()
	}
	if cond {
		chosen = a
	}
	return app.NewNodeLayout("reassigned-alias", app.LayoutSpec{}, chosen)
}

// Shared RouteArea callback invoked from a second RouteArea closure stays exempt (no false positive).
func sharedAreaCallbackReuse() *app.Layout {
	return app.NewNodeLayout("shared-area-reuse", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) app.Node {
		shared := func(ctx context.Context, m app.Match) app.Node {
			_, _ = app.MatchFromContext(ctx)
			_ = m.Path()
			return nil
		}
		_ = l.RouteAreaNode("a", shared)
		_ = l.RouteAreaNode("b", func(ctx context.Context, m app.Match) app.Node {
			return shared(ctx, m)
		})
		return l.PrimaryNode()
	})
}

// Captured local variable assigned after closure definition before closure invocation.
func capturedLocalBuild() *app.Layout {
	var build func(context.Context, *app.LayoutTree) app.Node
	makeLayout := func() *app.Layout {
		return app.NewNodeLayout("captured-local", app.LayoutSpec{}, build)
	}
	build = func(ctx context.Context, l *app.LayoutTree) app.Node {
		_ = app.QueryFromContext(ctx).Get("q") // want `layout build reads route state outside a RouteArea`
		return l.PrimaryNode()
	}
	return makeLayout()
}

// Captured write inside a closure invoked after a later outer-function assignment must not be pruned.
func closureMutatesLocalBuild() *app.Layout {
	var build func(context.Context, *app.LayoutTree) app.Node
	install := func() {
		build = func(ctx context.Context, l *app.LayoutTree) app.Node {
			_ = app.QueryFromContext(ctx).Get("q") // want `layout build reads route state outside a RouteArea`
			return l.PrimaryNode()
		}
	}
	build = func(_ context.Context, l *app.LayoutTree) app.Node { return l.PrimaryNode() }
	install()
	return app.NewNodeLayout("closure-mutates", app.LayoutSpec{}, build)
}

// Restoring a previously saved callback via an alias must still resolve the earlier definition.
func restoredSavedBuild() *app.Layout {
	build := func(ctx context.Context, l *app.LayoutTree) app.Node {
		_ = app.QueryFromContext(ctx).Get("q") // want `layout build reads route state outside a RouteArea`
		return l.PrimaryNode()
	}
	saved := build
	build = func(_ context.Context, l *app.LayoutTree) app.Node { return l.PrimaryNode() }
	build = saved
	return app.NewNodeLayout("restored-saved", app.LayoutSpec{}, build)
}

// An unsafe definition unconditionally overwritten before closure creation stays silent.
func capturedOverwrittenBeforeClosure() *app.Layout {
	build := func(ctx context.Context, l *app.LayoutTree) app.Node {
		_ = app.QueryFromContext(ctx).Get("q")
		return l.PrimaryNode()
	}
	build = func(_ context.Context, l *app.LayoutTree) app.Node { return l.PrimaryNode() }
	makeLayout := func() *app.Layout {
		return app.NewNodeLayout("captured-overwritten", app.LayoutSpec{}, build)
	}
	return makeLayout()
}

// Simultaneous assignment evaluates every RHS against the state preceding the statement.
func simultaneousAssignBuild() *app.Layout {
	build := func(ctx context.Context, l *app.LayoutTree) app.Node {
		_ = app.QueryFromContext(ctx).Get("q") // want `layout build reads route state outside a RouteArea`
		return l.PrimaryNode()
	}
	clean := func(_ context.Context, l *app.LayoutTree) app.Node { return l.PrimaryNode() }
	var lay *app.Layout
	build, lay = clean, app.NewNodeLayout("simul-build", app.LayoutSpec{}, build)
	_ = build
	return lay
}

// Simultaneous assignment passing an area callback into RouteAreaNode still sees the pre-assignment callback.
func simultaneousAssignRouteArea() *app.Layout {
	return app.NewNodeLayout("simul-area", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) app.Node {
		area := func(ctx context.Context, m app.Match) app.Node {
			_, _ = app.MatchFromContext(ctx)
			_ = m.Path()
			return nil
		}
		cleanArea := func(_ context.Context, _ app.Match) app.Node { return nil }
		var n app.Node
		area, n = cleanArea, l.RouteAreaNode("bar", area)
		_ = area
		_ = n
		return l.PrimaryNode()
	})
}
