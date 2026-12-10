// Package settle owns the bounded, detached context an outcome write runs on.
package settle

import (
	"context"
	"time"
)

// Timeout bounds one outcome write after the work it records returned.
const Timeout = 10 * time.Second

// Context detaches ctx from the caller's cancellation and bounds it by Timeout.
func Context(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), Timeout)
}
