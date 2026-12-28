// Package iounderlock reports database or network I/O made while a sync.Mutex
// or RWMutex is held: network I/O under any held mutex, database I/O only
// under a mutex whose owner's throttle or TTL timestamp was read since it was
// taken. Claim the slot under the lock and do the I/O outside it, or gate the
// I/O with a one-slot channel; deliberate serialization carries
// //gofastr:allow(iounderlock) <why>.
package iounderlock

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

var Analyzer = &analysis.Analyzer{
	Name:      "iounderlock",
	Doc:       "report database/network I/O made while a sync mutex is held",
	Run:       run,
	FactTypes: []analysis.Fact{(*doesIO)(nil)},
}

type doesIO struct {
	Via string
	Net bool
}

func (*doesIO) AFact() {}

func (f *doesIO) String() string { return fmt.Sprintf("doesIO(%s, net=%t)", f.Via, f.Net) }

type ioKind struct {
	Via string
	Net bool
}

func run(pass *analysis.Pass) (any, error) {
	var fns []*ast.FuncDecl
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				fns = append(fns, fn)
			}
		}
	}
	a := &analyzer{pass: pass, io: map[*types.Func]ioKind{}}
	a.collect(fns)
	for _, obj := range slices.SortedFunc(maps.Keys(a.io), func(x, y *types.Func) int { return int(x.Pos() - y.Pos()) }) {
		k := a.io[obj]
		pass.ExportObjectFact(obj, &doesIO{Via: k.Via, Net: k.Net})
	}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, fn := range astx.AllFuncs(f) {
			a.checkBody(astx.BodyOf(fn))
		}
	}
	return nil, nil
}

type analyzer struct {
	pass *analysis.Pass
	io   map[*types.Func]ioKind
}

func (a *analyzer) linearCalls(body *ast.BlockStmt, visit func(*ast.CallExpr)) {
	runsHere := map[*ast.FuncLit]bool{}
	collectLiterals(a.pass, body, runsHere)
	var walk func(n ast.Node) bool
	walk = func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return runsHere[n]
		case *ast.GoStmt:
			for _, arg := range n.Call.Args {
				ast.Inspect(arg, walk)
			}
			return false
		case *ast.DeferStmt:
			for _, arg := range n.Call.Args {
				ast.Inspect(arg, walk)
			}
			return false
		case *ast.CallExpr:
			visit(n)
		}
		return true
	}
	ast.Inspect(body, walk)
}

func collectLiterals(pass *analysis.Pass, body *ast.BlockStmt, runsHere map[*ast.FuncLit]bool) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.GoStmt, *ast.DeferStmt:
			return false
		case *ast.CallExpr:
			if lit, ok := ast.Unparen(n.Fun).(*ast.FuncLit); ok {
				runsHere[lit] = true
			}
			if !runsItLater(pass, n) {
				for _, arg := range n.Args {
					if lit, ok := ast.Unparen(arg).(*ast.FuncLit); ok {
						runsHere[lit] = true
					}
				}
			}
		}
		return true
	})
}

func runsItLater(pass *analysis.Pass, call *ast.CallExpr) bool {
	switch ob := typeutil.Callee(pass.TypesInfo, call).(type) {
	case *types.Builtin:
		return ob.Name() == "append"
	case *types.Func:
		if ob.Pkg() == nil {
			return false
		}
		switch ob.Pkg().Path() {
		case "time", "context":
			return ob.Name() == "AfterFunc"
		case "sync":
			return (ob.Name() == "Do" && recvName(ob) == "Once") ||
				(ob.Name() == "Go" && recvName(ob) == "WaitGroup")
		case "golang.org/x/sync/errgroup":
			return ob.Name() == "Go" && recvName(ob) == "Group"
		case "net/http":
			return (ob.Name() == "Handle" || ob.Name() == "HandleFunc") &&
				(recvName(ob) == "ServeMux" || recvName(ob) == "")
		}
	}
	return false
}

