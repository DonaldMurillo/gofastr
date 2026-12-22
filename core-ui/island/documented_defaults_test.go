package island

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
)

// cutFanout counts what its node publishes, and drops it once cut.
type cutFanout struct {
	*fanout.InProcess
	sent atomic.Int32
	cut  atomic.Bool
}

func (c *cutFanout) Publish(ctx context.Context, topic string, payload []byte) error {
	c.sent.Add(1)
	if c.cut.Load() {
		return nil
	}
	return c.InProcess.Publish(ctx, topic, payload)
}

// The numbers are presence.md's, written out: a node announces its members
// every 15s, and the others drop them 45s after its last announcement.
func TestDefaultPresenceTimes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := fanout.NewInProcess()
		near := &cutFanout{InProcess: bus}
		a, b := NewManager(), NewManager()
		stopA, err := a.SetFanout(near)
		if err != nil {
			t.Fatal(err)
		}
		defer stopA()
		stopB, err := b.SetFanout(bus)
		if err != nil {
			t.Fatal(err)
		}
		defer stopB()

		defer a.PresenceJoin("s1", PresenceIdentity{UserID: "u1", DisplayName: "Alice"}, []string{"doc:1"}).Leave()
		synctest.Wait()
		time.Sleep(time.Second)
		before := near.sent.Load()
		time.Sleep(60 * time.Second)
		synctest.Wait()
		if got := near.sent.Load() - before; got != 4 {
			t.Errorf("%d announcements in a minute, want 4", got)
		}

		near.cut.Store(true) // the last one that arrived was a second ago
		time.Sleep(44*time.Second - time.Millisecond)
		if n := len(b.PresenceRoster("doc:1")); n != 1 {
			t.Errorf("%d members just under 45s after the last announcement, want 1", n)
		}
		time.Sleep(2 * time.Millisecond)
		if n := len(b.PresenceRoster("doc:1")); n != 0 {
			t.Errorf("%d members just over 45s after the last announcement, want none", n)
		}
	})
}
