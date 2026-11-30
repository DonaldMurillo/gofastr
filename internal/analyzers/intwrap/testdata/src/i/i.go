// Package i pins the guard spellings that prove nothing, the negation
// outside an abs, and a named cap credited as an upper bound.
package i

import (
	"math"
	"math/bits"
	"time"
)

// A held || does not say which side held: loose may be the one.
func heldOr(box any, loose bool) int64 {
	if u, ok := box.(uint64); ok {
		if u <= math.MaxInt64 || loose {
			return int64(u) // want `conversion uint64 → int64 without a dominating bound check`
		}
	}
	return 0
}

// Ruling out MinInt32 leaves MinInt64 on the continuing path.
func absNotMin32(box any) int64 {
	if v, ok := box.(int64); ok {
		if v == math.MinInt32 {
			return 0
		}
		if v < 0 {
			return -v // want `negation of v in an abs without a MinInt check`
		}
		return v
	}
	return 0
}

// A plain negation of a boxed value is not this rule's to judge.
func negate(box any) int64 {
	if v, ok := box.(int64); ok {
		return -v
	}
	return 0
}

var maxTTLSeconds = int64(86400)

// A max-named value compared before the multiply is an upper bound.
func namedCap(ttl int64) time.Duration {
	if ttl > maxTTLSeconds {
		ttl = maxTTLSeconds
	}
	return time.Duration(ttl) * time.Second
}

// A math/bits Mul overflow check in the function credits the offset
// multiply after it.
func offsetChecked(page, limit int) int {
	if hi, _ := bits.Mul64(uint64(page-1), uint64(limit)); hi != 0 {
		return 0
	}
	return (page - 1) * limit
}
