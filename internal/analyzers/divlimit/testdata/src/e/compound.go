package e

// A compound assignment divides all the same.
func compoundDivide(total, limit int) int {
	total /= limit // want `integer division by limit`
	return total
}

func compoundRemainder(total, limit int) int {
	total %= limit // want `integer division by limit`
	return total
}

func compoundGuarded(total, limit int) int {
	if limit <= 0 {
		return 0
	}
	total /= limit
	return total
}
