package e

// A compound name needs its call site to judge: quiet.
func compound(total, limitPerPage int) int {
	return total / limitPerPage
}

// A held || proves nothing when the other operand may be the one that
// held.
func eitherHeld(total, limit int, strict bool) int {
	if limit > 0 || strict {
		return total / limit // want `integer division by limit`
	}
	return 0
}

// limit >= 0 held still contains 0.
func nonNegative(total, limit int) int {
	if limit >= 0 {
		return total / limit // want `integer division by limit`
	}
	return 0
}

// Float division does not panic.
func floats(total, limit float64) float64 {
	return total / limit
}

// A literal launched with go is not a synchronous call: the outer guard
// does not cover it.
func launched(total, limit int) {
	if limit <= 0 {
		return
	}
	go func() {
		_ = total / limit // want `integer division by limit`
	}()
}

// A literal that escapes into a variable passed on is not covered.
func escaped(total, limit int, run func(func())) {
	if limit <= 0 {
		return
	}
	f := func() { _ = total / limit } // want `integer division by limit`
	f()
	run(f)
}

// A capture reassigned after the guard is not covered.
func reassigned(total, limit int) {
	if limit <= 0 {
		return
	}
	f := func() { _ = total / limit } // want `integer division by limit`
	limit = 0
	f()
}

// The else branch runs when the condition failed: no guard there.
func elseBranch(total, limit int) int {
	if limit > 0 {
		return 0
	} else {
		return total / limit // want `integer division by limit`
	}
}
