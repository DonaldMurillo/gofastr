package localfirst

import (
	"context"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

type question struct {
	user, tenant, roles string
	may                 access.Permission
	about               access.Ref
}

// asked puts to the app's Decider what o's gates will ask it, and returns a
// context in which they get those verdicts. A change is made in a transaction,
// and a Decider that reads the database could wait there for a connection that
// the transaction holds.
func (e *replicated) asked(ctx context.Context, o op) context.Context {
	decide := access.GetDecider(ctx)
	if decide == nil || e == nil {
		return ctx
	}
	verdicts, asking := map[question]access.Decision{}, true
	ctx = access.WithDecider(ctx, func(ctx context.Context, roles []string, may access.Permission, about access.Ref) access.Decision {
		u, _ := handler.GetUser(ctx)
		who, ok := u.(interface{ GetID() string })
		if !ok {
			return decide(ctx, roles, may, about)
		}
		q := question{who.GetID(), tenant.GetTenantID(ctx), strings.Join(roles, "\x00"), may, about}
		verdict, known := verdicts[q]
		if !known {
			if verdict = decide(ctx, roles, may, about); asking {
				verdicts[q] = verdict
			}
		}
		return verdict
	})
	e.askGates(ctx, o)
	asking = false
	return ctx
}

func (e *replicated) askGates(ctx context.Context, o op) {
	e.ch.CanCreateScoped(ctx)
	e.ch.CanReadScoped(ctx)
	e.ch.CanUpdateRecordScoped(ctx, o.ID)
	e.ch.CanDeleteRecordScoped(ctx, o.ID)
	for _, m := range o.Moves {
		if t, _ := e.ent.Config.States.Transition(m.Key); t.Permission != "" {
			access.CanResourceExact(ctx, access.Permission(t.Permission), access.Ref{Type: e.name, ID: o.ID})
		}
	}
	// Reading a row asks for ReadScope.Unrestricted and Scope.CrossOwnerRead.
	_, _ = e.ch.GetOne(ctx, o.ID, nil)
}