func (a *analyzer) collect(fns []*ast.FuncDecl) {
	for changed := true; changed; {
		changed = false
		for _, fn := range fns {
			obj, ok := a.pass.TypesInfo.Defs[fn.Name].(*types.Func)
			if !ok {
				continue
			}
			if _, done := a.io[obj]; done {
				continue
			}
			var k ioKind
			a.linearCalls(fn.Body, func(call *ast.CallExpr) {
				if c := a.ioOf(call); c.Via != "" && (k.Via == "" || c.Net && !k.Net) {
					k = c
				}
			})
			if k.Via != "" {
				a.io[obj] = k
				changed = true
			}
		}
	}
}

func (a *analyzer) ioOf(call *ast.CallExpr) ioKind {
	fn, ok := typeutil.Callee(a.pass.TypesInfo, call).(*types.Func)
	if !ok || fn.Pkg() == nil {
		return ioKind{}
	}
	if d := directIO(fn); d.Via != "" {
		return d
	}
	fn = fn.Origin()
	if k, ok := a.io[fn]; ok {
		return ioKind{Via: fn.Name() + " → " + k.Via, Net: k.Net}
	}
	if fn.Pkg() == a.pass.Pkg {
		return ioKind{}
	}
	var f doesIO
	if a.pass.ImportObjectFact(fn, &f) {
		return ioKind{Via: fn.Pkg().Name() + "." + fn.Name() + " → " + f.Via, Net: f.Net}
	}
	return ioKind{}
}

var sqlMethods = map[string]bool{
	"Exec": true, "ExecContext": true, "Query": true, "QueryContext": true,
	"QueryRow": true, "QueryRowContext": true, "Begin": true, "BeginTx": true,
	"Prepare": true, "PrepareContext": true, "Ping": true, "PingContext": true,
}

var sqlRecv = map[string]bool{"DB": true, "Conn": true, "Tx": true, "Stmt": true}

var clientSend = map[string]bool{"Do": true, "Get": true, "Post": true, "Head": true, "PostForm": true}

func directIO(fn *types.Func) ioKind {
	path := fn.Pkg().Path()
	recv := recvName(fn)
	switch {
	case path == "database/sql" && sqlRecv[recv] && sqlMethods[fn.Name()]:
		return ioKind{Via: fmt.Sprintf("(*sql.%s).%s", recv, fn.Name())}
	case path == "net/http" && recv == "Client" && clientSend[fn.Name()]:
		return ioKind{Via: "(*http.Client)." + fn.Name(), Net: true}
	case path == "net/http" && recv == "" && clientSend[fn.Name()] && fn.Name() != "Do":
		return ioKind{Via: "http." + fn.Name(), Net: true}
	case path == "net" && recv == "" && strings.HasPrefix(fn.Name(), "Dial"):
		return ioKind{Via: "net." + fn.Name(), Net: true}
	case path == "net" && recv == "Dialer" && strings.HasPrefix(fn.Name(), "Dial"):
		return ioKind{Via: "(*net.Dialer)." + fn.Name(), Net: true}
	}
	return ioKind{}
}

func recvName(fn *types.Func) string {
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return ""
	}
	t := sig.Recv().Type()
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return ""
	}
	return n.Obj().Name()
}

type lockEvent struct {
	pos  token.Pos
	key  string
	lock bool
}

