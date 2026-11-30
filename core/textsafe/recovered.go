package textsafe

import "fmt"

const maxRecoveredLen = 4 << 10

// Recovered renders a recover() value for a log: fmt.Sprint, StripUnsafe, then Truncate to 4 KiB.
func Recovered(v any) string {
	return Truncate(StripUnsafe(fmt.Sprint(v)), maxRecoveredLen)
}
