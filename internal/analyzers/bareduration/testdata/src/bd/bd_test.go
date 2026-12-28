package bd

import "testing"

// A test passes a tiny duration on purpose: quiet.
func TestTiny(t *testing.T) {
	(&Scheduler{}).Every(5)
}
