package localfirst

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

type testGate struct {
	gate
	*testing.T
}

func (g *testGate) in() (context.Context, func()) {
	ctx, leave, err := g.enter(g.Context())
	if err != nil {
		g.Fatal(err)
	}
	return ctx, leave
}

func (g *testGate) shutNow(ctx context.Context) (func(), time.Duration, error) {
	start := time.Now()
	reopen, err := g.shut(ctx, gateGrace, gateLimit)
	return reopen, time.Since(start), err
}

func TestGateWaitsThenCancelsThenGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &testGate{T: t}
		_, leave := g.in()
		time.AfterFunc(time.Second, leave)
		reopen, took, err := g.shutNow(t.Context())
		if err != nil || took != time.Second {
			t.Errorf("a request that ends by itself: %v after %v", err, took)
		}
		entered := make(chan time.Time, 1)
		go func() {
			_, leave := g.in()
			entered <- time.Now()
			leave()
		}()
		opens := time.Now().Add(time.Second)
		time.Sleep(time.Second)
		reopen()
		if at := <-entered; at.Before(opens) {
			t.Error("a request came in through the shut gate")
		}

		ctx, leave := g.in()
		context.AfterFunc(ctx, leave)
		reopen, took, err = g.shutNow(t.Context())
		if err != nil || took != gateGrace {
			t.Errorf("a request that ends once cancelled: %v after %v", err, took)
		}
		reopen()

		_, leave = g.in()
		if _, took, err = g.shutNow(t.Context()); !errors.Is(err, errBusy) || took != gateGrace+gateLimit {
			t.Errorf("a request that never ends: %v after %v", err, took)
		}
		leave()
		g.in() // the gate is open again
	})
}

func TestARequestCanShutTheGateItIsIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &testGate{T: t}
		own, leave := g.in()
		reopen, took, err := g.shutNow(own)
		if err != nil || took != 0 {
			t.Errorf("a request that shuts the gate itself: %v after %v", err, took)
		}
		endOwn(own)
		if own.Err() == nil {
			t.Error("it is not cancelled")
		}
		leave()

		waiting, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, _, err := g.enter(waiting); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a request whose browser left while it waited: %v", err)
		}
		reopen()
	})
}
