package multiplex

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

// TestDuplicateCallIDCannotHijackApproval pins that Subscribe fails closed when
// a CallID already has a pending permission prompt and binds unsubscribe to the
// exact pending entry it created (a rejected duplicate's unsubscribe is a no-op
// and the owner's unsubscribe clears pendingPerms immediately even if a rejected
// duplicate never unsubscribes).
func TestDuplicateCallIDCannotHijackApproval(t *testing.T) {
	m := New()
	human := stubClient{id: ids.NewClientID(), class: control.IdentityHuman}
	sess := heldTurn(t, m, human)

	t.Run("duplicate unsubscribes first", func(t *testing.T) {
		callID := ids.NewCallID()
		firstCh, unsubFirst := m.Subscribe(sess, callID)
		defer unsubFirst()
		secondCh, unsubSecond := m.Subscribe(sess, callID)
		assertClosedCh(t, secondCh)
		unsubSecond()
		assertApproved(t, m, human, sess, callID, firstCh)
	})

	t.Run("owner unsubscribes first", func(t *testing.T) {
		callID := ids.NewCallID()
		_, unsubFirst := m.Subscribe(sess, callID)
		dupCh, unsubDup := m.Subscribe(sess, callID)
		assertClosedCh(t, dupCh)

		unsubFirst()
		err := m.Dispatch(context.Background(), human, control.AnswerPermission{
			SessionID: sess, CallID: callID, Decision: control.DecisionAllow,
		})
		if !errors.Is(err, ErrNoPendingPermission) {
			t.Fatalf("after owner unsubscribed with un-cleaned dup, AnswerPermission = %v, want ErrNoPendingPermission", err)
		}

		// Reusing callID later must not be cleared by the stale duplicate's unsubscribe.
		reusedCh, unsubReused := m.Subscribe(sess, callID)
		defer unsubReused()
		unsubDup()
		assertApproved(t, m, human, sess, callID, reusedCh)
	})
}

func assertApproved(t *testing.T, m *Mux, human control.Client, sess ids.SessionID, callID ids.CallID, ch <-chan engine.PermissionAnswer) {
	t.Helper()
	if err := m.Dispatch(context.Background(), human, control.AnswerPermission{
		SessionID: sess, CallID: callID, Decision: control.DecisionAllow,
	}); err != nil {
		t.Fatalf("human answer failed: %v", err)
	}
	select {
	case ans := <-ch:
		if !ans.Allow {
			t.Errorf("prompt got Allow=%v, want true", ans.Allow)
		}
	case <-time.After(time.Second):
		t.Fatal("prompt never received human approval")
	}
}

func assertClosedCh(t *testing.T, ch <-chan engine.PermissionAnswer) {
	t.Helper()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("colliding Subscribe delivered an answer instead of closing")
		}
	default:
		t.Fatal("colliding Subscribe overwrote the active pending prompt instead of failing closed")
	}
}
