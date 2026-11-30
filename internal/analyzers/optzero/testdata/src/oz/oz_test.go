package oz

import "time"

func WithTestLease(d time.Duration) DBQueueOption {
	return func(q *DBQueue) { q.lease = d }
}
