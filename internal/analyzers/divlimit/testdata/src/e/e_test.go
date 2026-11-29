package e

// A test may divide unguarded: quiet.
func divideInTest(total, limit int) int { return total / limit }
