package world

import (
	"fmt"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/node"
	"github.com/DonaldMurillo/gofastr/kiln/internal/responsestatus"
)

var supportedActionKinds = map[string]bool{
	ActionNoop:        true,
	ActionValidate:    true,
	ActionSetField:    true,
	ActionAudit:       true,
	ActionRespondJSON: true,
	ActionEmitEvent:   true,
}

// ValidateAction rejects any action kind not supported by kiln/effect.
func ValidateAction(a Action) error {
	if a.Kind == "" {
		return nil
	}
	if !supportedActionKinds[a.Kind] {
		return fmt.Errorf("action kind %q is not supported by kiln/effect (supported: noop, validate, set_field, audit, respond_json, emit_event)", a.Kind)
	}
	return nil
}

// HookActionKinds are the action kinds supported on hooks.
var HookActionKinds = []string{ActionNoop, ActionValidate, ActionSetField, ActionAudit, ActionEmitEvent}

// RouteActionKinds are the action kinds supported on custom routes.
var RouteActionKinds = []string{ActionNoop, ActionRespondJSON}

// ValidateHookAction rejects any action kind unsupported on a hook.
func ValidateHookAction(a Action) error {
	return validateSurfaceAction("hook", a, HookActionKinds)
}

// ValidateRouteAction checks a new route's action kind and literal response status.
func ValidateRouteAction(a Action) error {
	if err := validateSurfaceAction("route", a, RouteActionKinds); err != nil {
		return err
	}
	v, present := a.Params["status"]
	if a.Kind != ActionRespondJSON || !present || v == nil {
		return nil
	}
	if _, expression := v.(string); expression {
		return nil
	}
	code, err := responsestatus.Literal(v)
	if err != nil {
		return fmt.Errorf("respond_json status: %w", err)
	}
	if !responsestatus.Valid(code) {
		return fmt.Errorf("respond_json status: %d out of range (%d-%d)", code, responsestatus.Min, responsestatus.Max)
	}
	return nil
}

func validateSurfaceAction(surface string, a Action, kinds []string) error {
	if err := ValidateAction(a); err != nil {
		return err
	}
	if a.Kind == "" || slices.Contains(kinds, a.Kind) {
		return nil
	}
	return fmt.Errorf("action kind %q does not run on a %s (supported on a %s: %s)",
		a.Kind, surface, surface, strings.Join(kinds, ", "))
}

func validateNodeActions(n *node.Node) error {
	if n == nil {
		return nil
	}
	for _, a := range n.Actions {
		if err := ValidateAction(a); err != nil {
			return err
		}
	}
	for i := range n.Children {
		if err := validateNodeActions(&n.Children[i]); err != nil {
			return err
		}
	}
	return nil
}

// ValidatePageActions rejects any unsupported action in p.Tree.
func ValidatePageActions(p *Page) error {
	if p == nil {
		return nil
	}
	return validateNodeActions(&p.Tree)
}
