// Package effect runs declarative actions described by world.Action.
package effect

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/kiln/expr"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

const exprCacheLimit = 4096

var (
	exprCache     sync.Map
	exprCacheSize atomic.Int64
)

func compileExpr(src string) (*expr.Expression, error) {
	if cached, ok := exprCache.Load(src); ok {
		return cached.(*expr.Expression), nil
	}
	e, err := expr.Compile(src)
	if err != nil {
		return nil, err
	}
	if exprCacheSize.Load() < exprCacheLimit {
		if _, loaded := exprCache.LoadOrStore(src, e); !loaded {
			exprCacheSize.Add(1)
		}
	}
	return e, nil
}

// Scope is the runtime context an action sees.
type Scope struct {
	Entity any
	Ctx    map[string]any
	Result any
	Audit  func(AuditRecord)
	Emit   func(EventRecord)
}

// AuditRecord is what ActionAudit produces.
type AuditRecord struct {
	Channel string
	Message string
}

// EventRecord is what ActionEmitEvent produces.
type EventRecord struct {
	Topic string
	Data  any
}

// Run dispatches a side-effect action in scope.
func Run(ctx context.Context, a world.Action, scope Scope) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	switch a.Kind {
	case "", world.ActionNoop:
		return nil
	case world.ActionValidate:
		return runValidate(a, scope)
	case world.ActionSetField:
		return runSetField(a, scope)
	case world.ActionAudit:
		return runAudit(a, scope)
	case world.ActionEmitEvent:
		return runEmit(a, scope)
	default:
		return fmt.Errorf("effect: unknown action kind %q", a.Kind)
	}
}

// RunHook evaluates h.Condition (if set) and runs h.Action when true.
func RunHook(ctx context.Context, h *world.Hook, scope Scope) error {
	if h == nil {
		return nil
	}
	if h.Condition != "" {
		ok, err := evalBool(h.Condition, scope)
		if err != nil {
			return fmt.Errorf("hook %q condition: %w", h.ID, err)
		}
		if !ok {
			return nil
		}
	}
	return Run(ctx, h.Action, scope)
}

func exprScope(s Scope) expr.Scope {
	out := expr.MapScope{}
	if s.Entity != nil {
		out["entity"] = s.Entity
	}
	if s.Ctx != nil {
		out["ctx"] = s.Ctx
	}
	if s.Result != nil {
		out["result"] = s.Result
	}
	return out
}

func paramString(a world.Action, key string) string {
	v, ok := a.Params[key]
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func runValidate(a world.Action, s Scope) error {
	src := paramString(a, "expression")
	msg := paramString(a, "message")
	if src == "" {
		return fmt.Errorf("validate: missing expression")
	}
	ok, err := evalBool(src, s)
	if err != nil {
		return fmt.Errorf("validate: %w", err)
	}
	if !ok {
		if msg == "" {
			msg = "validation failed: " + src
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}

func runSetField(a world.Action, s Scope) error {
	field := paramString(a, "field")
	if field == "" {
		return fmt.Errorf("set_field: missing field")
	}
	target, ok := s.Entity.(map[string]any)
	if !ok {
		return fmt.Errorf("set_field: entity is %T, want map[string]any", s.Entity)
	}
	if lit, ok := a.Params["value_literal"]; ok {
		target[field] = lit
		return nil
	}
	src := paramString(a, "value")
	if src == "" {
		return fmt.Errorf("set_field: missing value or value_literal")
	}
	v, err := evalExpr(src, s)
	if err != nil {
		return fmt.Errorf("set_field: %w", err)
	}
	target[field] = v
	return nil
}

func runAudit(a world.Action, s Scope) error {
	if s.Audit == nil {
		return nil
	}
	channel := paramString(a, "channel")
	src := paramString(a, "message")
	msg := ""
	if src != "" {
		v, err := evalExpr(src, s)
		if err != nil {
			return fmt.Errorf("audit: %w", err)
		}
		msg = fmt.Sprint(v)
	}
	s.Audit(AuditRecord{Channel: channel, Message: msg})
	return nil
}

func runEmit(a world.Action, s Scope) error {
	if s.Emit == nil {
		return nil
	}
	topic := paramString(a, "topic")
	if topic == "" {
		return fmt.Errorf("emit_event: missing topic")
	}
	src := paramString(a, "data")
	var data any
	if src != "" {
		v, err := evalExpr(src, s)
		if err != nil {
			return fmt.Errorf("emit_event: %w", err)
		}
		data = v
	}
	s.Emit(EventRecord{Topic: topic, Data: data})
	return nil
}

func evalExpr(src string, s Scope) (any, error) {
	e, err := compileExpr(src)
	if err != nil {
		return nil, err
	}
	return e.Eval(exprScope(s), nil)
}

func evalBool(src string, s Scope) (bool, error) {
	v, err := evalExpr(src, s)
	if err != nil {
		return false, err
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("expr: expected bool result, got %T", v)
	}
	return b, nil
}