func (a *analyzer) checkBody(body *ast.BlockStmt) {
	var events []lockEvent
	type ioCall struct {
		call *ast.CallExpr
		kind ioKind
	}
	var ios []ioCall
	a.linearCalls(body, func(call *ast.CallExpr) {
		if key, lock, ok := a.mutexOp(call); ok {
			events = append(events, lockEvent{pos: call.Pos(), key: key, lock: lock})
			return
		}
		if k := a.ioOf(call); k.Via != "" {
			ios = append(ios, ioCall{call, k})
		}
	})
	if len(events) == 0 {
		return
	}
	checks := a.timestampChecks(body)
	for _, c := range ios {
		held := heldLocks(events, c.call.Pos())
		if len(held) == 0 {
			continue
		}
		var key string
		for _, lk := range held {
			if c.kind.Net || checkedBetween(checks, lk.key, lk.pos, c.call.Pos()) {
				key = lk.key
				break
			}
		}
		if key == "" {
			continue
		}
		what := "a throttle timestamp the I/O refreshes"
		if c.kind.Net {
			what = "in-process state"
		}
		a.pass.Reportf(c.call.Pos(), "iounderlock: %s does I/O (%s) while %s, which guards %s, is held; every other user of the mutex waits on it: claim the slot under the lock and do the I/O outside it, or gate it with a one-slot channel",
			calleeName(a.pass.TypesInfo, c.call), c.kind.Via, key, what)
	}
}

type tsCheck struct {
	pos  token.Pos
	root string
}

func (a *analyzer) timestampChecks(body *ast.BlockStmt) []tsCheck {
	info := a.pass.TypesInfo
	var out []tsCheck
	field := func(e ast.Expr) (string, bool) {
		sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
		if !ok {
			return "", false
		}
		s, ok := info.Selections[sel]
		if !ok || s.Kind() != types.FieldVal || !isTime(s.Type()) {
			return "", false
		}
		return rootOf(sel), true
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			sel, ok := ast.Unparen(n.Fun).(*ast.SelectorExpr)
			if !ok {
				return true
			}
			fn, ok := typeutil.Callee(info, n).(*types.Func)
			if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "time" {
				return true
			}
			if recvName(fn) != "Time" && fn.Name() != "Since" && fn.Name() != "Until" {
				return true
			}
			for _, e := range append([]ast.Expr{sel.X}, n.Args...) {
				if root, ok := field(e); ok {
					out = append(out, tsCheck{n.Pos(), root})
				}
			}
		case *ast.BinaryExpr:
			switch n.Op {
			case token.LSS, token.GTR, token.LEQ, token.GEQ, token.EQL, token.NEQ:
				for _, e := range []ast.Expr{n.X, n.Y} {
					if root, ok := field(e); ok {
						out = append(out, tsCheck{n.Pos(), root})
					}
				}
			}
		}
		return true
	})
	return out
}

func checkedBetween(checks []tsCheck, key string, from, to token.Pos) bool {
	root, _, _ := strings.Cut(key, ".")
	for _, c := range checks {
		if c.root == root && c.pos > from && c.pos < to {
			return true
		}
	}
	return false
}

func isTime(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "time" && n.Obj().Name() == "Time"
}

func rootOf(e ast.Expr) string {
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.Ident:
			return x.Name
		case *ast.SelectorExpr:
			e = x.X
		default:
			return ""
		}
	}
}

func (a *analyzer) mutexOp(call *ast.CallExpr) (key string, lock, ok bool) {
	sel, isSel := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !isSel {
		return "", false, false
	}
	switch sel.Sel.Name {
	case "Lock", "RLock", "Unlock", "RUnlock":
	default:
		return "", false, false
	}
	s, found := a.pass.TypesInfo.Selections[sel]
	if !found || s.Obj().Pkg() == nil || s.Obj().Pkg().Path() != "sync" {
		return "", false, false
	}
	return types.ExprString(sel.X), sel.Sel.Name == "Lock" || sel.Sel.Name == "RLock", true
}

func heldLocks(events []lockEvent, pos token.Pos) []lockEvent {
	last := map[string]lockEvent{}
	var order []string
	for _, e := range events {
		if e.pos >= pos {
			break
		}
		if _, seen := last[e.key]; !seen {
			order = append(order, e.key)
		}
		last[e.key] = e
	}
	var held []lockEvent
	for _, key := range order {
		if e := last[key]; e.lock {
			held = append(held, e)
		}
	}
	return held
}

func calleeName(info *types.Info, call *ast.CallExpr) string {
	if fn, ok := typeutil.Callee(info, call).(*types.Func); ok {
		return fn.Name()
	}
	return types.ExprString(call.Fun)
}
