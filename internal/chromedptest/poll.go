package chromedptest

import (
	"context"
	"fmt"
	"time"

	"github.com/chromedp/chromedp"
)

// Poll evaluates expr every 200ms until it is true, an evaluation errors
// or timeout passes.
func Poll(ctx context.Context, expr string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		var ok bool
		if err := chromedp.Run(ctx, chromedp.Evaluate(expr, &ok)); err != nil {
			return err
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timeout waiting for %s", expr)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
