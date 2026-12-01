package permission

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
)

func TestEveryAnswerScopeMapsTheDecisionAlike(t *testing.T) {
	decisions := []struct {
		in   control.Decision
		want Decision
	}{
		{control.DecisionAllow, DecisionAllow},
		{control.DecisionDeny, DecisionDeny},
		{"", DecisionAsk},
		{"maybe", DecisionAsk},
		{"ALLOW", DecisionAsk},
	}
	scopes := []control.PermitScope{control.ScopeArgvGlob, control.ScopeTool, control.ScopeSessionWide, control.ScopeAlways}
	for _, d := range decisions {
		for _, sc := range scopes {
			ans := control.AnswerPermission{Decision: d.in, Scope: sc}
			r, _, ok := AnswerToRuleWithPersist("Bash", "ls", ans)
			if !ok || r.Action != d.want {
				t.Errorf("AnswerToRuleWithPersist(%q, %q) = %v ok=%v, want action %v", d.in, sc, r.Action, ok, d.want)
			}
			if sc == control.ScopeAlways {
				continue
			}
			r2, ok := AnswerToRule("Bash", "ls", ans)
			if !ok || r2.Action != d.want {
				t.Errorf("AnswerToRule(%q, %q) = %v ok=%v, want action %v", d.in, sc, r2.Action, ok, d.want)
			}
		}
	}
}
