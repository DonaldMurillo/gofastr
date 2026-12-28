package engine

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool/permission"
)

// PermissionAnswer is a client's answer to one PermissionRequested.
type PermissionAnswer struct {
	CallID ids.CallID
	Allow  bool
	Scope  control.PermitScope
	Source ids.ClientID
}

// AnswerRouter delivers the answers for one pending permission call.
type AnswerRouter interface {
	Subscribe(session ids.SessionID, callID ids.CallID) (ch <-chan PermissionAnswer, unsubscribe func())
}

// PermissionMiddleware gates every tool call on eng, asking the session's clients when it says ask; timeout 0 means 60s and a negative timeout panics.
func PermissionMiddleware(bus *Bus, eng *permission.Engine, router AnswerRouter, session ids.SessionID, timeout time.Duration) tool.Middleware {
	if timeout < 0 {
		panic(fmt.Sprintf("engine: PermissionMiddleware: timeout must be >= 0 (got %v)", timeout))
	}
	if timeout == 0 {
		timeout = 60 * time.Second
	}
	return func(ctx context.Context, call tool.ToolCall, sink tool.EventSink, next tool.Handler) (*tool.ToolResult, error) {
		argv := permission.ArgvSummary(call.Name, call.Input)
		origin, _ := ctx.Value(originatorContextKey{}).(ids.ClientID)
		mutating, _ := ctx.Value(mutatingContextKey{}).(bool)
		switch eng.Evaluate(session, call.Name, argv, mutating) {
		case permission.DecisionAllow:
			return next(ctx, call, sink)
		case permission.DecisionDeny:
			return errResult("denied by permission policy"), nil
		}
		if res := waitForPermission(ctx, bus, eng, router, session, timeout, origin, call, argv); res != nil {
			return res, nil
		}
		return next(ctx, call, sink)
	}
}

func waitForPermission(ctx context.Context, bus *Bus, eng *permission.Engine, router AnswerRouter, session ids.SessionID, timeout time.Duration, origin ids.ClientID, call tool.ToolCall, argv string) *tool.ToolResult {
	_, _ = bus.Publish(control.PermissionRequested{CallID: call.ID, Tool: call.Name, Args: call.Input, Originator: origin, Reason: "ask-mode tool requires user approval"}, origin)
	var answerCh <-chan PermissionAnswer
	if router != nil {
		var unsub func()
		answerCh, unsub = router.Subscribe(session, call.ID)
		defer unsub()
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return errResult("turn cancelled")
	case <-timer.C:
		publishErr(bus, origin, control.ReasonPermissionTimeout, "permission for "+call.Name+" not answered within "+timeout.String())
		return errResult("permission timeout")
	case ans, ok := <-answerCh:
		if !ok {
			return errResult("permission channel closed")
		}
		if !ans.Allow {
			return errResult("denied by user")
		}
		recordApprovedRule(bus, eng, session, origin, call.Name, argv, ans.Scope)
		return nil
	}
}

func recordApprovedRule(bus *Bus, eng *permission.Engine, session ids.SessionID, origin ids.ClientID, toolName, argv string, scope control.PermitScope) {
	rule, persist, ok := permission.AnswerToRuleWithPersist(toolName, argv, control.AnswerPermission{Scope: scope, Decision: control.DecisionAllow})
	if !ok {
		return
	}
	if !persist {
		eng.AddSessionRule(session, rule)
	} else if err := eng.AddPersistentRule(rule); err != nil {
		log.Printf("engine: persist permission rule: %v", err)
		publishErr(bus, origin, "PermissionPersistFailed", "persisting permission rule failed")
	}
}

type (
	originatorContextKey struct{}
	mutatingContextKey   struct{}
)

// WithOriginator stamps ctx with the client that started the turn.
func WithOriginator(ctx context.Context, id ids.ClientID) context.Context {
	return context.WithValue(ctx, originatorContextKey{}, id)
}

// WithMutatingFlag stamps ctx with whether the tool mutates.
func WithMutatingFlag(ctx context.Context, mutating bool) context.Context {
	return context.WithValue(ctx, mutatingContextKey{}, mutating)
}

// ErrAnswerChannelClosed names an answer channel that closed without an answer.
var ErrAnswerChannelClosed = errors.New("engine: permission answer channel closed")
