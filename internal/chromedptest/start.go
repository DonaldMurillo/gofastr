package chromedptest

import (
	"context"
	"fmt"
	"time"

	"github.com/chromedp/chromedp"
)

// StartWithin starts the Chrome behind browser and waits up to budget for
// it to answer. The start runs on browser itself, since a deadline on the
// context that starts Chrome would kill it when it fired; on a timeout the
// caller's cancel kills the half-started Chrome.
func StartWithin(browser context.Context, budget time.Duration) error {
	started := make(chan error, 1)
	go func() { started <- chromedp.Do(browser) }()
	select {
	case err := <-started:
		return err
	case <-time.After(budget):
		return fmt.Errorf("no answer within %v", budget)
	}
}
