package chromedptest

import (
	"context"
	"fmt"
	"time"

	"github.com/chromedp/chromedp"
)

// Poll evaluates expr until it is true, an evaluation errors, or timeout
// passes, stepping its interval from 20ms up to 200ms so fast transitions
// settle immediately without busy-spinning on long waits.
func Poll(ctx context.Context, expr string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	interval := 20 * time.Millisecond
	for {
		var ok bool
		if err := chromedp.Do(ctx, EvalInto(expr, &ok)); err != nil {
			return err
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timeout waiting for %s", expr)
		}
		time.Sleep(interval)
		if interval < 200*time.Millisecond {
			interval = min(interval*2, 200*time.Millisecond)
		}
	}
}
