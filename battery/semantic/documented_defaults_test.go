package semantic

import (
	"testing"
	"time"
)

// The numbers are semantic-search.md's, written out.
func TestTokenLockoutNumbers(t *testing.T) {
	start := time.Now()
	fail := func(n int, apart time.Duration) (*authFailLimiter, time.Time) {
		l, now := newAuthFailLimiter(), start
		for i := range n {
			if i > 0 {
				now = now.Add(apart)
			}
			l.recordFailure("ip", now)
		}
		return l, now
	}
	blocked := func(l *authFailLimiter, at time.Time) bool { b, _ := l.checkBlocked("ip", at); return b }

	if l, now := fail(9, time.Second); blocked(l, now) {
		t.Error("9 failures locked the caller out")
	}
	l, now := fail(10, 99*time.Second) // 14m51s from first to last
	if !blocked(l, now) || !blocked(l, now.Add(30*time.Minute-time.Second)) {
		t.Error("10 failures in 15 minutes did not lock the caller out for 30 minutes")
	}
	if blocked(l, now.Add(30*time.Minute+time.Second)) {
		t.Error("the lockout outlived 30 minutes")
	}
	if l, now := fail(10, 101*time.Second); blocked(l, now) { // 15m9s
		t.Error("10 failures over more than 15 minutes locked the caller out")
	}
}
