package middleware

import "slices"

// shedToLowWater sorts entries cheapest first and removes them until size() is at most 90 percent of limit.
func shedToLowWater[T any](entries []T, cheaper func(a, b T) int, limit int, size func() int, remove func(T)) {
	lowWater := limit * 9 / 10
	if size() <= lowWater {
		return
	}
	slices.SortFunc(entries, cheaper)
	for i := 0; i < len(entries) && size() > lowWater; i++ {
		remove(entries[i])
	}
}
