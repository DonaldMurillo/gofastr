// Package diverges pins the if arm of dominance.Diverges through
// divlimit: a guard whose body ends in an if counts only when that if
// has an else and both branches leave.
package diverges

import "errors"

var errBadLimit = errors.New("limit must be at least 1")

// GuardEndsInThenOnlyIf: the guard falls through when strict is false,
// so limit can still be 0 at the division.
func GuardEndsInThenOnlyIf(total, limit int, strict bool) (int, error) {
	if limit < 1 {
		if strict {
			return 0, errBadLimit
		}
	}
	return total / limit, nil // want `integer division by limit`
}

// GuardEndsInIfElse: both branches of the closing if leave, so the
// guard diverges and the division is safe.
func GuardEndsInIfElse(total, limit int, strict bool) (int, error) {
	if limit < 1 {
		if strict {
			return 0, errBadLimit
		} else {
			return 0, nil
		}
	}
	return total / limit, nil
}
